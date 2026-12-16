package web

import (
	"errors"
	"fmt"
	"io/fs"
	"net/http"

	"github.com/jlegate/coinbench/internal/calibrate"
	"github.com/jlegate/coinbench/internal/profile"
)

type profilesResponse struct {
	Profiles []listedProfile `json:"profiles"`
}

// listedProfile is a profile's name and its camera settings. One that the
// profile doesn't have is left out.
type listedProfile struct {
	Name     string `json:"name"`
	ISO      string `json:"iso,omitempty"`
	Aperture string `json:"aperture,omitempty"`
	Shutter  string `json:"shutter,omitempty"`
}

// listProfiles answers with the saved profiles and their camera settings.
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
		// On an error p is empty, so a broken profile is listed by its name
		// alone. A photo with it gets the reason.
		p, _ := s.profiles.Load(name)
		listed = append(listed, listedProfile{
			Name:     name,
			ISO:      p.ISO,
			Aperture: p.Aperture,
			Shutter:  p.Shutter,
		})
	}
	writeJSON(w, http.StatusOK, profilesResponse{Profiles: listed})
}

// loadProfile returns a profile that photos can be corrected with. On an error
// it also returns the status code for it.
func (s *Server) loadProfile(name string) (*profile.Profile, int, error) {
	if s.profilesErr != nil {
		return nil, http.StatusInternalServerError, s.profilesErr
	}
	p, err := s.profiles.Load(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, http.StatusBadRequest, fmt.Errorf("unknown profile %q", name)
	}
	// The file is there but can't be read. Every other error is about the name
	// or what the file says.
	if _, ok := errors.AsType[*fs.PathError](err); ok {
		return nil, http.StatusInternalServerError, err
	}
	if err != nil {
		return nil, http.StatusBadRequest, err
	}
	if err := calibrate.Ready(p); err != nil {
		return nil, http.StatusBadRequest, err
	}
	return &p, 0, nil
}
