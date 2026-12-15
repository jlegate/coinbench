package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/jlegate/coinbench/internal/camera"
)

// view is what live view shows, and how far the camera can magnify.
type view struct {
	Zoom    float64   `json:"zoom"`
	Part    part      `json:"part"`
	Choices []float64 `json:"choices"`
}

// part is a camera.Part under the page's names.
type part struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

func viewOf(cam camera.Camera) view {
	zoom, shown := cam.Magnification()
	return view{
		Zoom:    zoom,
		Part:    part(shown),
		Choices: cam.MagnificationChoices(),
	}
}

func (s *Server) magnification(w http.ResponseWriter, r *http.Request) {
	var v view
	err := s.do(r.Context(), func(cam camera.Camera) error {
		v = viewOf(cam)
		return nil
	})
	if err != nil {
		writeError(w, errorCode(err), err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// magnify answers with the view, as the camera moves a part near an edge.
func (s *Server) magnify(w http.ResponseWriter, r *http.Request) {
	// Pointers, so a field that is left out is not taken for 0.
	var change struct {
		Zoom *float64 `json:"zoom"`
		X    *float64 `json:"x"`
		Y    *float64 `json:"y"`
	}
	if err := json.NewDecoder(r.Body).Decode(&change); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	if change.Zoom == nil || change.X == nil || change.Y == nil {
		writeError(w, http.StatusBadRequest, errors.New("bad request: zoom, x and y are all needed"))
		return
	}
	var v view
	err := s.do(r.Context(), func(cam camera.Camera) error {
		if err := cam.SetMagnification(*change.Zoom, *change.X, *change.Y); err != nil {
			return err
		}
		v = viewOf(cam)
		return nil
	})
	if err != nil {
		writeError(w, errorCode(err), err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}
