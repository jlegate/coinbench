package camera

import (
	"bytes"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/jpeg"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jlegate/coinbench/internal/raw/rawtest"
)

const (
	// The T3i's live view size and roughly its frame rate.
	fakeWidth     = 1056
	fakeHeight    = 704
	fakeFrameTime = 40 * time.Millisecond

	fakeFrameCount = 16
)

var _ Camera = (*Fake)(nil)

// What the T3i offers with an f/4 lens.
var fakeChoices = map[Setting][]string{
	ISO: strings.Fields("100 200 400 800 1600 3200 6400 12800"),
	Shutter: strings.Fields("30 25 20 15 13 10.3 8 6.3 5 4 3.2 2.5 2 1.6 1.3 1 0.8 0.6 0.5 0.4 0.3 " +
		"1/4 1/5 1/6 1/8 1/10 1/13 1/15 1/20 1/25 1/30 1/40 1/50 1/60 1/80 1/100 1/125 1/160 1/200 " +
		"1/250 1/320 1/400 1/500 1/640 1/800 1/1000 1/1250 1/1600 1/2000 1/2500 1/3200 1/4000"),
	Aperture: strings.Fields("4 4.5 5 5.6 6.3 7.1 8 9 10 11 13 14 16 18 20 22"),
}

// Fake is a camera that serves generated frames and fails on demand.
// Unlike other cameras it is safe for concurrent use.
type Fake struct {
	mu           sync.Mutex
	err          error
	disconnected bool
	closed       bool
	liveView     bool
	frames       int
	settings     map[Setting]string
	zoom         float64
	part         Part
}

func NewFake() *Fake {
	return &Fake{
		zoom: 1,
		part: WholeFrame,
		settings: map[Setting]string{
			ISO:      "100",
			Shutter:  "1/13",
			Aperture: "8",
		},
	}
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
	f.stop()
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
	f.stop()
	return nil
}

func (f *Fake) MagnificationChoices() []float64 {
	return []float64{1, 5}
}

// SetMagnification only keeps the values for Magnification(). The frames
// stay the same.
func (f *Fake) SetMagnification(zoom, x, y float64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return err
	}
	part, err := MagnifiedPart(f.MagnificationChoices(), zoom, x, y)
	if err != nil {
		return err
	}
	if zoom != 1 && !f.liveView {
		return ErrLiveViewOff
	}
	f.zoom, f.part = zoom, part
	return nil
}

func (f *Fake) Magnification() (float64, Part) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.zoom, f.part
}

func (f *Fake) Setting(s Setting) (string, []string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return "", nil, err
	}
	choices, ok := fakeChoices[s]
	if !ok {
		return "", nil, fmt.Errorf("unknown setting %q", s)
	}
	return f.settings[s], slices.Clone(choices), nil
}

func (f *Fake) SetSetting(s Setting, value string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return err
	}
	choices, ok := fakeChoices[s]
	if !ok {
		return fmt.Errorf("unknown setting %q", s)
	}
	if !slices.Contains(choices, value) {
		return fmt.Errorf("%w: %s %q", ErrNotOffered, s, value)
	}
	f.settings[s] = value
	return nil
}

// TakePhoto returns a small RAW file that shows a dark disc on grey. The lens
// is on MF.
func (f *Fake) TakePhoto() (Photo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.check(); err != nil {
		return Photo{}, err
	}
	return Photo{
		Data: bytes.Clone(fakePhoto()),
		Ext:  "dng",
	}, nil
}

func (f *Fake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	f.stop()
	return nil
}

// stop needs f.mu held. Live view shows the whole frame when it comes back.
func (f *Fake) stop() {
	f.liveView = false
	f.zoom, f.part = 1, WholeFrame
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

var fakePhoto = sync.OnceValue(func() []byte {
	return rawtest.Photo{
		Width:      518,
		Height:     346,
		Background: [3]float64{0.4, 0.4, 0.4},
		Coin:       [3]float64{0.1, 0.08, 0.05},
	}.DNG()
})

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
