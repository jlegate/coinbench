package calibrate

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
)

// MaxPhotos is the most photos one calibration takes.
const MaxPhotos = 10

// putBackTime limits the put back of the shutter after a failed run.
const putBackTime = 5 * time.Second

var (
	ErrGaveUp     = errors.New("gave up")
	ErrOutOfRange = errors.New("the sampling region is still too bright")
	ErrTooDim     = errors.New("the light is too dim")
)

// Shooter is what Run() needs from the camera. Each method has to return once
// its context has ended, or the put back's time limit doesn't hold.
type Shooter interface {
	// Shutter returns the shutter and its choices, slow to fast, as
	// camera.Camera's Setting() does.
	Shutter(ctx context.Context) (value string, choices []string, err error)
	// SetShutter sets one of the choices.
	SetShutter(ctx context.Context, value string) error
	// Measure takes a photo and measures r in it.
	Measure(ctx context.Context, r profile.Region) (Measurement, error)
}

// Step is one photo of a run. A clipped photo has no level and no error.
type Step struct {
	Shutter string
	Level   float64 // green
	Error   float64 // in stops, over 0 if it is too dark
	Clipped bool
}

// Ready reports why p can't be calibrated with, or nil. It needs no camera.
func Ready(p profile.Profile) error {
	if err := ready(p); err != nil {
		return err
	}
	if p.SamplingRegion == (profile.Region{}) {
		return errors.New("the profile has no sampling region yet")
	}
	return nil
}

// Run takes photos and moves the shutter until the sampling region is within
// the profile's tolerance of its target, and returns the shutter. It never
// uses a shutter slower than camera.SlowestShutter. report, which can't be
// nil, gets each photo's step. When ctx ends Run() returns its error, even
// after a photo that settled. On an error the shutter goes back to what it
// was, and the error says if that failed.
func Run(ctx context.Context, p profile.Profile, s Shooter, report func(Step)) (_ string, err error) {
	if err := Ready(p); err != nil {
		return "", err
	}
	start, choices, err := s.Shutter(ctx)
	if err != nil {
		return "", fmt.Errorf("reading the shutter: %w", err)
	}
	if len(choices) == 0 {
		return "", errors.New("the camera offers no shutter to choose from")
	}
	if !slices.Contains(choices, start) {
		return "", fmt.Errorf("the shutter is on %q, which is not one of the camera's choices", start)
	}
	names, times, err := usable(choices)
	if err != nil {
		return "", err
	}

	settled := false
	defer func() {
		if settled {
			return
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), putBackTime)
		defer cancel()
		if putErr := s.SetShutter(ctx, start); putErr != nil {
			err = fmt.Errorf("%w, and the shutter could not be put back to %s: %v", err, start, putErr)
		}
	}()
	cameraSlowest := len(names) == len(choices)

	i := slices.Index(names, start)
	if i < 0 {
		i = 0
		if err := s.SetShutter(ctx, names[i]); err != nil {
			return "", fmt.Errorf("setting the shutter to %s: %w", names[i], err)
		}
	}
	var closest *Step
	for n := 1; n <= MaxPhotos; n++ {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		m, err := s.Measure(ctx, p.SamplingRegion)
		// A cancel wins over whatever the photo gave.
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if err != nil {
			return "", fmt.Errorf("photo at %s: %w", names[i], err)
		}
		step := Step{Shutter: names[i]}
		c, err := Correct(p, m, 0)
		switch {
		case errors.Is(err, ErrClipped):
			step.Clipped = true
		case errors.Is(err, ErrTooDark):
			return "", tooDark(m, names[i], i == 0, cameraSlowest)
		case err != nil:
			return "", fmt.Errorf("photo at %s: %w", names[i], err)
		default:
			step.Level, step.Error = m.G, c.Error
		}
		report(step)
		// Also over a photo that settles.
		if err := ctx.Err(); err != nil {
			return "", err
		}

		if !step.Clipped && math.Abs(step.Error) <= p.Tolerance {
			settled = true
			return names[i], nil
		}
		want := times[i] / 2
		if !step.Clipped {
			want = times[i] * math.Exp2(step.Error)
			if closest == nil || math.Abs(step.Error) < math.Abs(closest.Error) {
				closest = &step
			}
		}
		if want > times[i] && i == 0 {
			end := fmt.Sprintf("calibration never uses a shutter slower than %v s", camera.SlowestShutter)
			if cameraSlowest {
				end = "that is the camera's slowest shutter"
			}
			return "", fmt.Errorf("%w: at %s the sampling region is still %s, and %s",
				ErrTooDim, names[i], off(step.Error), end)
		}
		if want < times[i] && i == len(names)-1 {
			return "", fmt.Errorf("%w at %s, the camera's fastest shutter", ErrOutOfRange, names[i])
		}
		if n == MaxPhotos {
			break
		}
		i = nearest(times, i, want)
		if err := s.SetShutter(ctx, names[i]); err != nil {
			return "", fmt.Errorf("setting the shutter to %s: %w", names[i], err)
		}
	}
	if closest == nil {
		return "", fmt.Errorf("%w after %d photos, every one was clipped", ErrGaveUp, MaxPhotos)
	}
	return "", fmt.Errorf("%w after %d photos, the closest was %s at %s",
		ErrGaveUp, MaxPhotos, closest.Shutter, off(closest.Error))
}

// usable returns the choices that calibration may use, with their times: from
// the first that reads as camera.SlowestShutter or faster to the end. Each of
// them has to read as faster than the one before. The slower choices are
// never used, so they are not checked.
func usable(choices []string) ([]string, []float64, error) {
	first := slices.IndexFunc(choices, func(name string) bool {
		seconds, err := camera.ShutterSeconds(name)
		return err == nil && seconds <= camera.SlowestShutter
	})
	if first < 0 {
		return nil, nil, fmt.Errorf("the camera offers no shutter of %v s or faster", camera.SlowestShutter)
	}
	names := choices[first:]
	times := make([]float64, len(names))
	for i, name := range names {
		seconds, err := camera.ShutterSeconds(name)
		if err != nil {
			return nil, nil, err
		}
		if i > 0 && seconds >= times[i-1] {
			return nil, nil, fmt.Errorf("the camera's shutter %s is not faster than %s before it", name, names[i-1])
		}
		times[i] = seconds
	}
	return names, times, nil
}

// nearest returns the place in times nearest to want, in stops, and at least
// one place from i towards it.
func nearest(times []float64, i int, want float64) int {
	others := times[i+1:] // faster
	first := i + 1
	if want > times[i] {
		others = times[:i]
		first = 0
	}
	best := -1
	for j, t := range others {
		if best < 0 || math.Abs(math.Log2(t/want)) < math.Abs(math.Log2(times[best]/want)) {
			best = first + j
		}
	}
	return best
}

// tooDark names the darkest color, and at the slowest shutter what to do.
func tooDark(m Measurement, shutter string, slowest, cameraSlowest bool) error {
	color, level := "red", m.R
	if m.G < level {
		color, level = "green", m.G
	}
	if m.B < level {
		color = "blue"
	}
	err := fmt.Errorf("%w at %s: %s is more than %v stops below clipping",
		ErrTooDark, shutter, color, -math.Log2(minLevel))
	if !slowest {
		return err
	}
	which := "calibration uses"
	if cameraSlowest {
		which = "of the camera"
	}
	return fmt.Errorf("%w, and %s is the slowest shutter %s, so it needs more light, a wider aperture or a higher ISO", err, shutter, which)
}

// off says how far a step is from the target.
func off(stops float64) string {
	unit := "stops"
	if math.Round(math.Abs(stops)*100) < 100 {
		unit = "stop"
	}
	if stops < 0 {
		return fmt.Sprintf("%.2f %s too bright", -stops, unit)
	}
	return fmt.Sprintf("%.2f %s too dark", stops, unit)
}
