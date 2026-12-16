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
	stops    atomic.Int32 // calls of StopLiveView()
	unsure   atomic.Int32 // how many of them get ErrNotConfirmed
	maybeOn  atomic.Bool  // the next one gets ErrMaybeOn
	closeErr error        // what Close() returns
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
	r.stops.Add(1)
	if err := r.Fake.StopLiveView(); err != nil {
		return err
	}
	if r.maybeOn.Swap(false) {
		return fmt.Errorf("%w: no answer", camera.ErrMaybeOn)
	}
	if r.unsure.Add(-1) >= 0 {
		return fmt.Errorf("%w: no report", camera.ErrNotConfirmed)
	}
	return nil
}

func (r *recorder) Close() error {
	defer r.call()()
	time.Sleep(closeTime) // shows who doesn't wait for it
	return errors.Join(r.closeErr, r.Fake.Close())
}

func (r *recorder) closed() bool {
	_, err := r.Model()
	return errors.Is(err, camera.ErrClosed)
}

// opens is what the session opens: each camera in turn, where nil is a try
// that finds none. After the last one there is no camera either.
type opens struct {
	mu      sync.Mutex
	cameras []camera.Camera
	began   time.Time
	tries   []time.Duration // when each try came
}

func (o *opens) open() (camera.Camera, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.tries = append(o.tries, time.Since(o.began))
	if len(o.cameras) == 0 {
		return nil, camera.ErrNoCamera
	}
	cam := o.cameras[0]
	o.cameras = o.cameras[1:]
	if cam == nil {
		return nil, camera.ErrNoCamera
	}
	return cam, nil
}

// wantTries checks when the tries came, written like "[0s 1s 3s]".
func (o *opens) wantTries(t *testing.T, want string) {
	t.Helper()
	o.mu.Lock()
	defer o.mu.Unlock()
	if got := fmt.Sprint(o.tries); got != want {
		t.Errorf("tries came at %s, want %s", got, want)
	}
}

// startWith starts a session that finds cameras in turn, nil for a try that
// finds none.
func startWith(t *testing.T, cameras ...camera.Camera) (*Session, *opens) {
	t.Helper()
	o := &opens{
		cameras: cameras,
		began:   time.Now(),
	}
	s := New(o.open)
	t.Cleanup(func() { s.Close() })
	synctest.Wait()
	return s, o
}

// start starts a session that finds r, once.
func start(t *testing.T, r *recorder) *Session {
	t.Helper()
	s, _ := startWith(t, r)
	return s
}

var noCamera = Status{Error: "no camera found"}

const closeTime = 10 * time.Millisecond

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

func TestStopNotConfirmed(t *testing.T) {
	for _, unsure := range []int32{0, 1, 4} {
		synctest.Test(t, func(t *testing.T) {
			r := newRecorder()
			s := start(t, r)
			v := watch(t, s)
			nextFrame(t, v)
			watch(t, s).Close() // one that has left is no reason to hurry

			r.unsure.Store(unsure)
			v.Close()
			for tries := range unsure + 1 {
				time.Sleep(100 * time.Millisecond)
				if got := r.stops.Load(); got != tries+1 {
					t.Errorf("not confirmed %d times: %d stops, want %d", unsure, got, tries+1)
				}
				// The user can do nothing about it, and commands don't wait.
				wantStatus(t, s, connected)
				asked := time.Now()
				if err := s.Do(t.Context(), nothing); err != nil || time.Since(asked) != 0 {
					t.Errorf("a command: %v after %v", err, time.Since(asked))
				}
				time.Sleep(400 * time.Millisecond)
			}
			time.Sleep(time.Minute)
			if got := r.stops.Load(); got != unsure+1 {
				t.Errorf("not confirmed %d times: %d stops in the end", unsure, got)
			}
		})
	}

	t.Run("no answer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRecorder()
			s := start(t, r)
			v := watch(t, s)
			nextFrame(t, v)
			r.maybeOn.Store(true)
			v.Close()
			time.Sleep(time.Minute)
			if got := r.stops.Load(); got != 1 {
				t.Errorf("%d stops, want 1", got)
			}
			// It stays until live view works again.
			silent := connected
			silent.Error = "live view may still be on: no answer"
			wantStatus(t, s, silent)
			nextFrame(t, watch(t, s))
			wantStatus(t, s, connected)
		})
	})
	t.Run("a new viewer", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRecorder()
			s := start(t, r)
			v := watch(t, s)
			nextFrame(t, v)
			r.unsure.Store(100)
			v.Close()
			time.Sleep(100 * time.Millisecond)

			came := time.Now()
			v = watch(t, s)
			nextFrame(t, v)
			if took := time.Since(came); took >= frameRetryDelay/2 {
				t.Errorf("the first frame came after %v", took)
			}
			wantStatus(t, s, connected)
			time.Sleep(2 * time.Second)
			if got := r.stops.Load(); got != 1 || !r.LiveView() {
				t.Errorf("%d stops, live view on %v with a viewer", got, r.LiveView())
			}
		})
	})
	// Another failure keeps its wait.
	t.Run("a new viewer after a stop that failed", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			r := newRecorder()
			s := start(t, r)
			v := watch(t, s)
			nextFrame(t, v)
			r.failStop.Store(true)
			v.Close()
			time.Sleep(100 * time.Millisecond)
			came := time.Now()
			nextFrame(t, watch(t, s))
			if took := time.Since(came); took < frameRetryDelay/2 {
				t.Errorf("the first frame came after %v", took)
			}
		})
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

func TestCloseReturnsTheCamerasError(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		r.closeErr = errBoom
		s := start(t, r)
		for i := range 2 {
			if err := s.Close(); !errors.Is(err, errBoom) {
				t.Errorf("Close %d: got %v, want %v", i+1, err, errBoom)
			}
		}
		if !r.closed() {
			t.Error("the camera is still open")
		}

		if err := start(t, newRecorder()).Close(); err != nil {
			t.Errorf("a camera that closes well: got %v", err)
		}

		// The page has shown that this one went away, so Close() has no camera.
		gone := newRecorder()
		gone.closeErr = errBoom
		s = start(t, gone)
		watch(t, s)
		gone.Disconnect()
		time.Sleep(time.Second)
		if err := s.Close(); err != nil {
			t.Errorf("a camera that went away before: got %v", err)
		}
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
		s, o := startWith(t, r)
		time.Sleep(time.Second)
		wantStatus(t, s, Status{Error: "boom"})
		wantNotConnected(t, s)
		if !r.closed() {
			t.Error("the camera is still open")
		}
		time.Sleep(time.Second)
		o.wantTries(t, "[0s 1.01s]")
		wantStatus(t, s, noCamera)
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
		wantEnded(t, v)
		// It has looked for the camera again by now.
		synctest.Wait()
		wantStatus(t, s, noCamera)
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

func TestWaitsLongerEachTime(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, o := startWith(t)
		wantStatus(t, s, noCamera)
		wantNotConnected(t, s)
		time.Sleep(30 * time.Second)
		synctest.Wait()
		o.wantTries(t, "[0s 1s 3s 7s 12s 17s 22s 27s]")
		wantStatus(t, s, noCamera)
	})
}

func TestCameraComesLater(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		s, o := startWith(t, nil, nil, nil, r)
		time.Sleep(6 * time.Second)
		synctest.Wait()
		wantStatus(t, s, noCamera)
		if _, err := s.Watch(); !errors.Is(err, ErrNotConnected) {
			t.Errorf("Watch: got %v, want %v", err, ErrNotConnected)
		}

		time.Sleep(time.Second)
		synctest.Wait()
		wantStatus(t, s, connected)
		nextFrame(t, watch(t, s))
		if err := s.Do(t.Context(), nothing); err != nil {
			t.Errorf("Do: %v", err)
		}
		time.Sleep(time.Minute)
		o.wantTries(t, "[0s 1s 3s 7s]")
	})
}

func TestReconnectDuringLiveView(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := newRecorder(), newRecorder()
		s, _ := startWith(t, first, nil, nil, second)
		v := watch(t, s)
		nextFrame(t, v)
		time.Sleep(time.Minute)

		first.Disconnect()
		wantEnded(t, v)
		wantStatus(t, s, Status{Error: "frame: camera disconnected"})
		wantNotConnected(t, s)
		if !first.closed() {
			t.Error("the first camera is still open")
		}
		time.Sleep(time.Second)
		wantStatus(t, s, noCamera)

		time.Sleep(3 * time.Second)
		synctest.Wait()
		wantStatus(t, s, connected)
		if second.LiveView() {
			t.Error("live view is on with nobody watching")
		}
		nextFrame(t, watch(t, s))
	})
}

func TestReconnectDuringCommand(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := newRecorder(), newRecorder()
		s, _ := startWith(t, first, second)
		v := watch(t, s)

		var wg sync.WaitGroup
		wg.Go(func() {
			err := s.Do(t.Context(), func(camera.Camera) error {
				time.Sleep(time.Second)
				return fmt.Errorf("set iso: %w", camera.ErrDisconnected)
			})
			if !errors.Is(err, camera.ErrDisconnected) {
				t.Errorf("running command: got %v, want %v", err, camera.ErrDisconnected)
			}
		})
		time.Sleep(100 * time.Millisecond)
		for range 3 {
			wg.Go(func() {
				err := s.Do(t.Context(), func(camera.Camera) error {
					t.Error("a waiting command ran")
					return nil
				})
				if !errors.Is(err, ErrNotConnected) {
					t.Errorf("waiting command: got %v, want %v", err, ErrNotConnected)
				}
			})
		}
		wg.Wait()
		wantEnded(t, v)
		if !first.closed() {
			t.Error("the first camera is still open")
		}

		synctest.Wait()
		wantStatus(t, s, connected)
		err := s.Do(t.Context(), func(c camera.Camera) error {
			if c != camera.Camera(second) {
				t.Error("the command got the first camera")
			}
			return nil
		})
		if err != nil {
			t.Errorf("Do after reconnecting: %v", err)
		}
	})
}

func TestWaitStartsOver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		s, o := startWith(t, nil, nil, nil, r)
		time.Sleep(10 * time.Second)
		err := s.Do(t.Context(), func(camera.Camera) error {
			return camera.ErrDisconnected
		})
		if !errors.Is(err, camera.ErrDisconnected) {
			t.Errorf("Do: got %v, want %v", err, camera.ErrDisconnected)
		}
		time.Sleep(5 * time.Second)
		synctest.Wait()
		o.wantTries(t, "[0s 1s 3s 7s 10.01s 11.01s 13.01s]")
	})
}

func TestDisconnectWhileIdle(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		first, second := newRecorder(), newRecorder()
		s, o := startWith(t, first, nil, second)
		time.Sleep(time.Hour + time.Second)
		wantStatus(t, s, connected)
		o.wantTries(t, "[0s]")

		first.Disconnect()
		time.Sleep(4*time.Second + closeTime)
		synctest.Wait()
		wantStatus(t, s, noCamera)
		if !first.closed() {
			t.Error("the first camera is still open")
		}
		time.Sleep(time.Second)
		synctest.Wait()
		wantStatus(t, s, connected)
		// The check, the close, and a second later.
		o.wantTries(t, "[0s 1h0m5.01s 1h0m6.01s]")
		if second.LiveView() {
			t.Error("live view is on with nobody watching")
		}
	})
}

// Only ErrDisconnected says that the camera is gone.
func TestIdleCheckFails(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		s, o := startWith(t, r)
		r.Fail(errBoom)
		time.Sleep(time.Minute)
		wantStatus(t, s, connected)
		o.wantTries(t, "[0s]")
	})
}

func TestCloseWhileWaiting(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s, o := startWith(t)
		time.Sleep(10 * time.Second)
		synctest.Wait()

		begin := time.Now()
		s.Close()
		if took := time.Since(begin); took != 0 {
			t.Errorf("Close took %v", took)
		}
		wantStatus(t, s, Status{})
		time.Sleep(time.Minute)
		o.wantTries(t, "[0s 1s 3s 7s]")
	})
}

func TestCloseDuringTry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRecorder()
		tries := 0
		s := New(func() (camera.Camera, error) {
			tries++
			if tries == 1 {
				return nil, camera.ErrNoCamera
			}
			// Like a camera that takes its time to answer.
			time.Sleep(time.Minute)
			return r, nil
		})
		time.Sleep(2 * time.Second)
		wantStatus(t, s, noCamera)

		begin := time.Now()
		s.Close()
		if took := time.Since(begin); took != 59*time.Second+closeTime {
			t.Errorf("Close took %v, want the 59 s that the try had left", took)
		}
		if !r.closed() {
			t.Error("the camera that the try found is still open")
		}
		wantStatus(t, s, Status{})
		time.Sleep(time.Minute)
		if tries != 2 {
			t.Errorf("%d tries, want 2", tries)
		}
	})
}
