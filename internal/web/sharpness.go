package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/jlegate/coinbench/internal/sharpness"
)

var errNoFrame = errors.New("no live view frame for this stream")

// newestFrame is what live() keeps of a stream that has an id.
type newestFrame struct {
	frame []byte
	count int // the frame's number in its stream, from 1
}

type sharpnessResponse struct {
	Sharpness float64 `json:"sharpness"`
	Frame     int     `json:"frame"`
}

// sharpness scores the newest frame of the stream that the request names, or
// the part of it that x, y, w and h give. It never asks the camera.
func (s *Server) sharpness(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	kept, _ := s.streams.Load(query.Get("stream"))
	newest, ok := kept.(newestFrame)
	if !ok {
		writeError(w, http.StatusNotFound, errNoFrame)
		return
	}
	part, err := readPart(query)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	score, err := sharpness.ScorePart(newest.frame, part)
	if errors.Is(err, sharpness.ErrPart) {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, fmt.Errorf("can't read the frame: %w", err))
		return
	}
	writeJSON(w, http.StatusOK, sharpnessResponse{
		Sharpness: score,
		Frame:     newest.count,
	})
}

// readPart returns the part that x, y, w and h give, or the whole frame
// without any of them. Its errors wrap sharpness.ErrPart.
func readPart(query url.Values) (sharpness.Part, error) {
	names := []string{"x", "y", "w", "h"}
	given := 0
	for _, name := range names {
		if query.Has(name) {
			given++
		}
	}
	if given == 0 {
		return sharpness.Part{
			X: 0,
			Y: 0,
			W: 1,
			H: 1,
		}, nil
	}
	if given < len(names) {
		return sharpness.Part{}, fmt.Errorf("%w: give all of x, y, w and h, or none", sharpness.ErrPart)
	}
	var values [4]float64
	for i, name := range names {
		value, err := strconv.ParseFloat(query.Get(name), 64)
		if err != nil {
			return sharpness.Part{}, fmt.Errorf("%w: %s is %q, not a number", sharpness.ErrPart, name, query.Get(name))
		}
		values[i] = value
	}
	return sharpness.Part{
		X: values[0],
		Y: values[1],
		W: values[2],
		H: values[3],
	}, nil
}
