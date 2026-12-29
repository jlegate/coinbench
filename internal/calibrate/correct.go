// Package calibrate works out how to make photos match each other.
package calibrate

import (
	"errors"
	"fmt"
	"math"

	"github.com/jlegate/coinbench/internal/profile"
)

// MaxAdjust is the largest adjustment for a coin either way, in stops.
const MaxAdjust = 3

// MinLevel is 10 stops below clipping. A lens cap is darker, a background isn't.
const MinLevel = 1.0 / 1024

var (
	ErrClipped = errors.New("the sampling region is clipped")
	ErrTooDark = errors.New("the sampling region is too dark to measure")
)

// Measurement is the average of the sampling region in one photo, in linear
// light. 0 is black and 1 is clipped. It has the fields of raw.Measurement, so one
// converts to the other, and this package doesn't need LibRaw.
type Measurement struct {
	R, G, B float64
	Clipped int // clipped pixels
}

// Correction turns one photo into a JPEG that matches the others.
type Correction struct {
	Red, Blue float64 // white balance multipliers, green's is 1
	Error     float64 // how far the photo is from the target in stops, over 0 if it is too dark
	Gain      float64
	// FromReference is whether the sampling region was clipped, so the white
	// balance comes from the profile's Reference and Error is taken as 0.
	FromReference bool
}

// Correct works out the correction for a photo taken with p. adjust makes the
// coin brighter or darker than the profile says, in stops. When a brighter
// adjustment has clipped the sampling region, the white balance comes from the
// profile's Reference, if it has one.
func Correct(p profile.Profile, m Measurement, adjust float64) (Correction, error) {
	if err := ready(p); err != nil {
		return Correction{}, err
	}
	if err := CheckAdjust(adjust); err != nil {
		return Correction{}, err
	}
	tint := p.Tint
	if tint == (profile.RB{}) { // no grey card yet
		tint = profile.RB{R: 1, B: 1}
	}
	clipped := m.Clipped > 0 || max(m.R, m.G, m.B) >= 1
	if clipped && adjust > 0 && p.Reference != (profile.RB{}) {
		return inRange(Correction{
			Red:           tint.R / p.Reference.R,
			Blue:          tint.B / p.Reference.B,
			Gain:          p.JPEGLevel / p.Target,
			FromReference: true,
		})
	}
	if clipped && adjust > 0 {
		return Correction{}, fmt.Errorf("%w, and the profile has no saved background color to use instead", ErrClipped)
	}
	if clipped {
		return Correction{}, ErrClipped
	}
	if min(m.R, m.G, m.B) < MinLevel {
		return Correction{}, ErrTooDark
	}

	stops := math.Log2(p.Target * math.Exp2(adjust) / m.G)
	return inRange(Correction{
		Red:   tint.R * m.G / m.R,
		Blue:  tint.B * m.G / m.B,
		Error: stops,
		Gain:  p.JPEGLevel / p.Target * math.Exp2(stops),
	})
}

// inRange returns c, or an error for a measurement of NaN, or a tiny or huge
// number in the profile.
func inRange(c Correction) (Correction, error) {
	for _, v := range []float64{c.Red, c.Blue, c.Gain} {
		if !(v > 0 && v <= math.MaxFloat64) {
			return Correction{}, errors.New("the correction is out of range")
		}
	}
	return c, nil
}

// ready reports why p can't be used to correct a photo, or nil.
func ready(p profile.Profile) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p.Target == 0 || p.JPEGLevel == 0 {
		return errors.New("the profile has no target yet")
	}
	return nil
}
