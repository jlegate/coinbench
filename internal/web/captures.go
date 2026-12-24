package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jlegate/coinbench/internal/calibrate"
	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/output"
	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/record"
	"github.com/jlegate/coinbench/internal/session"
)

const (
	// The longest photo name without its extension. Linux allows 255 bytes,
	// which leaves 15 for the dot and the extension.
	maxBaseLength = 240

	captureJob = "capture"
	jpegJob    = "jpeg"

	// The file that writable() saves and removes again.
	checkFile = ".coinbench-check"

	// How far beyond the profile's tolerance an exposure error is large, in
	// stops. Photos vary a little, and a calibration can end at the tolerance.
	largeMargin = 0.1
)

type captureRequest struct {
	ID      string      `json:"id"`
	Side    output.Side `json:"side"`
	Replace bool        `json:"replace"`
	// Profile is what the JPEG is corrected with. Without it, the JPEG is plain.
	Profile string `json:"profile"`
}

// captureResponse is the answer once the RAW file is saved, with or without a
// JPEG.
type captureResponse struct {
	File    string `json:"file"`
	Folder  string `json:"folder"`
	AF      bool   `json:"af,omitempty"`
	Profile string `json:"profile,omitempty"`
	// Differs is the settings that the photo had and the profile has otherwise.
	Differs []difference `json:"differs,omitempty"`
	JPEG    string       `json:"jpeg,omitempty"`
	// WhiteBalance is cameraBalance or noBalance, for a plain JPEG.
	WhiteBalance string `json:"whiteBalance,omitempty"`
	// ExposureError is in stops, over 0 if the photo is too dark. A pointer, so
	// that 0 is sent.
	ExposureError *float64 `json:"exposureError,omitempty"`
	Large         bool     `json:"large,omitempty"`
	// Clipped is whether the sampling region was, so there is no JPEG.
	Clipped bool `json:"clipped,omitempty"`
	// JPEGError is why there is no JPEG.
	JPEGError string `json:"jpegError,omitempty"`
	// RecordError is why a corrected JPEG has no photo record.
	RecordError string `json:"recordError,omitempty"`
}

// difference is a setting that the camera and the profile have different values for.
type difference struct {
	Setting camera.Setting `json:"setting"`
	Camera  string         `json:"camera"`
	Profile string         `json:"profile"`
}

// captureFailure is the answer to a capture, a measurement or a JPEG job that
// saved nothing.
type captureFailure struct {
	code  int
	Error string `json:"error"`
	// Running is the job that has the slot.
	Running string `json:"running,omitempty"`
	// Exists is the file that is there already.
	Exists string `json:"exists,omitempty"`
	// The rest is only for a JPEG job.
	SameName      []string `json:"sameName,omitempty"`
	Clipped       bool     `json:"clipped,omitempty"`
	ExposureError *float64 `json:"exposureError,omitempty"`
}

func failed(code int, err error) *captureFailure {
	return &captureFailure{
		code:  code,
		Error: err.Error(),
	}
}

// busy is the answer when the job running has the slot.
func busy(running string) *captureFailure {
	text := "a " + running + " job is running"
	switch running {
	case captureJob:
		text = "a photo is being taken"
	case jpegJob:
		text = "a JPEG is being made"
	}
	return &captureFailure{
		code:    http.StatusConflict,
		Error:   text,
		Running: running,
	}
}

func alreadyThere(name string) *captureFailure {
	return &captureFailure{
		code:   http.StatusConflict,
		Error:  name + " is already there",
		Exists: name,
	}
}

// capture takes a photo and saves its RAW file and a JPEG in s.out. It checks all
// it can before the photo, as a photo that can't be saved is lost.
func (s *Server) capture(w http.ResponseWriter, r *http.Request) {
	var req captureRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	base, err := output.Base(strings.TrimSpace(req.ID), req.Side)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	// Save() would only fail on it after the photo.
	if len(base) > maxBaseLength {
		writeError(w, http.StatusBadRequest, errors.New("coin id: too long"))
		return
	}
	var p *profile.Profile
	if req.Profile != "" {
		loaded, code, err := s.loadProfile(req.Profile)
		if err != nil {
			writeError(w, code, err)
			return
		}
		p = &loaded
	}
	// Answered after takePhoto() has freed the slot, so that the next
	// capture and status after the answer find it free.
	saved, failure := s.takePhoto(r.Context(), base, req.Replace, p)
	if failure != nil {
		writeJSON(w, failure.code, failure)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

// takePhoto takes the job slot, takes the photo and saves it as base plus
// the photo's extension, with a JPEG beside it and, with p, a photo record. Once
// the photo has started, it is saved even if ctx ends. p can be nil.
func (s *Server) takePhoto(ctx context.Context, base string, replace bool, p *profile.Profile) (captureResponse, *captureFailure) {
	running, ok := s.begin(captureJob)
	if !ok {
		return captureResponse{}, busy(running)
	}
	defer s.end()

	// Before the folder is touched.
	if !s.session.Status().Connected {
		return captureResponse{}, failed(http.StatusServiceUnavailable, session.ErrNotConnected)
	}
	if err := writable(s.out); err != nil {
		return captureResponse{}, failed(http.StatusInternalServerError, fmt.Errorf("can't save to %s: %w", s.out, err))
	}
	if !replace {
		name, err := existing(s.out, base)
		if err != nil {
			return captureResponse{}, failed(http.StatusInternalServerError, fmt.Errorf("can't save to %s: %w", s.out, err))
		}
		if name != "" {
			return captureResponse{}, alreadyThere(name)
		}
	}

	photo, differs, _, failure := s.shoot(ctx, p)
	if failure != nil {
		return captureResponse{}, failure
	}

	// A camera may name its file without an extension.
	ext := photo.Ext
	if ext == "" {
		ext = "raw"
	}
	name := base + "." + ext
	err := output.Save(s.out, name, photo.Data, replace)
	// With replace, this is a folder of that name.
	if !replace && errors.Is(err, fs.ErrExist) {
		return captureResponse{}, alreadyThere(name)
	}
	if err != nil {
		return captureResponse{}, failed(http.StatusInternalServerError, fmt.Errorf("the photo was taken but not saved as %s: %w", name, err))
	}
	saved := captureResponse{
		File:    name,
		Folder:  s.out,
		AF:      photo.AF,
		Differs: differs,
	}
	s.addJPEG(&saved, base, photo.Data, replace, p)
	return saved, nil
}

// shoot takes a photo with the camera's settings as they are. With p it also
// returns the settings that differ from p's, and whether the camera's values of
// them can be stored in p, as differences() does. p can be nil.
func (s *Server) shoot(ctx context.Context, p *profile.Profile) (camera.Photo, []difference, bool, *captureFailure) {
	var photo camera.Photo
	var differs []difference
	var storable bool
	err := s.do(ctx, func(cam camera.Camera) error {
		// In the same call as the photo, so that nothing changes a setting in between.
		if p != nil {
			differs, storable = differences(cam, *p)
		}
		var err error
		photo, err = cam.TakePhoto()
		return err
	})
	// The photo never started.
	if errors.Is(err, context.Canceled) {
		return camera.Photo{}, nil, false, failed(http.StatusServiceUnavailable, errors.New("coinbench is stopping"))
	}
	if err != nil {
		return camera.Photo{}, nil, false, failed(errorCode(err), err)
	}
	return photo, differs, storable, nil
}

// differences compares the camera's settings with those that p has. It stops at
// the first one that can't be read: the rest would nearly always fail too, and
// each can keep the photo waiting for seconds. It also reports whether the
// camera's values can be stored in p, by Create's rules: only if every setting
// was read, and each value that differs is one the camera offers.
func differences(cam camera.Camera, p profile.Profile) ([]difference, bool) {
	wanted := map[camera.Setting]string{
		camera.ISO:      p.ISO,
		camera.Shutter:  p.Shutter,
		camera.Aperture: p.Aperture,
	}
	var differs []difference
	storable := true
	for _, name := range settingNames {
		want := wanted[name]
		if want == "" {
			continue
		}
		value, choices, err := cam.Setting(name)
		if err != nil {
			return differs, false
		}
		if value == want {
			continue
		}
		storable = storable && slices.Contains(choices, value)
		differs = append(differs, difference{
			Setting: name,
			Camera:  value,
			Profile: want,
		})
	}
	return differs, storable
}

// addJPEG makes a JPEG from the photo in saved and saves it as base plus ".jpg".
// With a profile it saves a photo record too. It adds how that went to saved.
// The photo is safe by then, so nothing here fails the capture.
func (s *Server) addJPEG(saved *captureResponse, base string, photo []byte, replace bool, p *profile.Profile) {
	if p != nil {
		saved.Profile = p.Name
	}
	name := base + ".jpg"
	recordName := record.FileName(base)
	// First, so that an old JPEG or record never stays beside a new photo.
	var notRemoved string
	if replace {
		// The record goes first, so that it is never there without its JPEG.
		for _, old := range []string{recordName, name} {
			// The new photo itself. Some folders ignore case.
			if strings.EqualFold(old, saved.File) {
				continue
			}
			err := removeFile(filepath.Join(s.out, old))
			if err != nil && notRemoved == "" {
				notRemoved = fmt.Sprintf("the old %s could not be removed: %v", old, err)
			}
		}
	}
	if strings.EqualFold(name, saved.File) || strings.EqualFold(recordName, saved.File) {
		saved.JPEGError = "the photo is not a RAW file"
		return
	}
	if notRemoved != "" {
		saved.JPEGError = notRemoved
		return
	}

	made, err := makeJPEG(photo, p, 0)
	if made.correction != nil {
		stops := made.correction.Error
		saved.ExposureError = &stops
		saved.Large = math.Abs(stops) > p.Tolerance+largeMargin
	}
	if err != nil {
		saved.Clipped = errors.Is(err, calibrate.ErrClipped)
		saved.JPEGError = err.Error()
		return
	}
	err = output.Save(s.out, name, made.data, replace)
	if errors.Is(err, fs.ErrExist) {
		saved.JPEGError = "there already is a " + name
		return
	}
	if err != nil {
		saved.JPEGError = fmt.Sprintf("%s could not be saved: %v", name, err)
		return
	}
	saved.JPEG = name
	saved.WhiteBalance = made.whiteBalance
	if p == nil {
		return
	}

	err = record.Save(s.out, base, record.Record{Profile: *p}, replace)
	if errors.Is(err, fs.ErrExist) {
		saved.RecordError = "there already is a " + recordName
		return
	}
	if err != nil {
		saved.RecordError = fmt.Sprintf("%s could not be saved: %v", recordName, err)
	}
}

// removeFile removes the file at path if there is one. It leaves anything else,
// such as a folder, alone and returns an error.
func removeFile(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("it is not a regular file")
	}
	return os.Remove(path)
}

// writable makes dir and saves a file in it as Save() saves a photo.
func writable(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := output.Save(dir, checkFile, []byte{0}, true); err != nil {
		return err
	}
	return os.Remove(filepath.Join(dir, checkFile))
}

// existing returns the file in dir that is named base plus an extension,
// whatever the extension, or "".
func existing(dir, base string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, entry := range entries {
		name := entry.Name()
		ext := filepath.Ext(name)
		if ext == "" || ext == "." || strings.TrimSuffix(name, ext) != base {
			continue
		}
		return name, nil
	}
	return "", nil
}
