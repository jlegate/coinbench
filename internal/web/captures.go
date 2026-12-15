package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/output"
	"github.com/jlegate/coinbench/internal/session"
)

const (
	// The longest photo name without its extension. Linux allows 255 bytes,
	// which leaves 15 for the dot and the extension.
	maxBaseLength = 240

	captureJob = "capture"

	// The file that writable() saves and removes again.
	checkFile = ".coinbench-check"
)

type captureRequest struct {
	ID      string      `json:"id"`
	Side    output.Side `json:"side"`
	Replace bool        `json:"replace"`
}

type captureResponse struct {
	File   string `json:"file"`
	Folder string `json:"folder"`
	AF     bool   `json:"af,omitempty"`
}

// captureFailure is the answer to a capture that saved nothing.
type captureFailure struct {
	code  int
	Error string `json:"error"`
	// Running is the job that has the slot.
	Running string `json:"running,omitempty"`
	// Exists is the photo that is there already.
	Exists string `json:"exists,omitempty"`
}

func failed(code int, err error) *captureFailure {
	return &captureFailure{
		code:  code,
		Error: err.Error(),
	}
}

func alreadyThere(name string) *captureFailure {
	return &captureFailure{
		code:   http.StatusConflict,
		Error:  name + " is already there",
		Exists: name,
	}
}

// capture takes a photo and saves its RAW file in s.out. It checks all it can
// before the photo, as a photo that can't be saved is lost.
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
	// Answered after takePhoto() has freed the slot, so that the next
	// capture and status after the answer find it free.
	saved, failure := s.takePhoto(r.Context(), base, req.Replace)
	if failure != nil {
		writeJSON(w, failure.code, failure)
		return
	}
	writeJSON(w, http.StatusCreated, saved)
}

// takePhoto takes the job slot, takes the photo and saves it as base plus
// the photo's extension. Once the photo has started, it is saved even if ctx
// ends.
func (s *Server) takePhoto(ctx context.Context, base string, replace bool) (captureResponse, *captureFailure) {
	running, ok := s.begin(captureJob)
	if !ok {
		return captureResponse{}, &captureFailure{
			code:    http.StatusConflict,
			Error:   "a photo is being taken",
			Running: running,
		}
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

	var photo camera.Photo
	err := s.do(ctx, func(cam camera.Camera) error {
		var err error
		photo, err = cam.TakePhoto()
		return err
	})
	// The photo never started.
	if errors.Is(err, context.Canceled) {
		return captureResponse{}, failed(http.StatusServiceUnavailable, errors.New("coinbench is stopping"))
	}
	if err != nil {
		return captureResponse{}, failed(errorCode(err), err)
	}

	// A camera may name its file without an extension.
	ext := photo.Ext
	if ext == "" {
		ext = "raw"
	}
	name := base + "." + ext
	err = output.Save(s.out, name, photo.Data, replace)
	// With replace, this is a folder of that name.
	if !replace && errors.Is(err, fs.ErrExist) {
		return captureResponse{}, alreadyThere(name)
	}
	if err != nil {
		return captureResponse{}, failed(http.StatusInternalServerError, fmt.Errorf("the photo was taken but not saved as %s: %w", name, err))
	}
	return captureResponse{
		File:   name,
		Folder: s.out,
		AF:     photo.AF,
	}, nil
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
