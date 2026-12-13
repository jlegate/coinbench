package camera

import (
	"bytes"
	"errors"
	"image/jpeg"
	"sync"
	"testing"
	"testing/synctest"
	"time"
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
