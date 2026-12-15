package calibrate_test

import (
	"context"
	"testing"

	"github.com/jlegate/coinbench/internal/calibrate"
	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/raw"
)

// fakeShooter measures the fake camera's photos with LibRaw.
type fakeShooter struct {
	cam *camera.Fake
}

func (f fakeShooter) Shutter(context.Context) (string, []string, error) {
	return f.cam.Setting(camera.Shutter)
}

func (f fakeShooter) SetShutter(_ context.Context, value string) error {
	return f.cam.SetSetting(camera.Shutter, value)
}

func (f fakeShooter) Measure(_ context.Context, r profile.Region) (calibrate.Measurement, error) {
	photo, err := f.cam.TakePhoto()
	if err != nil {
		return calibrate.Measurement{}, err
	}
	img, err := raw.Decode(photo.Data)
	if err != nil {
		return calibrate.Measurement{}, err
	}
	defer img.Close()
	m, err := img.Measure(raw.Region(r))
	return calibrate.Measurement(m), err
}

func TestRunOnTheFake(t *testing.T) {
	p := profile.Profile{
		Name:           "test",
		SamplingRegion: profile.Region{X: 0, Y: 0, W: 0.2, H: 0.2},
		Target:         0.4,
		JPEGLevel:      0.8,
		Tolerance:      0.2,
	}
	for _, start := range []string{"1/4", "1/100"} {
		cam := camera.NewFake()
		if err := cam.SetSetting(camera.Shutter, start); err != nil {
			t.Fatal(err)
		}
		var steps []calibrate.Step
		got, err := calibrate.Run(context.Background(), p, fakeShooter{cam}, func(s calibrate.Step) {
			steps = append(steps, s)
		})
		if err != nil || got != "1/13" {
			t.Errorf("from %s: got %q, %v after %+v, want 1/13", start, got, err, steps)
		}
		if start == "1/4" && (len(steps) == 0 || !steps[0].Clipped) {
			t.Errorf("from 1/4: the steps are %+v, want the first clipped", steps)
		}
	}
}
