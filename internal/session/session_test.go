package session

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
)

var errBoom = errors.New("boom")

// recorder is the fake camera with numbered frames. It notices calls that
// overlap.
type recorder struct {
	*camera.Fake
	busy     atomic.Bool
	overlaps atomic.Int32
	frames   atomic.Int32 // asked for, whether or not they failed
	failStop atomic.Bool  // fails the next StopLiveView()
}

func newRecorder() *recorder {
	return &recorder{Fake: camera.NewFake()}
}

// call marks the camera as busy until the function it returns is called.
func (r *recorder) call() func() {
	if !r.busy.CompareAndSwap(false, true) {
		r.overlaps.Add(1)
	}
	return func() {
		r.busy.Store(false)
	}
}

func (r *recorder) LiveViewFrame() ([]byte, error) {
	defer r.call()()
	n := r.frames.Add(1)
	if _, err := r.Fake.LiveViewFrame(); err != nil {
		return nil, fmt.Errorf("frame: %w", err)
	}
	return []byte(strconv.Itoa(int(n))), nil
}

func (r *recorder) StopLiveView() error {
	defer r.call()()
	if r.failStop.Swap(false) {
		return errBoom
	}
	return r.Fake.StopLiveView()
}

func (r *recorder) Close() error {
	defer r.call()()
	time.Sleep(10 * time.Millisecond) // shows who doesn't wait for it
	return r.Fake.Close()
}

func (r *recorder) closed() bool {
	_, err := r.Model()
	return errors.Is(err, camera.ErrClosed)
}

func start(t *testing.T, r *recorder) *Session {
	t.Helper()
	s := New(func() (camera.Camera, error) {
		return r, nil
	})
	t.Cleanup(s.Close)
	synctest.Wait()
	return s
}

func watch(t *testing.T, s *Session) *Viewer {
	t.Helper()
	v, err := s.Watch()
	if err != nil {
		t.Fatalf("Watch: %v", err)
	}
	return v
}

func nextFrame(t *testing.T, v *Viewer) string {
	t.Helper()
	select {
	case frame, ok := <-v.Frames():
		if !ok {
			t.Fatal("the viewer was closed")
		}
		return string(frame)
	case <-time.After(5 * time.Second):
		t.Fatal("no frame")
	}
	return ""
}

func wantEnded(t *testing.T, v *Viewer) {
	t.Helper()
	timeout := time.After(5 * time.Second)
	for {
		select {
		case _, ok := <-v.Frames():
			if !ok {
				return
			}
		case <-timeout:
			t.Fatal("the viewer wasn't closed")
		}
	}
}

func wantStatus(t *testing.T, s *Session, want Status) {
	t.Helper()
	if got := s.Status(); got != want {
		t.Errorf("status: got %+v, want %+v", got, want)
	}
}

func wantNotConnected(t *testing.T, s *Session) {
	t.Helper()
	if _, err := s.Watch(); !errors.Is(err, ErrNotConnected) {
		t.Errorf("Watch: got %v, want %v", err, ErrNotConnected)
	}
	if err := s.Do(t.Context(), nothing); !errors.Is(err, ErrNotConnected) {
		t.Errorf("Do: got %v, want %v", err, ErrNotConnected)
	}
}

func nothing(camera.Camera) error {
	return nil
}

var connected = Status{
	Connected: true,
	Model:     "Fake camera",
}

func TestStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		release := make(chan struct{})
		s := New(func() (camera.Camera, error) {
			<-release
			return newRecorder(), nil
		})
		defer s.Close()
		synctest.Wait()
		wantStatus(t, s, Status{})
		close(release)
		synctest.Wait()
		wantStatus(t, s, connected)
	})
}

func TestCommandsAndFramesNeverOverlap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		s := start(t, r)
		v := watch(t, s)
		nextFrame(t, v)

		var ran atomic.Int32
		var wg sync.WaitGroup
		for range 4 {
			wg.Go(func() {
				for range 5 {
					err := s.Do(t.Context(), func(camera.Camera) error {
						defer r.call()()
						time.Sleep(15 * time.Millisecond)
						ran.Add(1)
						return nil
					})
					if err != nil {
						t.Errorf("Do: %v", err)
					}
				}
			})
		}
		wg.Wait()
		nextFrame(t, v)
		nextFrame(t, v)
		if got := ran.Load(); got != 20 {
			t.Errorf("%d commands ran, want 20", got)
		}
		if got := r.overlaps.Load(); got != 0 {
			t.Errorf("%d camera calls overlapped", got)
		}
	})
}

func TestSlowViewer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := start(t, newRecorder())
		slow := watch(t, s)
		fast := watch(t, s)

		begin := time.Now()
		for i := range 10 {
			if got, want := nextFrame(t, fast), strconv.Itoa(i+1); got != want {
				t.Errorf("the fast viewer got frame %s, want %s", got, want)
			}
		}
		if took := time.Since(begin); took > 400*time.Millisecond {
			t.Errorf("10 frames took %v", took)
		}

		synctest.Wait()
		if got := nextFrame(t, slow); got != "10" {
			t.Errorf("the slow viewer got frame %s, want the newest, 10", got)
		}
		select {
		case frame := <-slow.Frames():
			t.Errorf("the slow viewer had frame %s waiting too", frame)
		default:
		}
	})
}

func TestFailedCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := start(t, newRecorder())
		v := watch(t, s)
		nextFrame(t, v)
		err := s.Do(t.Context(), func(camera.Camera) error {
			return errBoom
		})
		if !errors.Is(err, errBoom) {
			t.Errorf("Do: got %v, want %v", err, errBoom)
		}
		wantStatus(t, s, connected)
		nextFrame(t, v)
		nextFrame(t, v)
		wantStatus(t, s, connected)
	})
}

func TestLiveViewOnlyWhileWatched(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		s := start(t, r)
		if err := s.Do(t.Context(), nothing); err != nil {
			t.Errorf("Do: %v", err)
		}
		time.Sleep(time.Second)
		if got := r.frames.Load(); got != 0 {
			t.Errorf("%d frames with nobody watching", got)
		}

		first, second := watch(t, s), watch(t, s)
		nextFrame(t, first)
		nextFrame(t, second)
		watch(t, s).Close()
		first.Close()
		first.Close()
		wantEnded(t, first)
		nextFrame(t, second)
		nextFrame(t, second)

		second.Close()
		time.Sleep(time.Second)
		if r.LiveView() {
			t.Error("live view is on after the last viewer left")
		}
		before := r.frames.Load()
		time.Sleep(time.Second)
		if got := r.frames.Load(); got != before {
			t.Errorf("%d more frames after the last viewer left", got-before)
		}

		nextFrame(t, watch(t, s))
	})
}

func TestStopFailsOnce(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		s := start(t, r)
		v := watch(t, s)
		nextFrame(t, v)

		r.failStop.Store(true)
		v.Close()
		time.Sleep(100 * time.Millisecond)
		failed := connected
		failed.Error = errBoom.Error()
		wantStatus(t, s, failed)

		time.Sleep(time.Second)
		if r.LiveView() {
			t.Error("live view is still on")
		}
		wantStatus(t, s, connected)
	})
}

func TestClose(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		s := start(t, r)
		v := watch(t, s)

		var finished atomic.Bool
		go func() {
			err := s.Do(t.Context(), func(c camera.Camera) error {
				time.Sleep(time.Second)
				finished.Store(true)
				_, err := c.Model()
				return err
			})
			if err != nil {
				t.Errorf("running command: %v", err)
			}
		}()
		time.Sleep(100 * time.Millisecond)
		go func() {
			err := s.Do(t.Context(), func(camera.Camera) error {
				t.Error("the waiting command ran")
				return nil
			})
			if !errors.Is(err, ErrClosed) {
				t.Errorf("waiting command: got %v, want %v", err, ErrClosed)
			}
		}()
		synctest.Wait()

		s.Close()
		if !finished.Load() {
			t.Error("Close didn't wait for the running command")
		}
		if !r.closed() {
			t.Error("the camera is still open")
		}
		wantEnded(t, v)
		wantStatus(t, s, Status{})
		if err := s.Do(t.Context(), nothing); !errors.Is(err, ErrClosed) {
			t.Errorf("Do after Close: got %v, want %v", err, ErrClosed)
		}
		if _, err := s.Watch(); !errors.Is(err, ErrNotConnected) {
			t.Errorf("Watch after Close: got %v, want %v", err, ErrNotConnected)
		}
		s.Close()
	})
}

func TestDoCancelledWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := start(t, newRecorder())
		go s.Do(t.Context(), func(camera.Camera) error {
			time.Sleep(time.Second)
			return nil
		})
		synctest.Wait()

		ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
		defer cancel()
		begin := time.Now()
		err := s.Do(ctx, func(camera.Camera) error {
			t.Error("the cancelled command ran")
			return nil
		})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("Do: got %v, want %v", err, context.DeadlineExceeded)
		}
		if took := time.Since(begin); took != 100*time.Millisecond {
			t.Errorf("Do took %v, want 100ms", took)
		}
		time.Sleep(2 * time.Second)
	})
}

func TestDoWithEndedContext(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := start(t, newRecorder())
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		// Do() sends the command anyway about half the time.
		for range 100 {
			synctest.Wait()
			err := s.Do(ctx, func(camera.Camera) error {
				t.Error("the command ran")
				return nil
			})
			if !errors.Is(err, context.Canceled) {
				t.Errorf("Do: got %v, want %v", err, context.Canceled)
			}
		}
	})
}

func TestOpenFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := New(func() (camera.Camera, error) {
			return nil, errBoom
		})
		defer s.Close()
		synctest.Wait()
		wantStatus(t, s, Status{Error: "boom"})
		wantNotConnected(t, s)
	})
}

func TestModelFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		r.Fail(errBoom)
		s := start(t, r)
		time.Sleep(time.Second)
		wantStatus(t, s, Status{Error: "boom"})
		wantNotConnected(t, s)
		if !r.closed() {
			t.Error("the camera is still open")
		}
	})
}

func TestDisconnectDuringLiveView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		s := start(t, r)
		v := watch(t, s)
		nextFrame(t, v)
		r.Disconnect()
		wantEnded(t, v)
		wantStatus(t, s, Status{Error: "frame: camera disconnected"})
		wantNotConnected(t, s)
		if !r.closed() {
			t.Error("the camera is still open")
		}
	})
}

func TestDisconnectDuringCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		s := start(t, r)
		v := watch(t, s)
		gone := fmt.Errorf("set iso: %w", camera.ErrDisconnected)
		err := s.Do(t.Context(), func(camera.Camera) error {
			return gone
		})
		if !errors.Is(err, camera.ErrDisconnected) {
			t.Errorf("Do: got %v, want %v", err, gone)
		}
		wantStatus(t, s, Status{Error: gone.Error()})
		wantEnded(t, v)
		wantNotConnected(t, s)
		if !r.closed() {
			t.Error("the camera is still open")
		}
	})
}

func TestFrameError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		s := start(t, r)
		v := watch(t, s)
		nextFrame(t, v)

		r.Fail(errBoom)
		before := r.frames.Load()
		time.Sleep(5 * time.Second)
		if got := r.frames.Load() - before; got < 5 || got > 11 {
			t.Errorf("%d tries in 5 s, want 5 to 11", got)
		}
		failed := connected
		failed.Error = "frame: boom"
		wantStatus(t, s, failed)
		if err := s.Do(t.Context(), nothing); err != nil {
			t.Errorf("Do: %v", err)
		}

		r.Fail(nil)
		nextFrame(t, v)
		nextFrame(t, v)
		wantStatus(t, s, connected)
	})
}

func TestFirstFrameFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		s := start(t, r)
		r.Fail(errBoom)
		v := watch(t, s)
		time.Sleep(100 * time.Millisecond)
		r.Fail(nil)
		v.Close()
		time.Sleep(time.Second)
		wantStatus(t, s, connected)
	})
}
