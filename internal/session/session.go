// Package session owns the camera. It runs commands one at a time and gets
// live view frames in between, while somebody is watching.
package session

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
)

var (
	ErrClosed       = errors.New("session is closed")
	ErrNotConnected = errors.New("camera is not connected")
)

const (
	// A driver that fails at once would keep the loop spinning without this.
	frameRetryDelay = 500 * time.Millisecond

	// The wait after a failed try to connect. It doubles up to the longest.
	firstConnectDelay   = time.Second
	longestConnectDelay = 5 * time.Second

	// How often to check that the camera is still there while nobody watches.
	idleCheckInterval = 5 * time.Second
)

type Status struct {
	Connected bool   `json:"connected"`
	Model     string `json:"model,omitempty"`
	// Error is why there is no camera, or why the last live view call failed.
	Error string `json:"error,omitempty"`
}

type Session struct {
	open      func() (camera.Camera, error)
	commands  chan command
	wake      chan struct{}
	quit      chan struct{}
	closeOnce sync.Once
	done      chan struct{}
	closeErr  error // of the camera, once done is closed

	// Only run() and what it calls use these two.
	cam  camera.Camera
	live bool

	// mu is never held during a camera call.
	mu      sync.Mutex
	status  Status
	viewers map[*Viewer]struct{}
}

type command struct {
	ctx    context.Context
	fn     func(camera.Camera) error
	result chan error
}

// New starts a session that opens the camera itself, and again whenever it has
// none. Close() waits for open(), however long that takes.
func New(open func() (camera.Camera, error)) *Session {
	s := &Session{
		open:     open,
		commands: make(chan command),
		wake:     make(chan struct{}, 1), // holds a viewer who arrives just before the loop waits
		quit:     make(chan struct{}),
		done:     make(chan struct{}),
		viewers:  make(map[*Viewer]struct{}),
	}
	go s.run()
	return s
}

// Close waits for the running command, then closes the camera and returns the
// camera's error.
func (s *Session) Close() error {
	s.closeOnce.Do(func() {
		close(s.quit)
	})
	<-s.done
	return s.closeErr
}

// Status never waits for the camera.
func (s *Session) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status
}

// Do runs fn() with the camera, between live view frames, and returns its error.
// If ctx ends before fn() starts, fn() never runs. Once it has started, Do()
// waits for it. fn() must not call Do() or Close(), or turn live view on.
func (s *Session) Do(ctx context.Context, fn func(camera.Camera) error) error {
	cmd := command{
		ctx:    ctx,
		fn:     fn,
		result: make(chan error, 1),
	}
	select {
	case s.commands <- cmd:
		return <-cmd.result
	case <-ctx.Done():
		return ctx.Err()
	case <-s.quit:
		return ErrClosed
	}
}

// Viewer receives live view. Live view is on while there is at least one.
type Viewer struct {
	session *Session
	frames  chan []byte
}

// Watch adds a viewer. It never waits for the camera.
func (s *Session) Watch() (*Viewer, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.status.Connected {
		return nil, ErrNotConnected
	}
	v := &Viewer{
		session: s,
		frames:  make(chan []byte, 1),
	}
	s.viewers[v] = struct{}{}
	select {
	case s.wake <- struct{}{}:
	default:
	}
	return v, nil
}

// Frames holds the newest frame only. Viewers share frames, so don't change
// them. The channel is closed when the viewer, the session or the camera is.
func (v *Viewer) Frames() <-chan []byte {
	return v.frames
}

func (v *Viewer) Close() {
	v.session.mu.Lock()
	defer v.session.mu.Unlock()
	v.session.remove(v)
}

func (s *Session) run() {
	defer close(s.done)
	defer func() { s.closeErr = s.drop("") }()

	delay := firstConnectDelay
	var retry <-chan time.Time
	var unconfirmed bool // what retry is for
	for {
		select {
		case <-s.quit:
			return
		case cmd := <-s.commands:
			s.exec(cmd)
			continue
		default:
		}

		if s.cam == nil && retry == nil {
			s.connect()
			if s.cam != nil {
				delay = firstConnectDelay
			} else {
				retry = time.After(delay)
				delay = min(2*delay, longestConnectDelay)
			}
		}
		if s.cam != nil && retry == nil {
			watched := s.watched()
			if watched || s.live {
				err := s.liveView(watched)
				unconfirmed = errors.Is(err, camera.ErrNotConfirmed)
				if err != nil {
					s.failed(err)
					retry = time.After(frameRetryDelay)
				}
				continue
			}
		}

		var idle <-chan time.Time
		if s.cam != nil {
			idle = time.After(idleCheckInterval)
		}
		select {
		case <-s.quit:
			return
		case cmd := <-s.commands:
			s.exec(cmd)
		case <-retry:
			retry = nil
		case <-idle:
			if _, err := s.cam.Model(); errors.Is(err, camera.ErrDisconnected) {
				s.drop(err.Error())
			}
		case <-s.wake:
			// A new viewer doesn't wait for the next try to stop live view.
			if unconfirmed && s.watched() {
				retry = nil
			}
		}
	}
}

func (s *Session) connect() {
	cam, err := s.open()
	if err != nil {
		s.setError(err.Error())
		return
	}
	s.cam = cam
	model, err := cam.Model()
	if err != nil {
		s.drop(err.Error())
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = Status{
		Connected: true,
		Model:     model,
	}
}

func (s *Session) exec(cmd command) {
	// Do() can send the command although ctx has ended.
	if err := cmd.ctx.Err(); err != nil {
		cmd.result <- err
		return
	}
	if s.cam == nil {
		cmd.result <- ErrNotConnected
		return
	}
	err := cmd.fn(s.cam)
	if errors.Is(err, camera.ErrDisconnected) {
		s.drop(err.Error())
	}
	cmd.result <- err
}

// liveView gets the next frame, or turns live view off if nobody is watching.
func (s *Session) liveView(watched bool) error {
	if !watched {
		err := s.cam.StopLiveView()
		if errors.Is(err, camera.ErrMaybeOn) {
			s.live = false // not again, the rest is left to Close()
		}
		if err != nil {
			return err
		}
		s.live = false
		s.setError("")
		return nil
	}
	// Even a failed call can leave live view on.
	s.live = true
	frame, err := s.cam.LiveViewFrame()
	if err != nil {
		return err
	}
	s.publish(frame)
	return nil
}

func (s *Session) failed(err error) {
	if errors.Is(err, camera.ErrDisconnected) {
		s.drop(err.Error())
		return
	}
	if errors.Is(err, camera.ErrNotConfirmed) {
		s.setError("") // nothing that the user could do about it
		return
	}
	s.setError(err.Error())
}

// drop closes the camera and ends every viewer. reason goes into the status.
// The error is the camera's. A camera that is gone has one too, so only
// Close() passes it on.
func (s *Session) drop(reason string) error {
	var err error
	if s.cam != nil {
		err = s.cam.Close()
		s.cam = nil
		s.live = false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status = Status{Error: reason}
	for v := range s.viewers {
		s.remove(v)
	}
	return err
}

func (s *Session) watched() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.viewers) > 0
}

func (s *Session) setError(message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.Error = message
}

func (s *Session) publish(frame []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.status.Error = ""
	for v := range s.viewers {
		// Take out a frame that wasn't read. Nobody else sends, so there is
		// always room after that.
		select {
		case <-v.frames:
		default:
		}
		v.frames <- frame
	}
}

// remove needs s.mu held.
func (s *Session) remove(v *Viewer) {
	if _, ok := s.viewers[v]; ok {
		delete(s.viewers, v)
		close(v.frames)
	}
}
