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

		// The background follows the shutter.
		for _, tt := range []struct {
			shutter string
			green   float64
			clipped bool
		}{
			{"1/13", 0.4, false},
			{"1/25", 0.2, false},
			{"1/6", 0.8, false},
			{"1/4", 1, true},
		} {
			if err := f.SetSetting(Shutter, tt.shutter); err != nil {
				t.Fatal(err)
			}
			photo, err := f.TakePhoto()
			if err != nil {
				t.Fatal(err)
			}
			img, err := raw.Decode(photo.Data)
			if err != nil {
				t.Fatal(err)
			}
			m, err := img.Measure(raw.Region{X: 0, Y: 0, W: 0.2, H: 0.2})
			img.Close()
			if err != nil || math.Abs(m.G-tt.green) > 1e-3 || (m.Clipped > 0) != tt.clipped {
				t.Errorf("at %s the background is %+v, %v, want green %v, clipped %v", tt.shutter, m, err, tt.green, tt.clipped)
			}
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
	loop(func() { f.Defocus(2) })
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

// shades reads two frames and returns how bright each place in the picture
// is, in fractions of the picture. The bar is over a place in one of two
// frames at most, so the darker one counts.
func shades(t *testing.T, f *Fake, width, height int, places ...[2]float64) []int {
	t.Helper()
	got := make([]int, len(places))
	for round := range 2 {
		img, err := jpeg.Decode(bytes.NewReader(readFrame(t, f)))
		if err != nil {
			t.Fatal(err)
		}
		if size := img.Bounds().Size(); size.X != width || size.Y != height {
			t.Fatalf("the frame is %v, want %dx%d", size, width, height)
		}
		for i, place := range places {
			r, _, _, _ := img.At(int(place[0]*float64(width)), int(place[1]*float64(height))).RGBA()
			if shade := int(r >> 8); round == 0 || shade < got[i] {
				got[i] = shade
			}
		}
	}
	return got
}

// The scene's shades. JPEG moves them a little.
const (
	border     = 0
	line       = 64
	background = 128
	coin       = 208
)

func wantShades(t *testing.T, when string, got []int, want ...int) {
	t.Helper()
	for i := range want {
		if d := got[i] - want[i]; d < -8 || d > 8 {
			t.Errorf("%s the shades are %v, want %v", when, got, want)
			return
		}
	}
}

func TestFakeShowsThePart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewFake()
		// The frame's corner, bare background, the line at 0.3 across and at
		// 0.3 down, the coin's middle, and the coin's left and upper ends.
		got := shades(t, f, 1056, 704,
			[2]float64{0.002, 0.002},
			[2]float64{0.05, 0.15},
			[2]float64{0.302, 0.15},
			[2]float64{0.05, 0.302},
			[2]float64{0.55, 0.55},
			[2]float64{0.33, 0.55},
			[2]float64{0.55, 0.23},
		)
		wantShades(t, "at 1x", got, border, background, line, line, coin, coin, coin)

		// The same places of the frame, where they are in each part.
		for _, tt := range []struct {
			x, y   float64 // the middle that is asked for
			places [][2]float64
			want   []int
		}{
			{
				0, 0,
				[][2]float64{
					{0.01, 0.01},
					{0.25, 0.75},
					{0.51, 0.25},
					{0.25, 0.51},
					{0.75, 0.75},
				},
				[]int{border, background, line, line, background},
			},
			{0.55, 0.55, [][2]float64{{0.5, 0.5}, {0.26, 0.4}, {0.4, 0.26}, {0.9, 0.9}}, []int{coin, line, line, coin}},
			{0.5, 0.2, [][2]float64{{0.55, 0.25}, {0.55, 0.75}}, []int{background, coin}},
			{
				1, 1,
				[][2]float64{
					{0.99, 0.99},
					{0.99, 0.5},
					{0.5, 0.99},
					{0.75, 0.75},
				},
				[]int{border, border, border, background},
			},
		} {
			if err := f.SetMagnification(5, tt.x, tt.y); err != nil {
				t.Fatal(err)
			}
			wantShades(t, fmt.Sprintf("at 5x around %v,%v", tt.x, tt.y), shades(t, f, 1024, 680, tt.places...), tt.want...)
		}

		// Each part has its own 16 frames.
		seen := map[string]bool{}
		for range 2 {
			for i := range fakeFrameCount {
				if frame := string(readFrame(t, f)); seen[frame] {
					t.Errorf("frame %d came up before", i)
				} else {
					seen[frame] = true
				}
			}
			if err := f.SetMagnification(5, 0.5, 0.5); err != nil {
				t.Fatal(err)
			}
		}
		// The caller owns a magnified frame too, and it comes again after 16.
		first := readFrame(t, f)
		want := bytes.Clone(first)
		clear(first)
		for range fakeFrameCount - 1 {
			readFrame(t, f)
		}
		if !bytes.Equal(readFrame(t, f), want) {
			t.Error("the first magnified frame was different the second time around")
		}

		if err := f.SetMagnification(1, 0, 0); err != nil {
			t.Fatal(err)
		}
		wantShades(t, "back at 1x", shades(t, f, 1056, 704, [2]float64{0.55, 0.55}, [2]float64{0.05, 0.15}), coin, background)
	})
}

func TestFakeAF(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewFake()
		for _, on := range []bool{true, false} {
			f.SetAF(on)
			photo, err := f.TakePhoto()
			if err != nil || photo.AF != on {
				t.Errorf("after SetAF(%v) the photo has AF %v, %v", on, photo.AF, err)
			}
		}
	})
}

func TestFakePhotoTakesAsLongAsTheShutter(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tt := range []struct {
			shutter string
			want    time.Duration
		}{
			{"2", 2 * time.Second},
			{"1/13", time.Second / 13},
			{"10.3", 10300 * time.Millisecond},
		} {
			f := NewFake()
			if err := f.SetSetting(Shutter, tt.shutter); err != nil {
				t.Fatal(err)
			}
			start := time.Now()
			if _, err := f.TakePhoto(); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(start); took != tt.want {
				t.Errorf("a photo at %s took %v, want %v", tt.shutter, took, tt.want)
			}

			boom := errors.New("boom")
			f.Fail(boom)
			start = time.Now()
			if _, err := f.TakePhoto(); err != boom || time.Since(start) != 0 {
				t.Errorf("a failing fake at %s returned %v after %v, want boom at once", tt.shutter, err, time.Since(start))
			}
			f.Close()
			start = time.Now()
			if _, err := f.TakePhoto(); err != ErrClosed || time.Since(start) != 0 {
				t.Errorf("a closed fake at %s returned %v after %v, want ErrClosed at once", tt.shutter, err, time.Since(start))
			}
		}
	})

	// Without synctest, which can't wait on a mutex.
	t.Run("the fake answers during a photo", func(t *testing.T) {
		f := NewFake()
		if err := f.SetSetting(Shutter, "1"); err != nil {
			t.Fatal(err)
		}
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.TakePhoto()
		}()
		time.Sleep(100 * time.Millisecond)
		start := time.Now()
		f.LiveView()
		if took := time.Since(start); took > 500*time.Millisecond {
			t.Errorf("LiveView() took %v during the photo", took)
		}
		<-done
	})
}

// shadeAt returns how bright frame is at x, y.
func shadeAt(t *testing.T, frame []byte, x, y int) int {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		t.Fatal(err)
	}
	r, _, _, _ := img.At(x, y).RGBA()
	return int(r >> 8)
}

// cycle reads 16 frames, which all differ.
func cycle(t *testing.T, f *Fake) [][]byte {
	t.Helper()
	var frames [][]byte
	seen := map[string]bool{}
	for i := range fakeFrameCount {
		frame := readFrame(t, f)
		if seen[string(frame)] {
			t.Errorf("frame %d came up before", i)
		}
		seen[string(frame)] = true
		frames = append(frames, frame)
	}
	return frames
}

func TestFakeDefocus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewFake()
		sharp := cycle(t, f)

		// Frame 0 has the bar from 0 to 66 across. The lines at 0.3 start at
		// 316 across and 211 down. Background is around them.
		const barEdge, across, down = 66, 316, 211
		f.Defocus(2)
		blurred := cycle(t, f)
		for i, frame := range blurred {
			if bytes.Equal(frame, sharp[i]) {
				t.Errorf("frame %d is not blurred", i)
			}
		}
		// Blurred, the pixel beside each edge gets some of the other side.
		for _, tt := range []struct {
			name      string
			x, y      int
			low, high int
		}{
			{"left of a line", across - 1, 150, line, background},
			{"above a line", 150, down - 1, line, background},
			{"beside the bar", barEdge, 150, background, 255},
		} {
			if got := shadeAt(t, sharp[0], tt.x, tt.y); got < background-8 || got > background+8 {
				t.Errorf("sharp, %s: the shade is %d, want %d", tt.name, got, background)
			}
			if got := shadeAt(t, blurred[0], tt.x, tt.y); got < tt.low+10 || got > tt.high-10 {
				t.Errorf("blurred, %s: the shade is %d, want well between %d and %d", tt.name, got, tt.low, tt.high)
			}
		}
		img, err := jpeg.Decode(bytes.NewReader(blurred[0]))
		if err != nil {
			t.Fatal(err)
		}
		if size := img.Bounds().Size(); size.X != 1056 || size.Y != 704 {
			t.Errorf("a blurred frame is %v, want 1056x704", size)
		}

		// The caller owns a blurred frame, and it comes again after 16.
		want := bytes.Clone(blurred[0])
		clear(blurred[0])
		if got := cycle(t, f); !bytes.Equal(got[0], want) {
			t.Error("the first blurred frame was different the second time around")
		}

		f.Defocus(0)
		for i, frame := range cycle(t, f) {
			if !bytes.Equal(frame, sharp[i]) {
				t.Errorf("frame %d is not sharp again", i)
			}
		}

		// A blurred frame is slow to make, so from here on the test reads few.
		f.Defocus(4)
		if frame := readFrame(t, f); bytes.Equal(frame, want) || bytes.Equal(frame, sharp[0]) {
			t.Error("frame 0 at 4 steps is the same as at 2 or 0")
		}

		// Magnified: the same part, blurred. Two new fakes read in step, so
		// their frames show the bar in the same place. The lines there are 20
		// pixels wide, so their middles keep their shade.
		magnify := func(steps int) *Fake {
			g := NewFake()
			readFrame(t, g)
			if err := g.SetMagnification(5, 0.55, 0.55); err != nil {
				t.Fatal(err)
			}
			g.Defocus(steps)
			return g
		}
		still, blurry := magnify(0), magnify(2)
		if bytes.Equal(readFrame(t, still), readFrame(t, blurry)) {
			t.Error("a magnified frame is not blurred")
		}
		places := [][2]float64{{0.5, 0.5}, {0.26, 0.4}, {0.4, 0.26}, {0.9, 0.9}}
		wantShades(t, "blurred at 5x", shades(t, blurry, 1024, 680, places...), coin, line, line, coin)
	})
}

func TestFakeDefocusNegative(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := NewFake()
		sharp := cycle(t, f)
		f.Defocus(-1)
		for i, frame := range cycle(t, f) {
			if !bytes.Equal(frame, sharp[i]) {
				t.Errorf("frame %d is not sharp after Defocus(-1)", i)
			}
		}

		// The sharp frames are shared, but the blur is not.
		f.Defocus(3)
		readFrame(t, f)
		other := NewFake()
		for i, frame := range cycle(t, other) {
			if !bytes.Equal(frame, sharp[i]) {
				t.Errorf("frame %d of a second fake is blurred", i)
			}
		}

		f.Disconnect()
		f.Defocus(2)
		wantErrors(t, f, ErrDisconnected)
		if err := other.Close(); err != nil {
			t.Fatal(err)
		}
		other.Defocus(2)
		wantErrors(t, other, ErrClosed)
	})
}
