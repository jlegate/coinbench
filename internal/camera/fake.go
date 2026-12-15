package camera

import (
	"bytes"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"math"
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
	// A real camera can send smaller frames when magnified.
	fakeMagnifiedWidth  = 1024
	fakeMagnifiedHeight = 680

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
	af           bool
	frames       int
	settings     map[Setting]string
	zoom         float64
	part         Part
	blur         int
	// The frames of part at blur, each made when it is first asked for. The
	// sharp whole frames are shared instead.
	cached [fakeFrameCount][]byte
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

// SetAF makes the next photos report that the lens is on autofocus, or not.
func (f *Fake) SetAF(on bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.af = on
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
	i := f.frames % fakeFrameCount
	f.frames++
	if f.part == WholeFrame && f.blur == 0 {
		return bytes.Clone(fakeFrame(i)), nil
	}
	if f.cached[i] == nil {
		f.cached[i] = encodeFakeFrame(f.part, i, f.blur)
	}
	return bytes.Clone(f.cached[i]), nil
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
	f.show(zoom, part)
	return nil
}

func (f *Fake) Magnification() (float64, Part) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.zoom, f.part
}

// Defocus blurs the frames from now on, more for each step. 0 is sharp, and
// so are negative steps.
func (f *Fake) Defocus(steps int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.blur = max(steps, 0)
	f.cached = [fakeFrameCount][]byte{}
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

// TakePhoto returns a small RAW file that shows a dark disc on grey. The grey
// is 0.4 at 1/13 and twice as bright three places slower, up to clipping. It
// takes as long as the shutter, or no time for a shutter that doesn't read.
func (f *Fake) TakePhoto() (Photo, error) {
	f.mu.Lock()
	if err := f.check(); err != nil {
		f.mu.Unlock()
		return Photo{}, err
	}
	shutter, af := f.settings[Shutter], f.af
	f.mu.Unlock()

	if seconds, err := ShutterSeconds(shutter); err == nil {
		time.Sleep(time.Duration(seconds * float64(time.Second)))
	}
	return Photo{
		Data: bytes.Clone(fakePhoto(shutter)),
		Ext:  "dng",
		AF:   af,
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
	f.show(1, WholeFrame)
}

// show needs f.mu held.
func (f *Fake) show(zoom float64, part Part) {
	f.zoom, f.part = zoom, part
	f.cached = [fakeFrameCount][]byte{}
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

// One photo is kept per shutter, made when it is first asked for.
var fakePhotos = struct {
	sync.Mutex
	byShutter map[string][]byte
}{byShutter: map[string][]byte{}}

func fakePhoto(shutter string) []byte {
	fakePhotos.Lock()
	defer fakePhotos.Unlock()
	if data, ok := fakePhotos.byShutter[shutter]; ok {
		return data
	}
	// Places in the list are exact thirds of a stop, which the names are not.
	gain := 1.0
	choices := fakeChoices[Shutter]
	if i := slices.Index(choices, shutter); i >= 0 {
		gain = math.Exp2(float64(slices.Index(choices, "1/13")-i) / 3)
	}
	level := func(l float64) float64 {
		return min(l*gain, 1)
	}
	data := rawtest.Photo{
		Width:      518,
		Height:     346,
		Background: [3]float64{level(0.4), level(0.4), level(0.4)},
		Coin:       [3]float64{level(0.1), level(0.08), level(0.05)},
	}.DNG()
	fakePhotos.byShutter[shutter] = data
	return data
}

// Encoding is slow under the race detector, so each frame is encoded once.
var fakeFrames [fakeFrameCount]struct {
	once sync.Once
	data []byte
}

func fakeFrame(i int) []byte {
	slot := &fakeFrames[i]
	slot.once.Do(func() {
		slot.data = encodeFakeFrame(WholeFrame, i, 0)
	})
	return slot.data
}

// encodeFakeFrame draws part of the scene, and over it a white bar that is one
// step further for each i. Then it blurs the whole picture by blur pixels each
// way.
func encodeFakeFrame(part Part, i, blur int) []byte {
	size := image.Pt(fakeWidth, fakeHeight)
	if part != WholeFrame {
		size = image.Pt(fakeMagnifiedWidth, fakeMagnifiedHeight)
	}
	img := image.NewGray(image.Rectangle{Max: size})
	drawFakeScene(img, part)
	barWidth := size.X / fakeFrameCount
	bar := image.Rect(i*barWidth, 0, (i+1)*barWidth, size.Y)
	draw.Draw(img, bar, image.White, image.Point{}, draw.Src)
	if blur > 0 {
		img = boxBlur(img, blur)
	}

	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		panic(err)
	}
	return buf.Bytes()
}

// drawFakeScene draws the part of the fake's scene that img shows: a round
// coin on grey, under a grid with a line every tenth of the frame and a cross
// in the middle, inside a black border.
func drawFakeScene(img *image.Gray, part Part) {
	size := img.Bounds().Size()
	// at returns the pixel for a place in the frame, which can lie outside img.
	at := func(x, y float64) image.Point {
		return image.Pt(
			int((x-part.X)/part.W*float64(size.X)),
			int((y-part.Y)/part.H*float64(size.Y)),
		)
	}
	// draw.Draw() takes ten times as long on a grey picture.
	fill := func(r image.Rectangle, shade uint8) {
		r = r.Intersect(img.Bounds())
		for y := r.Min.Y; y < r.Max.Y; y++ {
			row := img.Pix[img.PixOffset(r.Min.X, y):img.PixOffset(r.Max.X, y)]
			for i := range row {
				row[i] = shade
			}
		}
	}
	fill(image.Rectangle{Min: at(0.01, 0.01), Max: at(0.99, 0.99)}, 128)

	const radius = 0.3 // of the frame's height
	for row := range size.Y {
		y := part.Y + part.H*float64(row)/float64(size.Y)
		if across := radius*radius - (y-0.5)*(y-0.5); across > 0 {
			half := math.Sqrt(across) * fakeHeight / fakeWidth
			fill(image.Rect(at(0.5-half, 0).X, row, at(0.5+half, 0).X, row+1), 208)
		}
	}
	for i := 1; i < 10; i++ {
		line := float64(i) / 10
		fill(image.Rectangle{Min: at(line, 0.01), Max: at(line+0.004, 0.99)}, 64)
		fill(image.Rectangle{Min: at(0.01, line), Max: at(0.99, line+0.004)}, 64)
	}
	// A black cross marks the middle, its arms as long as each other.
	fill(image.Rectangle{Min: at(0.48, 0.497), Max: at(0.52, 0.503)}, 0)
	fill(image.Rectangle{Min: at(0.498, 0.47), Max: at(0.502, 0.53)}, 0)
}

// boxBlur returns img with each pixel the mean of the pixels up to radius
// away across, then the same down.
func boxBlur(img *image.Gray, radius int) *image.Gray {
	size := img.Bounds().Size()
	across := image.NewGray(img.Bounds())
	for y := range size.Y {
		row := y * img.Stride
		blurLine(across.Pix[row:], img.Pix[row:], size.X, 1, radius)
	}
	down := image.NewGray(img.Bounds())
	for x := range size.X {
		blurLine(down.Pix[x:], across.Pix[x:], size.Y, across.Stride, radius)
	}
	return down
}

// blurLine sets n pixels of dst, step apart, to the mean of the pixels of src
// up to radius away on the same line. Past the ends it repeats the end pixel.
func blurLine(dst, src []uint8, n, step, radius int) {
	at := func(i int) int {
		return int(src[min(max(i, 0), n-1)*step])
	}
	sum := 0
	for i := -radius; i <= radius; i++ {
		sum += at(i)
	}
	for i := range n {
		dst[i*step] = uint8(sum / (2*radius + 1))
		sum += at(i+radius+1) - at(i-radius)
	}
}
