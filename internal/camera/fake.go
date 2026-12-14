package camera

import (
	"bytes"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"sync"
	"time"
)

const (
	// The T3i's live view size and roughly its frame rate.
	fakeWidth     = 1056
	fakeHeight    = 704
	fakeFrameTime = 40 * time.Millisecond

	fakeFrameCount = 16
)

var _ Camera = (*Fake)(nil)

// Fake is a camera that serves generated frames and fails on demand.
// Unlike other cameras it is safe for concurrent use.
type Fake struct {
	mu           sync.Mutex
	err          error
	disconnected bool
	closed       bool
	liveView     bool
	frames       int
}

func NewFake() *Fake {
	return &Fake{}
}

// Fail makes every call but Close() return err, until Fail(nil).
func (f *Fake) Fail(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err = err
}

// Disconnect makes every call but Close() return ErrDisconnected, for good.
func (f *Fake) Disconnect() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.disconnected = true
	f.liveView = false
}

// LiveView reports whether live view is on.
func (f *Fake) LiveView() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.liveView
}

func (f *Fake) Model() (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return "", err
	}
	return "Fake camera", nil
}

func (f *Fake) LiveViewFrame() ([]byte, error) {
	time.Sleep(fakeFrameTime)

	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return nil, err
	}
	f.liveView = true
	frame := fakeFrame(f.frames % fakeFrameCount)
	f.frames++
	return bytes.Clone(frame), nil
}

func (f *Fake) StopLiveView() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return err
	}
	f.liveView = false
	return nil
}

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	f.liveView = false
	return nil
}

// check needs f.mu held.
func (f *Fake) check() error {
	switch {
	case f.closed:
		return ErrClosed
	case f.disconnected:
		return ErrDisconnected
	default:
		return f.err
	}
}

// Encoding is slow under the race detector, so each frame is encoded once.
var fakeFrames [fakeFrameCount]struct {
	once sync.Once
	data []byte
}

func fakeFrame(i int) []byte {
	slot := &fakeFrames[i]
	slot.once.Do(func() {
		slot.data = encodeFakeFrame(i)
	})
	return slot.data
}

// encodeFakeFrame draws a white bar on grey, one step further for each i.
func encodeFakeFrame(i int) []byte {
	const barWidth = fakeWidth / fakeFrameCount
	img := image.NewGray(image.Rect(0, 0, fakeWidth, fakeHeight))
	draw.Draw(img, img.Bounds(), image.NewUniform(color.Gray{Y: 128}), image.Point{}, draw.Src)
	bar := image.Rect(i*barWidth, 0, (i+1)*barWidth, fakeHeight)
	draw.Draw(img, bar, image.White, image.Point{}, draw.Src)

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
