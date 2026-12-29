package calibrate

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/jlegate/coinbench/internal/profile"
)

var good = profile.Profile{
	Name:      "test",
	Target:    0.40,
	JPEGLevel: 0.80,
	Tolerance: profile.MinTolerance,
}

func near(a, b float64) bool {
	return math.Abs(a-b) < 1e-9
}

func TestCorrect(t *testing.T) {
	for _, tt := range []struct {
		name   string
		m      Measurement
		adjust float64
		want   Correction
	}{
		{"on target", Measurement{R: 0.40, G: 0.40, B: 0.40}, 0, Correction{Red: 1, Blue: 1, Error: 0, Gain: 2}},
		{"too dark, with a color", Measurement{R: 0.10, G: 0.20, B: 0.05}, 0, Correction{Red: 2, Blue: 4, Error: 1, Gain: 4}},
		{"too bright", Measurement{R: 0.80, G: 0.80, B: 0.80}, 0, Correction{Red: 1, Blue: 1, Error: -1, Gain: 1}},
		{"adjusted", Measurement{R: 0.20, G: 0.20, B: 0.20}, -1, Correction{Red: 1, Blue: 1, Error: 0, Gain: 2}},
		// JPEG() refuses a gain this high, but the error is still of use.
		{"far too dark", Measurement{R: 0.005, G: 0.005, B: 0.005}, 0, Correction{Red: 1, Blue: 1, Error: math.Log2(80), Gain: 160}},
		{"adjusted the most", Measurement{R: 0.40, G: 0.40, B: 0.40}, 3, Correction{Red: 1, Blue: 1, Error: 3, Gain: 16}},
	} {
		got, err := Correct(good, tt.m, tt.adjust)
		if err != nil || !near(got.Red, tt.want.Red) || !near(got.Blue, tt.want.Blue) || !near(got.Error, tt.want.Error) || !near(got.Gain, tt.want.Gain) {
			t.Errorf("%s: got %+v, %v, want %+v", tt.name, got, err, tt.want)
		}
	}
}

// The tint is the background's own color. With it a grey card comes out neutral.
func TestTintedBackground(t *testing.T) {
	p := good
	p.Tint = profile.RB{R: 0.98, B: 1.04}
	lightR, lightB := 0.7, 0.6 // what the camera reads for something neutral
	c, err := Correct(p, Measurement{
		R: 0.4 * lightR * p.Tint.R,
		G: 0.4,
		B: 0.4 * lightB * p.Tint.B,
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	if r, b := 0.18*lightR*c.Red, 0.18*lightB*c.Blue; !near(r, 0.18) || !near(b, 0.18) {
		t.Errorf("the grey card is %v 0.18 %v, want it neutral", r, b)
	}
}

func TestErrors(t *testing.T) {
	grey := Measurement{R: 0.4, G: 0.4, B: 0.4}
	with := func(change func(p *profile.Profile)) profile.Profile {
		p := good
		change(&p)
		return p
	}
	nan := math.NaN()
	for _, tt := range []struct {
		name   string
		p      profile.Profile
		m      Measurement
		adjust float64
		want   string
	}{
		{"clipped pixels", good, Measurement{R: 0.4, G: 0.4, B: 0.4, Clipped: 1}, 0, ErrClipped.Error()},
		{"red clipped", good, Measurement{R: 1, G: 0.4, B: 0.4}, 0, ErrClipped.Error()},
		{"green clipped", good, Measurement{R: 0.4, G: 1.2, B: 0.4}, 0, ErrClipped.Error()},
		{"blue clipped", good, Measurement{R: 0.4, G: 0.4, B: 1}, 0, ErrClipped.Error()},
		{"clipped and dark", good, Measurement{R: 1, G: 0.4}, 0, ErrClipped.Error()},
		{"no red", good, Measurement{G: 0.4, B: 0.4}, 0, ErrTooDark.Error()},
		{"no green", good, Measurement{R: 0.4, B: 0.4}, 0, ErrTooDark.Error()},
		{"no blue", good, Measurement{R: 0.4, G: 0.4}, 0, ErrTooDark.Error()},
		{"negative red", good, Measurement{R: -0.01, G: 0.4, B: 0.4}, 0, ErrTooDark.Error()},
		{"lens cap", good, Measurement{R: 0.0005, G: 0.0005, B: 0.0005}, 0, ErrTooDark.Error()},
		{"NaN red", good, Measurement{R: nan, G: 0.4, B: 0.4}, 0, "out of range"},
		{"NaN green", good, Measurement{R: 0.4, G: nan, B: 0.4}, 0, "out of range"},
		{"NaN blue", good, Measurement{R: 0.4, G: 0.4, B: nan}, 0, "out of range"},
		{"no target", with(func(p *profile.Profile) { p.Target = 0 }), grey, 0, "no target"},
		{"no JPEG level", with(func(p *profile.Profile) { p.JPEGLevel = 0 }), grey, 0, "no target"},
		{"negative tint", with(func(p *profile.Profile) { p.Tint = profile.RB{R: -1, B: 1} }), grey, 0, "tint"},
		{"tiny target", with(func(p *profile.Profile) { p.Target = 1e-320 }), grey, 0, "out of range"},
		{"tiny JPEG level", with(func(p *profile.Profile) { p.JPEGLevel = math.SmallestNonzeroFloat64 }), grey, -3, "out of range"},
		{"huge tint", with(func(p *profile.Profile) { p.Tint = profile.RB{R: 1, B: 1e308} }), Measurement{R: 0.4, G: 0.4, B: 0.001}, 0, "out of range"},
		{"adjusted too far up", good, grey, 3.1, "adjustment"},
		{"adjusted too far down", good, grey, -3.1, "adjustment"},
		{"adjusted by NaN", good, grey, nan, "adjustment"},
	} {
		got, err := Correct(tt.p, tt.m, tt.adjust)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: got error %v, want %q", tt.name, err, tt.want)
		}
		if got != (Correction{}) {
			t.Errorf("%s: got %+v with the error", tt.name, got)
		}
	}
	// Callers look for these.
	if _, err := Correct(good, Measurement{R: 0.4, G: 0.4, B: 0.4, Clipped: 1}, 0); !errors.Is(err, ErrClipped) {
		t.Errorf("got %v, want ErrClipped", err)
	}
	if _, err := Correct(good, Measurement{G: 0.4, B: 0.4}, 0); !errors.Is(err, ErrTooDark) {
		t.Errorf("got %v, want ErrTooDark", err)
	}
}

// A brighter adjustment that clips the background takes the color saved with
// the profile, and the exposure is not known.
func TestClippedWithReference(t *testing.T) {
	saved := good
	saved.Reference = profile.RB{R: 0.5, B: 0.8}
	tinted := saved
	tinted.Tint = profile.RB{R: 0.98, B: 1.04}
	for _, tt := range []struct {
		name      string
		p         profile.Profile
		m         Measurement
		adjust    float64
		red, blue float64
	}{
		{"clipped pixels, a third brighter", saved, Measurement{R: 0.5, G: 0.9, B: 0.7, Clipped: 3}, 0.3333, 2, 1.25},
		{"green at 1, 3 stops brighter", saved, Measurement{R: 0.5, G: 1, B: 0.7}, 3, 2, 1.25},
		{"with a tint", tinted, Measurement{R: 1, G: 1, B: 1}, 1, 0.98 / 0.5, 1.04 / 0.8},
	} {
		got, err := Correct(tt.p, tt.m, tt.adjust)
		want := Correction{
			Red:           tt.red,
			Blue:          tt.blue,
			Gain:          2, // the JPEG level over the target
			FromReference: true,
		}
		if err != nil || !near(got.Red, want.Red) || !near(got.Blue, want.Blue) || got.Error != 0 || !near(got.Gain, want.Gain) || !got.FromReference {
			t.Errorf("%s: got %+v, %v, want %+v", tt.name, got, err, want)
		}
	}

	// Not clipped, the background is measured as without a saved color.
	got, err := Correct(saved, Measurement{R: 0.4, G: 0.8, B: 0.2}, 1)
	if want := (Correction{Red: 2, Blue: 4, Error: 0, Gain: 2}); err != nil || got != want {
		t.Errorf("not clipped: got %+v, %v, want %+v", got, err, want)
	}
}

func TestClippedWithoutReference(t *testing.T) {
	saved := good
	saved.Reference = profile.RB{R: 0.5, B: 0.8}
	clipped := Measurement{R: 1, G: 1, B: 1, Clipped: 10}
	for _, tt := range []struct {
		name   string
		p      profile.Profile
		adjust float64
		want   string
	}{
		{"brighter, no saved color", good, 1, "the sampling region is clipped, and the profile has no saved background color to use instead"},
		{"no adjustment", saved, 0, "the sampling region is clipped"},
		{"darker", saved, -1, "the sampling region is clipped"},
	} {
		got, err := Correct(tt.p, clipped, tt.adjust)
		if !errors.Is(err, ErrClipped) || err.Error() != tt.want || got != (Correction{}) {
			t.Errorf("%s: got %+v, %v, want ErrClipped and %q", tt.name, got, err, tt.want)
		}
	}

	tiny := saved
	tiny.Reference = profile.RB{R: 1e-320, B: 0.8}
	got, err := Correct(tiny, clipped, 1)
	if err == nil || err.Error() != "the correction is out of range" || got != (Correction{}) {
		t.Errorf("a tiny saved color: got %+v, %v, want out of range", got, err)
	}
}
