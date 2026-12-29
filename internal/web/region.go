package web

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"

	"github.com/jlegate/coinbench/internal/calibrate"
	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/raw"
)

const (
	// unevenLimit is how far a tile of a sampling region may be from a flat,
	// tilted plane, in stops.
	unevenLimit = 0.1

	// minRegion is the smallest sampling region each way, in fractions of the frame.
	minRegion = 0.02
)

var (
	errTooSmallForCamera = errors.New("the sampling region is too small for this camera's photos")
	errNotEven           = errors.New("the region is not even: a shadow, a coin or an edge may be in it")
)

// keptMeasurement is the newest measurement that passed. Only it can be saved.
type keptMeasurement struct {
	// A random id, never a counter: after a restart a counter would give an old
	// page's id to another measurement.
	id     string
	loaded profile.Profile // as it was loaded for the measurement
	saved  profile.Profile // with the new region and the reference
	// The photo's settings that differ from the profile's, if they can be
	// stored in it. nil otherwise.
	settings []difference
}

// colors is the average of a region, 0 is black and 1 is clipped.
type colors struct {
	Red   float64 `json:"red"`
	Green float64 `json:"green"`
	Blue  float64 `json:"blue"`
}

// carryOver is the profile's target and JPEG level, scaled to the new region.
type carryOver struct {
	Stops        float64 `json:"stops"` // the new place against the old one, over 0 if brighter
	OldTarget    float64 `json:"oldTarget"`
	Target       float64 `json:"target"`
	OldJPEGLevel float64 `json:"oldJPEGLevel"`
	JPEGLevel    float64 `json:"jpegLevel"`
}

// measureResponse is a measurement that passed, with its id, or one that was
// refused, with the reason and the values there are.
type measureResponse struct {
	Measurement string         `json:"measurement,omitempty"`
	Refused     string         `json:"refused,omitempty"`
	Region      profile.Region `json:"region"`
	*colors
	Uneven    *float64     `json:"uneven,omitempty"` // in stops
	CarryOver *carryOver   `json:"carryOver,omitempty"`
	AF        bool         `json:"af,omitempty"`
	Differs   []difference `json:"differs,omitempty"`
	// What the page's fields start with, and which of them are the photo's.
	Target    float64  `json:"target,omitempty"`
	JPEGLevel float64  `json:"jpegLevel,omitempty"`
	FromPhoto []string `json:"fromPhoto,omitempty"`
	// CanSaveSettings is whether the save can also store the photo's settings
	// that differ.
	CanSaveSettings bool `json:"canSaveSettings,omitempty"`
}

type regionResponse struct {
	Region    profile.Region `json:"region"`
	Target    float64        `json:"target"`
	JPEGLevel float64        `json:"jpegLevel"`
}

// measure takes a photo that is not kept, and measures a region of it as a new
// sampling region of the profile. It writes nothing. A measurement that passes
// becomes the kept one.
func (s *Server) measure(w http.ResponseWriter, r *http.Request) {
	p, code, err := s.loadSaved(r.PathValue("name"), http.StatusNotFound)
	if err != nil {
		writeError(w, code, err)
		return
	}
	var req struct {
		X *float64 `json:"x"`
		Y *float64 `json:"y"`
		W *float64 `json:"w"`
		H *float64 `json:"h"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	if req.X == nil || req.Y == nil || req.W == nil || req.H == nil {
		writeError(w, http.StatusBadRequest, errors.New("the sampling region needs x, y, w and h"))
		return
	}
	region := roundRegion(profile.Region{
		X: *req.X,
		Y: *req.Y,
		W: *req.W,
		H: *req.H,
	})
	// p is valid, so only the region can fail.
	withRegion := p
	withRegion.SamplingRegion = region
	if err := withRegion.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if region.W < minRegion || region.H < minRegion {
		writeError(w, http.StatusBadRequest, fmt.Errorf("the sampling region is too small: it has to be at least %v%% of the frame each way", minRegion*100))
		return
	}
	// Answered after the slot is free, as for a capture.
	answer, failure := s.measurePhoto(r.Context(), p, region)
	if failure != nil {
		writeJSON(w, failure.code, failure)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

// measurePhoto takes the job slot and a photo, and measures region in it.
func (s *Server) measurePhoto(ctx context.Context, p profile.Profile, region profile.Region) (measureResponse, *captureFailure) {
	running, ok := s.begin(captureJob)
	if !ok {
		return measureResponse{}, busy(running)
	}
	defer s.end()
	taken, failure := s.shoot(ctx, &p, 0)
	if failure != nil {
		return measureResponse{}, failure
	}
	image, err := raw.Decode(taken.photo.Data)
	if err != nil {
		return measureResponse{}, failed(http.StatusInternalServerError, fmt.Errorf("the photo can't be read as a RAW file: %w", err))
	}
	defer image.Close()

	answer := measureResponse{
		Region:  region,
		AF:      taken.photo.AF,
		Differs: taken.differs,
	}
	var refused error
	answer.colors, answer.Uneven, refused = inspect(image, region)
	refused = advise(refused)
	if refused == nil {
		answer.CarryOver, refused = carry(image, p, region, answer.Green)
	}
	if refused != nil {
		answer.Refused = refused.Error()
		return answer, nil
	}

	kept := keptMeasurement{
		id:     rand.Text(),
		loaded: p,
		saved:  p,
	}
	kept.saved.SamplingRegion = region
	// inspect() has passed, so no color is 0.
	kept.saved.Reference = profile.RB{
		R: round4(answer.Red / answer.Green),
		B: round4(answer.Blue / answer.Green),
	}
	if taken.storable && len(taken.differs) > 0 {
		kept.settings = taken.differs
		answer.CanSaveSettings = true
	}
	answer.Target, answer.JPEGLevel, answer.FromPhoto = startNumbers(p, answer.CarryOver, answer.Green)
	answer.Measurement = kept.id
	s.keptMu.Lock()
	s.kept = &kept
	s.keptMu.Unlock()
	return answer, nil
}

// inspect measures r in image. It returns the values it has, and why r can't be
// a sampling region, or nil. The reason says nothing of what helps, since that
// differs for the new region and the old one.
func inspect(image *raw.Image, r profile.Region) (*colors, *float64, error) {
	uneven, unevenErr := image.Unevenness(raw.Region(r))
	if errors.Is(unevenErr, raw.ErrFewPixels) {
		return nil, nil, errTooSmallForCamera
	}
	m, err := image.Measure(raw.Region(r))
	if err != nil {
		return nil, nil, err
	}
	c := &colors{
		Red:   m.R,
		Green: m.G,
		Blue:  m.B,
	}
	// The rules of calibrate.Correct().
	if m.Clipped > 0 || max(m.R, m.G, m.B) >= 1 {
		return c, nil, fmt.Errorf("%w: %d pixels are at the limit", calibrate.ErrClipped, m.Clipped)
	}
	if min(m.R, m.G, m.B) < calibrate.MinLevel {
		return c, nil, fmt.Errorf("%w: a color is more than %v stops below clipping", calibrate.ErrTooDark, -math.Log2(calibrate.MinLevel))
	}
	// The average isn't dark, so a part of the region is far darker than the rest.
	if errors.Is(unevenErr, raw.ErrNotAbove0) {
		return c, nil, fmt.Errorf("%w. Parts of it are near black", errNotEven)
	}
	if unevenErr != nil {
		return c, nil, unevenErr
	}
	if uneven > unevenLimit {
		return c, &uneven, fmt.Errorf("%w. It is off by %.3f stop, and the limit is %v", errNotEven, uneven, unevenLimit)
	}
	return c, &uneven, nil
}

// advise adds what helps to why the new region was refused.
func advise(refused error) error {
	switch {
	case errors.Is(refused, errTooSmallForCamera):
		return fmt.Errorf("%w: make it larger", refused)
	case errors.Is(refused, calibrate.ErrClipped):
		return fmt.Errorf("%w. Use a faster shutter, or move the region", refused)
	}
	return refused
}

// adviseOld says why the old region was refused, and what helps. Moving the
// region is what was asked, so that is never the advice.
func adviseOld(refused error) error {
	advice := "Write the new region into the profile's file by hand"
	switch {
	case errors.Is(refused, errTooSmallForCamera):
		advice = "It is too small to be checked, so write the new region into the profile's file by hand"
	case errors.Is(refused, calibrate.ErrClipped):
		advice = "Use a faster shutter and measure again"
	case errors.Is(refused, calibrate.ErrTooDark):
		advice = "Use a slower shutter and measure again"
	case errors.Is(refused, errNotEven):
		advice = "Take away what lies in it and measure again. If it can't be cleared, write the new region into the profile's file by hand"
	}
	return fmt.Errorf("the old sampling region can't be used in this photo (%w), so the target and the JPEG brightness can't be carried over. %s", refused, advice)
}

// carry scales p's target and JPEG level by how much brighter green is in the
// new region than in p's own, in the same photo. So photos stay as bright as
// before. It returns nil when nothing changes.
func carry(image *raw.Image, p profile.Profile, region profile.Region, green float64) (*carryOver, error) {
	// Rounded, so that a region written by hand with more decimals, sent back as
	// the page shows it, is the same region, though its pixels may differ by one.
	old := roundRegion(p.SamplingRegion)
	if old == (profile.Region{}) || old == region || p.Target == 0 && p.JPEGLevel == 0 {
		return nil, nil
	}
	oldColors, _, err := inspect(image, p.SamplingRegion)
	if err != nil {
		return nil, adviseOld(err)
	}
	ratio := green / oldColors.Green
	c := carryOver{
		Stops:        math.Log2(ratio),
		OldTarget:    p.Target,
		Target:       round4(p.Target * ratio),
		OldJPEGLevel: p.JPEGLevel,
		JPEGLevel:    round4(p.JPEGLevel * ratio),
	}
	if c.Target == round4(p.Target) && c.JPEGLevel == round4(p.JPEGLevel) {
		return nil, nil
	}
	if c.JPEGLevel > 1 {
		return nil, fmt.Errorf("the new place is %.2f stop brighter than the old one, and the JPEG brightness would go over 1. Choose a darker place, or lower jpegLevel in the file first", c.Stops)
	}
	if c.Target >= 1 {
		return nil, fmt.Errorf("the new place is %.2f stop brighter than the old one, and the target would reach 1. Choose a darker place, or lower target in the file first", c.Stops)
	}
	// 0 is "not set".
	if p.JPEGLevel > 0 && c.JPEGLevel == 0 {
		return nil, fmt.Errorf("the new place is %.2f stop darker than the old one, and the JPEG brightness would round to 0. Choose a brighter place", -c.Stops)
	}
	if p.Target > 0 && c.Target == 0 {
		return nil, fmt.Errorf("the new place is %.2f stop darker than the old one, and the target would round to 0. Choose a brighter place", -c.Stops)
	}
	return &c, nil
}

// startNumbers returns what the target and the JPEG level start with: p's own,
// or the carried ones. One that is still 0 is the photo's, and is named in
// fromPhoto. The JPEG level is then as bright as in a plain JPEG.
func startNumbers(p profile.Profile, c *carryOver, green float64) (target, jpegLevel float64, fromPhoto []string) {
	target, jpegLevel = p.Target, p.JPEGLevel
	if c != nil {
		target, jpegLevel = c.Target, c.JPEGLevel
	}
	if target == 0 {
		target = round4(green)
		fromPhoto = append(fromPhoto, "target")
	}
	if jpegLevel == 0 {
		jpegLevel = min(round4(green*plainGain), 1)
		fromPhoto = append(fromPhoto, "jpegLevel")
	}
	return target, jpegLevel, fromPhoto
}

// saveRegion saves the kept measurement as the profile's sampling region, with
// the target and the JPEG level of the request, if the request names it and the
// profile's file is as it was measured. With saveSettings it also stores the
// photo's settings. The profile has to be one that can take photos.
func (s *Server) saveRegion(w http.ResponseWriter, r *http.Request) {
	if s.profilesErr != nil {
		writeError(w, http.StatusInternalServerError, s.profilesErr)
		return
	}
	var req struct {
		Measurement  string   `json:"measurement"`
		Target       *float64 `json:"target"`
		JPEGLevel    *float64 `json:"jpegLevel"`
		SaveSettings bool     `json:"saveSettings"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, fmt.Errorf("bad request: %w", err))
		return
	}
	if req.Measurement == "" {
		writeError(w, http.StatusBadRequest, errors.New("the request names no measurement"))
		return
	}
	if req.Target == nil || req.JPEGLevel == nil {
		writeError(w, http.StatusBadRequest, errors.New("the save needs a target and a JPEG brightness"))
		return
	}
	// A file may hold 0 for a number that isn't set yet, but a save sets both.
	if !(*req.Target > 0 && *req.Target < 1) {
		writeError(w, http.StatusBadRequest, errors.New("the target must be above 0 and below 1"))
		return
	}
	if !(*req.JPEGLevel > 0 && *req.JPEGLevel <= 1) {
		writeError(w, http.StatusBadRequest, errors.New("the JPEG brightness must be above 0 and at most 1"))
		return
	}
	name := r.PathValue("name")

	// So that two saves can't cross.
	s.keptMu.Lock()
	defer s.keptMu.Unlock()
	kept := s.kept
	if kept == nil || kept.id != req.Measurement || kept.loaded.Name != name {
		writeError(w, http.StatusConflict, errors.New("this measurement is not the newest one any more, or coinbench was started again. Measure again"))
		return
	}
	p, code, err := s.loadSaved(name, http.StatusNotFound)
	if code == http.StatusNotFound {
		err = errors.New("the profile was deleted after the measurement")
	}
	if err != nil {
		writeError(w, code, err)
		return
	}
	if p != kept.loaded {
		writeError(w, http.StatusConflict, errors.New("the profile's file has changed since the measurement. Measure again"))
		return
	}
	p = kept.saved
	p.Target = *req.Target
	p.JPEGLevel = *req.JPEGLevel
	if req.SaveSettings {
		if kept.settings == nil {
			writeError(w, http.StatusBadRequest, errors.New("the photo has no settings that can be saved in the profile"))
			return
		}
		for _, d := range kept.settings {
			setExposure(&p, d.Setting, d.Camera)
		}
	}
	// What a photo asks of the profile.
	if err := calibrate.Ready(p); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.profiles.Save(p, true); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	s.kept = nil
	writeJSON(w, http.StatusOK, regionResponse{
		Region:    p.SamplingRegion,
		Target:    p.Target,
		JPEGLevel: p.JPEGLevel,
	})
}

func roundRegion(r profile.Region) profile.Region {
	return profile.Region{
		X: round4(r.X),
		Y: round4(r.Y),
		W: round4(r.W),
		H: round4(r.H),
	}
}

// round4 rounds to four decimals.
func round4(v float64) float64 {
	return math.Round(v*1e4) / 1e4
}
