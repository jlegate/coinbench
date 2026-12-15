package camera

import (
	"bytes"
	"errors"
	"fmt"
	"image/jpeg"
	"math"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jlegate/coinbench/internal/raw"
)

func readFrame(t *testing.T, f *Fake) []byte {
	t.Helper()
	frame, err := f.LiveViewFrame()
	if err != nil {
		t.Fatalf("LiveViewFrame: %v", err)
	}
	return frame
}

func TestFakeFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewFake()
		start := time.Now()
		first := readFrame(t, f)
		if took := time.Since(start); took != 40*time.Millisecond {
			t.Errorf("the first frame took %v, want 40ms", took)
		}
		want := bytes.Clone(first)
		// The caller owns the frame, so changing it must not change later ones.
		clear(first)

		seen := map[string]bool{}
		var last []byte
		for i := range fakeFrameCount {
			frame := readFrame(t, f)
			img, err := jpeg.Decode(bytes.NewReader(frame))
			if err != nil {
				t.Fatalf("frame %d: %v", i+2, err)
			}
			if size := img.Bounds().Size(); size.X != 1056 || size.Y != 704 {
				t.Errorf("frame %d is %v, want 1056x704", i+2, size)
			}
			if seen[string(frame)] {
				t.Errorf("frame %d came up before", i+2)
			}
			seen[string(frame)] = true
			last = frame
		}
		if !bytes.Equal(last, want) {
			t.Error("the first frame was different the second time around")
		}
	})
}

// wantErrors checks every call that can fail.
func wantErrors(t *testing.T, f *Fake, want error) {
	t.Helper()
	if _, err := f.Model(); !errors.Is(err, want) {
		t.Errorf("Model: got %v, want %v", err, want)
	}
	if _, err := f.LiveViewFrame(); !errors.Is(err, want) {
		t.Errorf("LiveViewFrame: got %v, want %v", err, want)
	}
	if err := f.StopLiveView(); !errors.Is(err, want) {
		t.Errorf("StopLiveView: got %v, want %v", err, want)
	}
	if _, _, err := f.Setting(ISO); !errors.Is(err, want) {
		t.Errorf("Setting: got %v, want %v", err, want)
	}
	if err := f.SetSetting(ISO, "100"); !errors.Is(err, want) {
		t.Errorf("SetSetting: got %v, want %v", err, want)
	}
	if err := f.SetMagnification(1, 0, 0); !errors.Is(err, want) {
		t.Errorf("SetMagnification: got %v, want %v", err, want)
	}
	photo, err := f.TakePhoto()
	if !errors.Is(err, want) {
		t.Errorf("TakePhoto: got %v, want %v", err, want)
	}
	if want != nil && (photo.Data != nil || photo.Ext != "") {
		t.Errorf("TakePhoto: got the photo %q and an error", photo.Ext)
	}
}

func TestFakeErrors(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewFake()
		wantErrors(t, f, nil)
		if model, _ := f.Model(); model != "Fake camera" {
			t.Errorf("Model: got %q", model)
		}

		boom := errors.New("boom")
		f.Fail(boom)
		wantErrors(t, f, boom)
		f.Fail(nil)
		wantErrors(t, f, nil)

		f.Fail(boom)
		f.Disconnect()
		wantErrors(t, f, ErrDisconnected)
		f.Fail(nil)
		wantErrors(t, f, ErrDisconnected)

		for range 2 {
			if err := f.Close(); err != nil {
				t.Errorf("Close: %v", err)
			}
			wantErrors(t, f, ErrClosed)
		}

		f = NewFake()
		if err := f.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		wantErrors(t, f, ErrClosed)
	})
}

func TestFakeLiveView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		wantLiveView := func(f *Fake, want bool, when string) {
			t.Helper()
			if got := f.LiveView(); got != want {
				t.Errorf("live view %s: got %v, want %v", when, got, want)
			}
		}

		f := NewFake()
		wantLiveView(f, false, "at the start")

		f.Fail(errors.New("boom"))
		if _, err := f.LiveViewFrame(); err == nil {
			t.Error("LiveViewFrame: got no error")
		}
		wantLiveView(f, false, "after a failed frame")
		f.Fail(nil)

		readFrame(t, f)
		wantLiveView(f, true, "after a frame")

		f.Fail(errors.New("boom"))
		if err := f.StopLiveView(); err == nil {
			t.Error("StopLiveView: got no error")
		}
		wantLiveView(f, true, "after a failed stop")
		f.Fail(nil)

		if err := f.StopLiveView(); err != nil {
			t.Errorf("StopLiveView: %v", err)
		}
		wantLiveView(f, false, "after StopLiveView")

		readFrame(t, f)
		f.Disconnect()
		wantLiveView(f, false, "after Disconnect")

		f = NewFake()
		readFrame(t, f)
		if err := f.Close(); err != nil {
			t.Errorf("Close: %v", err)
		}
		wantLiveView(f, false, "after Close")
	})
}

func TestFakePhoto(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewFake()
		first, err := f.TakePhoto()
		if err != nil {
			t.Fatal(err)
		}
		if first.Ext != "dng" || first.AF {
			t.Errorf("got a %q with AF %v, want a dng without", first.Ext, first.AF)
		}
		img, err := raw.Decode(first.Data)
		if err != nil {
			t.Fatalf("the photo is not a RAW file: %v", err)
		}
		img.Close()
		if f.LiveView() {
			t.Error("the photo turned live view on")
		}

		// The caller owns the photo.
		want := bytes.Clone(first.Data)
		clear(first.Data)
		readFrame(t, f)
		if err := f.SetMagnification(5, 0.3, 0.6); err != nil {
			t.Fatal(err)
		}
		second, err := f.TakePhoto()
		if err != nil || !bytes.Equal(second.Data, want) || second.Ext != "dng" || second.AF {
			t.Errorf("during live view: got %d bytes of %q with AF %v, %v", len(second.Data), second.Ext, second.AF, err)
		}
		if !f.LiveView() {
			t.Error("the photo turned live view off")
		}
		if zoom, part := f.Magnification(); zoom != 5 || !near(part, Part{0.2, 0.5, 0.2, 0.2}) {
			t.Errorf("after the photo live view shows %v, %v, not what it showed before", zoom, part)
		}
	})
}

// Each goroutine calls a single method. One that called two could hide a
// missing lock in the first behind the lock in the second.
func TestFakeConcurrentUse(t *testing.T) {
	f := NewFake()
	done := make(chan struct{})
	var wg sync.WaitGroup
	loop := func(call func()) {
		wg.Go(func() {
			for {
				select {
				case <-done:
					return
				default:
					call()
				}
			}
		})
	}
	loop(func() { f.Fail(nil) })
	loop(func() { f.LiveView() })
	loop(func() { f.StopLiveView() })
	loop(func() { f.Model() })
	loop(func() { f.Setting(Shutter) })
	loop(func() { f.SetSetting(Shutter, "1/60") })
	loop(func() { f.SetMagnification(5, 0.5, 0.5) })
	loop(func() { f.Magnification() })
	loop(func() { f.TakePhoto() })
	for range 3 {
		readFrame(t, f)
	}

	// These two end everything else, so they come last.
	loop(f.Disconnect)
	loop(func() { f.Close() })
	f.LiveViewFrame() // gives them 40 ms
	close(done)
	wg.Wait()
}

func TestFakeSettings(t *testing.T) {
	f := NewFake()
	for _, tt := range []struct {
		setting Setting
		value   string
		other   string
	}{
		{ISO, "100", "400"},
		{Shutter, "1/13", "10.3"},
		{Aperture, "8", "5.6"},
	} {
		value, choices, err := f.Setting(tt.setting)
		if err != nil {
			t.Fatalf("%s: %v", tt.setting, err)
		}
		if value != tt.value || !slices.Contains(choices, value) {
			t.Errorf("%s: got %q and %q", tt.setting, value, choices)
		}
		// The caller owns the choices.
		clear(choices)

		for _, bad := range []string{"", "bulb", "Auto", "1/8000", "2.8", "150", " " + tt.other} {
			err := f.SetSetting(tt.setting, bad)
			if want := fmt.Sprintf("the camera does not offer that value: %s %q", tt.setting, bad); !errors.Is(err, ErrNotOffered) || err.Error() != want {
				t.Errorf("%s to %q: got %v, want ErrNotOffered and %q", tt.setting, bad, err, want)
			}
		}
		if value, _, _ := f.Setting(tt.setting); value != tt.value {
			t.Errorf("%s is %q after refused values, want %q", tt.setting, value, tt.value)
		}

		if err := f.SetSetting(tt.setting, tt.other); err != nil {
			t.Errorf("%s to %q: %v", tt.setting, tt.other, err)
		}
		value, choices, _ = f.Setting(tt.setting)
		if value != tt.other || !slices.Contains(choices, tt.value) {
			t.Errorf("%s after the change: got %q and %q", tt.setting, value, choices)
		}
	}
	// The other two kept their values.
	if value, _, _ := f.Setting(ISO); value != "400" {
		t.Errorf("ISO is %q in the end, want 400", value)
	}

	value, choices, err := f.Setting("zoom")
	if err == nil || errors.Is(err, ErrNotOffered) || value != "" || choices != nil {
		t.Errorf("unknown setting: got %q, %q, %v", value, choices, err)
	}
	err = f.SetSetting("zoom", "5")
	if err == nil || errors.Is(err, ErrNotOffered) {
		t.Errorf("unknown setting: got %v", err)
	}

	// A new fake starts over.
	if value, _, _ := NewFake().Setting(ISO); value != "100" {
		t.Errorf("a new fake has ISO %q", value)
	}
}

// near allows for rounding.
func near(a, b Part) bool {
	const most = 1e-9
	return math.Abs(a.X-b.X) < most && math.Abs(a.Y-b.Y) < most && math.Abs(a.W-b.W) < most && math.Abs(a.H-b.H) < most
}

func TestMagnifiedPart(t *testing.T) {
	canon, other := []float64{1, 5}, []float64{1, 4, 8, 5.9}
	for _, tt := range []struct {
		choices []float64
		zoom    float64
		x, y    float64
		want    Part
	}{
		{canon, 1, 0.3, 0.6, WholeFrame},
		{canon, 1, -1, math.NaN(), WholeFrame}, // the position is not used at 1x
		{canon, 5, 0.3, 0.6, Part{0.2, 0.5, 0.2, 0.2}},
		{canon, 5, 0, 0.5, Part{0, 0.4, 0.2, 0.2}},
		{canon, 5, 0.5, 0, Part{0.4, 0, 0.2, 0.2}},
		{canon, 5, 1, 0.95, Part{0.8, 0.8, 0.2, 0.2}},
		{other, 4, 0.5, 0.25, Part{0.375, 0.125, 0.25, 0.25}},
		{other, 8, 1, 1, Part{0.875, 0.875, 0.125, 0.125}},
		{other, 5.9, 0.5, 0.5, Part{0.5 - 0.5/5.9, 0.5 - 0.5/5.9, 1 / 5.9, 1 / 5.9}},
	} {
		got, err := MagnifiedPart(tt.choices, tt.zoom, tt.x, tt.y)
		if err != nil || !near(got, tt.want) {
			t.Errorf("%v at %v,%v: got %v, %v, want %v", tt.zoom, tt.x, tt.y, got, err, tt.want)
		}
	}

	for _, tt := range []struct {
		choices []float64
		zoom    float64
		x, y    float64
		want    string
	}{
		{canon, 10, 0.5, 0.5, "magnification 10"},
		{canon, 4, 0.5, 0.5, "magnification 4"},
		{canon, 0, 0.5, 0.5, "magnification 0"},
		{canon, -5, 0.5, 0.5, "magnification -5"},
		{canon, 5.1, 0.5, 0.5, "magnification 5.1"},
		{canon, math.NaN(), 0.5, 0.5, "magnification NaN"},
		{other, 5, 0.5, 0.5, "magnification 5"},
		{canon, 5, -0.1, 0.5, "position -0.1,0.5"},
		{canon, 5, 1.1, 0.5, "position 1.1,0.5"},
		{canon, 5, 0.5, -0.1, "position 0.5,-0.1"},
		{canon, 5, 0.5, 1.1, "position 0.5,1.1"},
		{canon, 5, math.NaN(), 0.5, "position NaN,0.5"},
		{canon, 5, 0.5, math.NaN(), "position 0.5,NaN"},
	} {
		part, err := MagnifiedPart(tt.choices, tt.zoom, tt.x, tt.y)
		want := "the camera does not offer that value: " + tt.want
		if !errors.Is(err, ErrNotOffered) || err.Error() != want || part != (Part{}) {
			t.Errorf("%v at %v,%v: got %v, %v, want %q", tt.zoom, tt.x, tt.y, part, err, want)
		}
	}
}

func TestFakeMagnification(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		spot := Part{0.2, 0.5, 0.2, 0.2} // around 0.3, 0.6
		wantShows := func(f *Fake, zoom float64, part Part, when string) {
			t.Helper()
			if gotZoom, got := f.Magnification(); gotZoom != zoom || !near(got, part) {
				t.Errorf("%s: live view shows %v, %v, want %v, %v", when, gotZoom, got, zoom, part)
			}
		}
		set := func(f *Fake, zoom, x, y float64) {
			t.Helper()
			if err := f.SetMagnification(zoom, x, y); err != nil {
				t.Fatalf("SetMagnification(%v, %v, %v): %v", zoom, x, y, err)
			}
		}

		f := NewFake()
		if got := f.MagnificationChoices(); !slices.Equal(got, []float64{1, 5}) {
			t.Errorf("MagnificationChoices: got %v", got)
		}
		wantShows(f, 1, WholeFrame, "at the start")

		if err := f.SetMagnification(5, 0.3, 0.6); !errors.Is(err, ErrLiveViewOff) {
			t.Errorf("5x with live view off: got %v, want ErrLiveViewOff", err)
		}
		if err := f.SetMagnification(10, 0.3, 0.6); !errors.Is(err, ErrNotOffered) {
			t.Errorf("10x with live view off: got %v, want ErrNotOffered", err)
		}
		wantShows(f, 1, WholeFrame, "after 5x with live view off")
		set(f, 1, 0, 0)
		if f.LiveView() {
			t.Error("SetMagnification turned live view on")
		}

		readFrame(t, f)
		set(f, 5, 0.3, 0.6)
		wantShows(f, 5, spot, "after 5x")
		boom := errors.New("boom")
		f.Fail(boom)
		for _, zoom := range []float64{1, 5} {
			if err := f.SetMagnification(zoom, 0, 0); !errors.Is(err, boom) {
				t.Errorf("%vx on a failing camera: got %v, want boom", zoom, err)
			}
		}
		f.Fail(nil)
		wantShows(f, 5, spot, "after a failed set")

		set(f, 1, 0.3, 0.6)
		wantShows(f, 1, WholeFrame, "after 1x")
		if !f.LiveView() {
			t.Error("1x turned live view off")
		}

		set(f, 5, 0.3, 0.6)
		if err := f.StopLiveView(); err != nil {
			t.Fatal(err)
		}
		wantShows(f, 1, WholeFrame, "after StopLiveView")

		readFrame(t, f)
		set(f, 5, 0.3, 0.6)
		f.Disconnect()
		wantShows(f, 1, WholeFrame, "after Disconnect")

		f = NewFake()
		readFrame(t, f)
		set(f, 5, 0.3, 0.6)
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		wantShows(f, 1, WholeFrame, "after Close")
	})
}
