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
	Profiles []string `json:"profiles"`
}

// listProfiles answers with the names of the saved profiles.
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
	if names == nil {
		names = []string{} // null otherwise
	}
	writeJSON(w, http.StatusOK, profilesResponse{Profiles: names})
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
