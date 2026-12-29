package calibrate

import (
	"cmp"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/jlegate/coinbench/internal/camera"
)

// endSlack is how far past an end of the camera's list a shutter for an
// adjustment can be, in stops. It is half of the page's step of 1/3 stop, as
// shutter names are rounded: 1/3200 and 1/3 stop darker is 1/4032.
const endSlack = 1.0 / 6

// CheckAdjust reports why adjust, in stops, is not an adjustment for a coin,
// or nil.
func CheckAdjust(adjust float64) error {
	if !(adjust >= -MaxAdjust && adjust <= MaxAdjust) { // also when NaN
		return fmt.Errorf("the adjustment must be from -%d to %d stops", MaxAdjust, MaxAdjust)
	}
	return nil
}

// AdjustedShutter returns the one of choices nearest to the shutter base moved
// by adjust stops, slower when adjust is over 0. A choice that doesn't read as
// a time is skipped. Only a shutter past an end of choices is
// camera.ErrNotOffered.
func AdjustedShutter(base string, choices []string, adjust float64) (string, error) {
	if err := CheckAdjust(adjust); err != nil {
		return "", err
	}
	seconds, err := camera.ShutterSeconds(base)
	if err != nil {
		return "", fmt.Errorf("the profile's shutter: %w", err)
	}
	want := seconds * math.Exp2(adjust)

	type choice struct {
		name  string
		stops float64 // from want, over 0 if slower
	}
	var times []choice
	for _, name := range choices {
		t, err := camera.ShutterSeconds(name)
		if err != nil {
			continue
		}
		times = append(times, choice{
			name:  name,
			stops: math.Log2(t / want),
		})
	}
	if len(times) == 0 {
		return "", errors.New("the camera offers no shutter that reads as a time")
	}
	byStops := func(a, b choice) int { return cmp.Compare(a.stops, b.stops) }
	if slowest := slices.MaxFunc(times, byStops); slowest.stops < -endSlack {
		return "", fmt.Errorf("%w: the adjustment from %s needs a shutter slower than its slowest, %s", camera.ErrNotOffered, base, slowest.name)
	}
	if fastest := slices.MinFunc(times, byStops); fastest.stops > endSlack {
		return "", fmt.Errorf("%w: the adjustment from %s needs a shutter faster than its fastest, %s", camera.ErrNotOffered, base, fastest.name)
	}
	nearest := slices.MinFunc(times, func(a, b choice) int {
		return cmp.Compare(math.Abs(a.stops), math.Abs(b.stops))
	})
	return nearest.name, nil
}
