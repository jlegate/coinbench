package web

import (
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
	"github.com/jlegate/coinbench/internal/output"
	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/record"
)

// savedPhoto is a file in the output folder that a JPEG can be made from.
type savedPhoto struct {
	file string
	base string // file without its ending
	// Whether anything is named base plus ".jpg" or plus ".json".
	jpeg       bool
	recordFile bool
	record     *record.Record // nil if there is none, or it can't be loaded
	recordErr  error          // why it can't be loaded
	sameName   []string       // the other saved photos with this base
}

// photoBase returns the name of a saved photo without its ending, and whether
// name is one: "<id>-obverse" or "<id>-reverse", a dot, and an ending that is
// not a JPEG's or a record's.
func photoBase(name string) (string, bool) {
	if output.CheckName(name) != nil {
		return "", false
	}
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	ext = strings.ToLower(strings.TrimPrefix(ext, "."))
	if slices.Contains([]string{"", "jpg", "jpeg", "json"}, ext) {
		return "", false
	}
	for _, side := range []output.Side{output.Obverse, output.Reverse} {
		id, found := strings.CutSuffix(base, "-"+string(side))
		if found && id != "" {
			return base, true
		}
	}
	return "", false
}

// readPhotos returns the saved photos in dir, sorted by name. A missing dir has
// none. Only regular files are photos, so a link can't lead out of dir.
func readPhotos(dir string) ([]savedPhoto, error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	names := make(map[string]fs.DirEntry, len(entries))
	for _, entry := range entries {
		names[entry.Name()] = entry
	}
	var photos []savedPhoto
	byBase := make(map[string][]string)
	for _, entry := range entries {
		if !entry.Type().IsRegular() {
			continue
		}
		base, ok := photoBase(entry.Name())
		if !ok {
			continue
		}
		photos = append(photos, savedPhoto{
			file: entry.Name(),
			base: base,
		})
		byBase[base] = append(byBase[base], entry.Name())
	}
	for i := range photos {
		p := &photos[i]
		_, p.jpeg = names[p.base+".jpg"]
		recordEntry, recordFile := names[record.FileName(p.base)]
		p.recordFile = recordFile
		for _, other := range byBase[p.base] {
			if other != p.file {
				p.sameName = append(p.sameName, other)
			}
		}
		if !p.recordFile {
			continue
		}
		// A link could lead out of dir.
		if !recordEntry.Type().IsRegular() {
			p.recordErr = fmt.Errorf("%s: it is not a regular file", record.FileName(p.base))
			continue
		}
		r, err := record.Load(dir, p.base)
		if err != nil {
			p.recordErr = err
			continue
		}
		p.record = &r
	}
	return photos, nil
}

type photoEntry struct {
	File string `json:"file"`
	JPEG bool   `json:"jpeg,omitempty"`
	// From the photo record.
	Profile     string   `json:"profile,omitempty"`
	JPEGLevel   float64  `json:"jpegLevel,omitempty"`
	RecordError string   `json:"recordError,omitempty"`
	SameName    []string `json:"sameName,omitempty"`
}

type photoList struct {
	Folder string       `json:"folder"`
	Photos []photoEntry `json:"photos"`
}

func (s *Server) listPhotos(w http.ResponseWriter, r *http.Request) {
	photos, err := readPhotos(s.out)
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("can't read %s: %w", s.out, err))
		return
	}
	list := photoList{
		Folder: s.out,
		Photos: []photoEntry{},
	}
	for _, p := range photos {
		entry := photoEntry{
			File:     p.file,
			JPEG:     p.jpeg,
			SameName: p.sameName,
		}
		if p.record != nil {
			entry.Profile = p.record.Profile.Name
			entry.JPEGLevel = p.record.Profile.JPEGLevel
		}
		if p.recordErr != nil {
			entry.RecordError = p.recordErr.Error()
		}
		list.Photos = append(list.Photos, entry)
	}
	writeJSON(w, http.StatusOK, list)
}

type jpegRequest struct {
	File string `json:"file"`
	// Profile is the saved profile to use. Without it, the copy in the photo
	// record is used.
	Profile string `json:"profile"`
	// JPEGLevel replaces the profile's for this JPEG.
	JPEGLevel *float64 `json:"jpegLevel"`
	Replace   bool     `json:"replace"`
}

type jpegResponse struct {
	File          string  `json:"file"`
	JPEG          string  `json:"jpeg"`
	Folder        string  `json:"folder"`
	Profile       string  `json:"profile"`
	JPEGLevel     float64 `json:"jpegLevel"`
	ExposureError float64 `json:"exposureError"`
	Large         bool    `json:"large,omitempty"`
	// Clipped is whether the sampling region was, so the JPEG has the white
	// balance saved with the profile, and the exposure error is taken as 0.
	Clipped bool `json:"clipped,omitempty"`
	// RecordError is why the JPEG has no photo record.
	RecordError string `json:"recordError,omitempty"`
}

// createJPEG makes a JPEG and its photo record from a saved photo. It never
// writes the photo itself.
func (s *Server) createJPEG(w http.ResponseWriter, r *http.Request) {
	var req jpegRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	// For the finer reason only: photoBase() checks the name too.
	if err := output.CheckName(req.File); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("file: %w", err))
		return
	}
	base, ok := photoBase(req.File)
	if !ok {
		writeError(w, http.StatusBadRequest, fmt.Errorf("%s is not a saved photo", req.File))
		return
	}
	if req.JPEGLevel != nil && !(*req.JPEGLevel > 0 && *req.JPEGLevel <= 1) {
		writeError(w, http.StatusBadRequest, errors.New("the JPEG level must be above 0 and at most 1"))
		return
	}
	// Answered after jpegFromPhoto() has freed the slot, as for a capture.
	made, failure := s.jpegFromPhoto(req, base)
	if failure != nil {
		writeJSON(w, failure.code, failure)
		return
	}
	writeJSON(w, http.StatusCreated, made)
}

// jpegFromPhoto takes the job slot and saves the JPEG and record of the photo
// req.File. Until the new JPEG is saved, the old JPEG and record stay as they
// are, or the record is put back.
func (s *Server) jpegFromPhoto(req jpegRequest, base string) (jpegResponse, *captureFailure) {
	running, ok := s.begin(jpegJob)
	if !ok {
		return jpegResponse{}, busy(running)
	}
	defer s.end()

	photos, err := readPhotos(s.out)
	if err != nil {
		return jpegResponse{}, failed(http.StatusInternalServerError, fmt.Errorf("can't read %s: %w", s.out, err))
	}
	// So the name always comes from the folder itself.
	i := slices.IndexFunc(photos, func(p savedPhoto) bool { return p.file == req.File })
	if i < 0 {
		return jpegResponse{}, failed(http.StatusNotFound, fmt.Errorf("there is no photo %s in %s", req.File, s.out))
	}
	photo := photos[i]
	if len(photo.sameName) > 0 {
		// Sorted, so that each of them gets the same text.
		names := slices.Sorted(slices.Values(append([]string{photo.file}, photo.sameName...)))
		return jpegResponse{}, &captureFailure{
			code:     http.StatusConflict,
			Error:    listNames(names) + " have the same name. Move one away.",
			SameName: photo.sameName,
		}
	}

	p, code, err := s.jpegProfile(req.Profile, photo)
	if err != nil {
		return jpegResponse{}, failed(code, err)
	}
	if req.JPEGLevel != nil {
		p.JPEGLevel = *req.JPEGLevel
	}
	// The coin was photographed that way, whichever profile is used.
	adjust := 0.0
	if photo.record != nil {
		adjust = photo.record.Adjust
	}

	jpegName := base + ".jpg"
	recordName := record.FileName(base)
	// Asked of the folder, since some folders ignore case.
	jpegThere, err := output.Exists(s.out, jpegName)
	if err != nil {
		return jpegResponse{}, failed(http.StatusInternalServerError, err)
	}
	recordThere, err := output.Exists(s.out, recordName)
	if err != nil {
		return jpegResponse{}, failed(http.StatusInternalServerError, err)
	}
	if !req.Replace && jpegThere {
		return jpegResponse{}, alreadyThere(jpegName)
	}
	if !req.Replace && recordThere {
		return jpegResponse{}, alreadyThere(recordName)
	}

	data, err := os.ReadFile(filepath.Join(s.out, photo.file))
	if err != nil {
		return jpegResponse{}, failed(http.StatusInternalServerError, err)
	}
	made, err := makeJPEG(data, &p, adjust)
	if err != nil {
		f := failed(http.StatusUnprocessableEntity, err)
		f.Clipped = errors.Is(err, calibrate.ErrClipped)
		if made.correction != nil {
			f.ExposureError = &made.correction.Error
		}
		return jpegResponse{}, f
	}

	// The record goes first, so that it is never beside another JPEG than its own.
	var oldRecord []byte
	recordPath := filepath.Join(s.out, recordName)
	if recordThere {
		oldRecord, err = os.ReadFile(recordPath)
		if err != nil {
			return jpegResponse{}, failed(http.StatusInternalServerError, fmt.Errorf("the old %s can't be read: %w", recordName, err))
		}
		if err := removeFile(recordPath); err != nil {
			return jpegResponse{}, failed(http.StatusInternalServerError, fmt.Errorf("the old %s can't be removed: %w", recordName, err))
		}
	}
	if err := output.Save(s.out, jpegName, made.data, true); err != nil {
		return jpegResponse{}, failed(http.StatusInternalServerError, s.notSaved(base, err, oldRecord))
	}

	stops := made.correction.Error
	saved := jpegResponse{
		File:          photo.file,
		JPEG:          jpegName,
		Folder:        s.out,
		Profile:       p.Name,
		JPEGLevel:     p.JPEGLevel,
		ExposureError: stops,
		Large:         math.Abs(stops) > p.Tolerance+largeMargin,
		Clipped:       made.correction.FromReference,
	}
	err = record.Save(s.out, base, record.Record{Profile: p, Adjust: adjust}, true)
	if err != nil {
		saved.RecordError = fmt.Sprintf("%s could not be saved: %v", recordName, err)
	}
	return saved, nil
}

// jpegProfile returns the saved profile name, or without a name the copy in the
// photo's record. On an error it also returns the status code for it.
func (s *Server) jpegProfile(name string, photo savedPhoto) (profile.Profile, int, error) {
	if name != "" {
		return s.loadProfile(name)
	}
	if !photo.recordFile {
		return profile.Profile{}, http.StatusBadRequest, errors.New("this photo has no photo record, so choose a profile")
	}
	if photo.recordErr != nil {
		return profile.Profile{}, http.StatusBadRequest, photo.recordErr
	}
	// A record can be edited by hand.
	if err := calibrate.Ready(photo.record.Profile); err != nil {
		return profile.Profile{}, http.StatusBadRequest, fmt.Errorf("%s: %w", record.FileName(photo.base), err)
	}
	return photo.record.Profile, 0, nil
}

// notSaved says why the JPEG of base was not saved, puts oldRecord back if it
// is not nil, and says what is still there.
func (s *Server) notSaved(base string, err error, oldRecord []byte) error {
	jpegName := base + ".jpg"
	recordName := record.FileName(base)
	msg := fmt.Sprintf("%s could not be saved: %v", jpegName, err)
	info, statErr := os.Lstat(filepath.Join(s.out, jpegName))
	oldJPEG := statErr == nil && info.Mode().IsRegular()
	recordBack := false
	if oldRecord != nil {
		err := output.Save(s.out, recordName, oldRecord, true)
		if err != nil {
			msg += fmt.Sprintf("; the photo record %s is lost: %v", recordName, err)
		}
		recordBack = err == nil
	}
	switch {
	case oldJPEG && recordBack:
		msg += "; the old JPEG and its photo record are still there"
	case oldJPEG:
		msg += "; the old JPEG is still there"
	case recordBack:
		msg += "; the photo record is still there"
	}
	return errors.New(msg)
}

// listNames returns "a and b", or "a, b and c".
func listNames(names []string) string {
	last := len(names) - 1
	if last == 0 {
		return names[0]
	}
	return strings.Join(names[:last], ", ") + " and " + names[last]
}
