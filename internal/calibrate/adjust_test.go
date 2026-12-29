package calibrate

import (
	"errors"
	"math"
	"strings"
	"testing"

	"github.com/jlegate/coinbench/internal/camera"
)

// pageAdjustments are the values of the page's dropdown "Adjustment", as its
// HTML writes them.
var pageAdjustments = []float64{
	-3, -2.6667, -2.3333, -2, -1.6667, -1.3333, -1, -0.6667, -0.3333,
	0,
	0.3333, 0.6667, 1, 1.3333, 1.6667, 2, 2.3333, 2.6667, 3,
}

func TestCheckAdjust(t *testing.T) {
	for _, adjust := range []float64{-3, -0.3333, 0, 1, 3} {
		if err := CheckAdjust(adjust); err != nil {
			t.Errorf("%v: got %v, want nil", adjust, err)
		}
	}
	for _, adjust := range []float64{3.0001, -3.0001, math.NaN(), math.Inf(1), math.Inf(-1)} {
		if err := CheckAdjust(adjust); err == nil || err.Error() != "the adjustment must be from -3 to 3 stops" {
			t.Errorf("%v: got %v, want the range", adjust, err)
		}
	}
}

// Each of the page's adjustments moves each of the T3i's shutters that many
// thirds, whatever the rounding of their names.
func TestAdjustedShutterEveryShutter(t *testing.T) {
	_, choices, err := camera.NewFake().Setting(camera.Shutter)
	if err != nil {
		t.Fatal(err)
	}
	if len(choices) != 52 {
		t.Fatalf("the fake camera has %d shutters, want the T3i's 52", len(choices))
	}
	for i, base := range choices {
		for _, adjust := range pageAdjustments {
			// Brighter is slower, which is earlier in the list.
			j := i - int(math.Round(adjust*3))
			got, err := AdjustedShutter(base, choices, adjust)
			if j < 0 || j >= len(choices) {
				if !errors.Is(err, camera.ErrNotOffered) || got != "" {
					t.Errorf("%s and %v: got %q, %v, want camera.ErrNotOffered", base, adjust, got, err)
				}
				continue
			}
			if err != nil || got != choices[j] {
				t.Errorf("%s and %v: got %q, %v, want %s", base, adjust, got, err, choices[j])
			}
		}
	}
}

func TestAdjustedShutter(t *testing.T) {
	halves := strings.Fields("1 0.7 0.5 0.3 1/4 1/6 1/8 1/10 1/15 1/20 1/30")
	for _, tt := range []struct {
		name    string
		base    string
		choices []string
		adjust  float64
		want    string
	}{
		{"half stops, a third brighter", "1/8", halves, 0.3333, "1/6"},
		{"half stops, two thirds brighter", "1/8", halves, 0.6667, "1/6"},
		{"half stops, a stop brighter", "1/8", halves, 1, "1/4"},
		{"half stops, a stop darker", "1/8", halves, -1, "1/15"},
		{"a profile's shutter outside the list", "1/7", halves, 0, "1/8"},
		{"a profile's shutter outside the list, adjusted", "1/7", halves, -1, "1/15"},
		{"bulb is skipped", "1/60", []string{"bulb", "1/30", "1/60"}, 1, "1/30"},
		{"an adjustment of 0", "1/60", []string{"1/30", "1/60", "1/125"}, 0, "1/60"},
		// The rounded names: within 1/6 stop of an end is that end.
		{"just past the fastest", "1/3200", []string{"1/2500", "1/3200", "1/4000"}, -0.3333, "1/4000"},
		{"just past the slowest", "25", []string{"30", "25", "20"}, 0.3333, "30"},
	} {
		got, err := AdjustedShutter(tt.base, tt.choices, tt.adjust)
		if err != nil || got != tt.want {
			t.Errorf("%s: got %q, %v, want %s", tt.name, got, err, tt.want)
		}
	}
}

func TestAdjustedShutterPastAnEnd(t *testing.T) {
	thirds := strings.Fields("1/1000 1/1250 1/1600 1/2000 1/2500 1/3200 1/4000")
	for _, tt := range []struct {
		base   string
		adjust float64
		want   string
	}{
		{"1/4000", -0.3333, "the camera does not offer that value: the adjustment from 1/4000 needs a shutter faster than its fastest, 1/4000"},
		{"1/1000", 0.3333, "the camera does not offer that value: the adjustment from 1/1000 needs a shutter slower than its slowest, 1/1000"},
		{"1/1250", 3, "the camera does not offer that value: the adjustment from 1/1250 needs a shutter slower than its slowest, 1/1000"},
		// Slower than half a step past the end.
		{"1/4000", -0.17, "faster than its fastest, 1/4000"},
		{"1/1000", 0.17, "slower than its slowest, 1/1000"},
	} {
		got, err := AdjustedShutter(tt.base, thirds, tt.adjust)
		if !errors.Is(err, camera.ErrNotOffered) || !strings.Contains(err.Error(), tt.want) || got != "" {
			t.Errorf("%s and %v: got %q, %v, want camera.ErrNotOffered and %q", tt.base, tt.adjust, got, err, tt.want)
		}
	}
	// Half a step and less past an end is that end.
	for _, tt := range []struct {
		base   string
		adjust float64
		want   string
	}{
		{"1/4000", -0.16, "1/4000"},
		{"1/1000", 0.16, "1/1000"},
	} {
		got, err := AdjustedShutter(tt.base, thirds, tt.adjust)
		if err != nil || got != tt.want {
			t.Errorf("%s and %v: got %q, %v, want %s", tt.base, tt.adjust, got, err, tt.want)
		}
	}
}

// Errors that are not about the camera's list.
func TestAdjustedShutterErrors(t *testing.T) {
	thirds := strings.Fields("1/30 1/40 1/50 1/60")
	nan := math.NaN()
	for _, tt := range []struct {
		name    string
		base    string
		choices []string
		adjust  float64
		want    string
	}{
		{"no profile shutter", "", thirds, 1, `the profile's shutter: shutter "" is not a time`},
		{"a profile on bulb", "bulb", thirds, 1, `the profile's shutter: shutter "bulb" is not a time`},
		{"a profile's shutter that isn't one", "abc", thirds, -1, `the profile's shutter: shutter "abc" is not a time`},
		{"no choices", "1/60", nil, 1, "the camera offers no shutter that reads as a time"},
		{"only choices that don't read", "1/60", []string{"bulb", "x"}, 1, "the camera offers no shutter that reads as a time"},
		{"too far up", "1/60", thirds, 3.01, "the adjustment must be from -3 to 3 stops"},
		{"too far down", "1/60", thirds, -3.01, "the adjustment must be from -3 to 3 stops"},
		{"NaN", "1/60", thirds, nan, "the adjustment must be from -3 to 3 stops"},
		{"infinity", "1/60", thirds, math.Inf(1), "the adjustment must be from -3 to 3 stops"},
		{"minus infinity", "1/60", thirds, math.Inf(-1), "the adjustment must be from -3 to 3 stops"},
	} {
		got, err := AdjustedShutter(tt.base, tt.choices, tt.adjust)
		if err == nil || err.Error() != tt.want || got != "" {
			t.Errorf("%s: got %q, %v, want %q", tt.name, got, err, tt.want)
		}
		// So a caller tells them from a shutter past an end.
		if errors.Is(err, camera.ErrNotOffered) {
			t.Errorf("%s: got camera.ErrNotOffered", tt.name)
		}
	}
}
