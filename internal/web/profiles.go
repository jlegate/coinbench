package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/http"
	"slices"
	"strings"

	"github.com/jlegate/coinbench/internal/calibrate"
	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
)

var errUnusable = errors.New("which a profile can't set the camera to")

type profilesResponse struct {
	Profiles []listedProfile `json:"profiles"`
}

// listedProfile is a profile's name, its camera settings, its sampling region,
// its target and its JPEG level. One that the profile doesn't have is left out.
// A broken profile has its name and the reason.
type listedProfile struct {
	Name           string         `json:"name"`
	ISO            string         `json:"iso,omitempty"`
	Aperture       string         `json:"aperture,omitempty"`
	Shutter        string         `json:"shutter,omitempty"`
	SamplingRegion profile.Region `json:"samplingRegion,omitzero"`
	Target         float64        `json:"target,omitempty"`
	JPEGLevel      float64        `json:"jpegLevel,omitempty"`
	Error          string         `json:"error,omitempty"`
}

// listProfiles answers with the saved profiles, their camera settings, their
// sampling regions and their targets.
func (s *Server) listProfiles(w http.ResponseWriter, r *http.Request) {
	if s.profilesErr != nil {
		writeError(w, http.StatusInternalServerError, s.profilesErr)
		return
	}
	names, err := s.profiles.List()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	listed := []listedProfile{} // null without it
	for _, name := range names {
		// On an error p is empty, so a broken profile has only its name and
		// the reason.
		p, err := s.profiles.Load(name)
		item := newListedProfile(name, p)
		if err != nil {
			item.Error = err.Error()
		}
		listed = append(listed, item)
	}
	writeJSON(w, http.StatusOK, profilesResponse{Profiles: listed})
}

func newListedProfile(name string, p profile.Profile) listedProfile {
	return listedProfile{
		Name:           name,
		ISO:            p.ISO,
		Aperture:       p.Aperture,
		Shutter:        p.Shutter,
		SamplingRegion: p.SamplingRegion,
		Target:         p.Target,
		JPEGLevel:      p.JPEGLevel,
	}
}

// createProfile saves a new profile with the camera's current settings. The
// rest of it is not set, so photos can't be taken with it yet.
func (s *Server) createProfile(w http.ResponseWriter, r *http.Request) {
	if s.profilesErr != nil {
		writeError(w, http.StatusInternalServerError, s.profilesErr)
		return
	}
	var request struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	p := profile.Profile{
		Name:      strings.TrimSpace(request.Name),
		Tolerance: profile.MinTolerance,
	}
	// Checked here, so the answer is the same without a camera.
	if err := p.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	err := s.do(r.Context(), func(cam camera.Camera) error {
		return readExposure(cam, &p)
	})
	if err != nil {
		writeError(w, errorCode(err), err)
		return
	}
	err = s.profiles.Save(p, false)
	if errors.Is(err, fs.ErrExist) {
		writeError(w, http.StatusConflict, fmt.Errorf("there is already a profile %q", p.Name))
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, newListedProfile(p.Name, p))
}

// readExposure puts the camera's ISO, shutter and aperture in p. It returns
// errUnusable for a value that the camera couldn't be set to later, such as bulb.
func readExposure(cam camera.Camera, p *profile.Profile) error {
	// For a few seconds a camera can report all three as automatic, and the
	// aperture then looks like that of a lens without contacts. With the aperture
	// in the middle, the ISO or the shutter gives that away.
	for _, name := range []camera.Setting{camera.ISO, camera.Aperture, camera.Shutter} {
		value, choices, err := cam.Setting(name)
		if err != nil {
			return err
		}
		// A lens without contacts. The profile leaves its aperture alone.
		if name == camera.Aperture && len(choices) == 0 {
			continue
		}
		if !slices.Contains(choices, value) {
			return fmt.Errorf("the %s is %q, %w", name, value, errUnusable)
		}
		setExposure(p, name, value)
	}
	return nil
}

// setExposure puts value in p as its ISO, shutter or aperture.
func setExposure(p *profile.Profile, name camera.Setting, value string) {
	switch name {
	case camera.ISO:
		p.ISO = value
	case camera.Shutter:
		p.Shutter = value
	case camera.Aperture:
		p.Aperture = value
	}
}

// deleteProfile doesn't open the profile, so a broken one can be deleted too.
func (s *Server) deleteProfile(w http.ResponseWriter, r *http.Request) {
	if s.profilesErr != nil {
		writeError(w, http.StatusInternalServerError, s.profilesErr)
		return
	}
	name := r.PathValue("name")
	err := s.profiles.Delete(name)
	if errors.Is(err, fs.ErrNotExist) {
		writeError(w, http.StatusNotFound, fmt.Errorf("unknown profile %q", name))
		return
	}
	// The file can't be removed. Every other error is about the name.
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// loadProfile returns a profile that photos can be corrected with. On an error
// it also returns the status code for it.
func (s *Server) loadProfile(name string) (profile.Profile, int, error) {
	p, code, err := s.loadSaved(name, http.StatusBadRequest)
	if err != nil {
		return profile.Profile{}, code, err
	}
	if err := calibrate.Ready(p); err != nil {
		return profile.Profile{}, http.StatusBadRequest, err
	}
	return p, 0, nil
}

// loadSaved returns the saved profile name, which may be unfinished. On an
// error it also returns the status code for it, which is missing if there is
// no such profile.
func (s *Server) loadSaved(name string, missing int) (profile.Profile, int, error) {
	if s.profilesErr != nil {
		return profile.Profile{}, http.StatusInternalServerError, s.profilesErr
	}
	p, err := s.profiles.Load(name)
	if errors.Is(err, fs.ErrNotExist) {
		return profile.Profile{}, missing, fmt.Errorf("unknown profile %q", name)
	}
	// The file is there but can't be read. Every other error is about the name
	// or what the file says.
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		return profile.Profile{}, http.StatusInternalServerError, err
	}
	if err != nil {
		return profile.Profile{}, http.StatusBadRequest, err
	}
	return p, 0, nil
}
