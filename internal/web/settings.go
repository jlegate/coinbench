package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/session"
)

// A request that the session hasn't started after this long is not run. It
// has to outlast the first live view frame, which can take over a second.
const busyTimeout = 3 * time.Second

var errBusy = errors.New("the camera is busy")

var settingNames = []camera.Setting{camera.ISO, camera.Shutter, camera.Aperture}

type setting struct {
	Value   string   `json:"value"`
	Choices []string `json:"choices"`
	// Slow is the shutter's choices that are slower than
	// camera.SlowestShutter. Only the shutter has it.
	Slow []string `json:"slow,omitempty"`
}

func (s *Server) settings(w http.ResponseWriter, r *http.Request) {
	all := make(map[camera.Setting]setting)
	err := s.do(r.Context(), func(cam camera.Camera) error {
		for _, name := range settingNames {
			value, choices, err := cam.Setting(name)
			if err != nil {
				return err
			}
			// The page expects a list, also when it is empty.
			if choices == nil {
				choices = []string{}
			}
			all[name] = setting{
				Value:   value,
				Choices: choices,
			}
		}
		return nil
	})
	if err != nil {
		writeError(w, errorCode(err), err)
		return
	}
	shutter := all[camera.Shutter]
	shutter.Slow = slowShutters(shutter.Choices)
	all[camera.Shutter] = shutter
	writeJSON(w, http.StatusOK, all)
}

// slowShutters returns the choices that are slower than camera.SlowestShutter,
// in their order. A choice that doesn't read as a time is left out.
func slowShutters(choices []string) []string {
	var slow []string
	for _, name := range choices {
		seconds, err := camera.ShutterSeconds(name)
		if err != nil || seconds <= camera.SlowestShutter {
			continue
		}
		slow = append(slow, name)
	}
	return slow
}

func (s *Server) changeSetting(w http.ResponseWriter, r *http.Request) {
	var change struct {
		Setting camera.Setting `json:"setting"`
		Value   string         `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&change); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	// Checked here, so the answer is the same without a camera.
	if !slices.Contains(settingNames, change.Setting) {
		writeError(w, http.StatusBadRequest, fmt.Errorf("unknown setting %q", change.Setting))
		return
	}
	err := s.do(r.Context(), func(cam camera.Camera) error {
		return cam.SetSetting(change.Setting, change.Value)
	})
	if err != nil {
		writeError(w, errorCode(err), err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// do runs fn() with the camera, between two live view frames. If the session
// doesn't get to it within busyTimeout, fn() never runs.
func (s *Server) do(ctx context.Context, fn func(camera.Camera) error) error {
	// Do() would wait for a try to connect, which can take a minute.
	if !s.session.Status().Connected {
		return session.ErrNotConnected
	}
	ctx, cancel := context.WithTimeout(ctx, busyTimeout)
	defer cancel()
	err := s.session.Do(ctx, fn)
	// Do() only returns this when fn() never ran.
	if errors.Is(err, context.DeadlineExceeded) {
		return errBusy
	}
	return err
}

// errorCode is the HTTP status for an error from do().
func errorCode(err error) int {
	switch {
	case errors.Is(err, camera.ErrNotOffered):
		return http.StatusBadRequest
	case errors.Is(err, camera.ErrNotManual),
		errors.Is(err, errUnusable),
		errors.Is(err, errNotAChoice),
		errors.Is(err, camera.ErrLiveViewOff):
		return http.StatusConflict
	case errors.Is(err, errBusy),
		errors.Is(err, camera.ErrNotReady),
		errors.Is(err, session.ErrNotConnected),
		errors.Is(err, camera.ErrDisconnected):
		return http.StatusServiceUnavailable
	}
	return http.StatusInternalServerError
}
