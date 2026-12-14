package raw

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/jlegate/coinbench/internal/raw/rawtest"
)

// Pixels in the photo.
var (
	inBackground = image.Pt(50, 10)
	inClipped    = image.Pt(3, 3)
)

func mustRender(t *testing.T, m *Image, red, blue, gain float64) *image.RGBA {
	t.Helper()
	img, err := m.render(red, blue, gain)
	if err != nil {
		t.Fatalf("render(%v, %v, %v): %v", red, blue, gain, err)
	}
	t.Cleanup(func() { freePixels(img) })
	return img
}

// wantRGB allows for rounding.
func wantRGB(t *testing.T, img image.Image, at image.Point, r, g, b int) {
	t.Helper()
	got := color.RGBAModel.Convert(img.At(at.X, at.Y)).(color.RGBA)
	near := func(got uint8, want int) bool {
		return max(int(got)-want, want-int(got)) <= 1
	}
	if !near(got.R, r) || !near(got.G, g) || !near(got.B, b) || got.A != 255 {
		t.Errorf("the pixel at %v is %v, want near {%d %d %d 255}", at, got, r, g, b)
	}
}

// linear undoes the sRGB curve.
func linear(v uint8) float64 {
	s := float64(v) / 255
	if s <= 0.04045 {
		return s / 12.92
	}
	return math.Pow((s+0.055)/1.055, 2.4)
}

func TestRenderColors(t *testing.T) {
	grey := photo
	grey.Clipped = false
	grey.Background = [3]float64{0.8, 0.8, 0.8}
	dark := photo
	dark.Clipped = false
	dark.Background = [3]float64{0.2, 0.2, 0.2}
	dark.Coin = [3]float64{0.02, 0.02, 0.02}
	swapped := photo
	swapped.Swapped = true
	// These make the photo's background neutral.
	const red, blue = 0.40 / 0.30, 0.40 / 0.35
	tests := []struct {
		name            string
		photo           rawtest.Photo
		red, blue, gain float64
		at              image.Point
		want            [3]int
	}{
		{"sRGB curve", photo, 1, 1, 1, inBackground, [3]int{149, 170, 160}},
		{"one stop of gain", photo, 1, 1, 2, inBackground, [3]int{204, 232, 218}},
		{"white balance", photo, red, blue, 2, inBackground, [3]int{232, 232, 232}},
		{"red multiplier below 1", photo, 0.5, 1, 1, inBackground, [3]int{108, 170, 160}},
		{"blue multiplier below 1", photo, 1, 0.5, 1, inBackground, [3]int{149, 170, 117}},
		{"clipped", photo, red, blue, 1, inClipped, [3]int{255, 255, 255}},
		{"clipped with a gain below 1", photo, red, blue, 0.5, inClipped, [3]int{188, 188, 188}},
		{"camera colors", swapped, 1, 1, 1, inBackground, [3]int{149, 160, 170}},
		{"camera colors, blue multiplier", swapped, 1, 0.5, 1, inBackground, [3]int{149, 117, 170}},
		{"nothing clipped", grey, 1, 1, 1, inBackground, [3]int{232, 232, 232}},
		{"all dark", dark, 1, 1, 1, inBackground, [3]int{124, 124, 124}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			img := mustRender(t, mustDecode(t, tt.photo.DNG()), tt.red, tt.blue, tt.gain)
			wantRGB(t, img, tt.at, tt.want[0], tt.want[1], tt.want[2])
		})
	}
}

func TestRenderIgnoresRotation(t *testing.T) {
	rotated := photo
	rotated.Rotated = true
	want := mustRender(t, mustDecode(t, photo.DNG()), 1, 1, 1)
	got := mustRender(t, mustDecode(t, rotated.DNG()), 1, 1, 1)
	if size := image.Rect(0, 0, 64, 48); got.Rect != size {
		t.Fatalf("the photo is %v, want %v", got.Rect, size)
	}
	if !bytes.Equal(got.Pix, want.Pix) {
		t.Error("the pixels differ from the photo that isn't tagged as rotated")
	}
}

func TestRenderRejects(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	for _, v := range []float64{0, -1, math.NaN(), math.Inf(1), math.Inf(-1), 0.009, 101} {
		for i := range 3 {
			args := [3]float64{1, 1, 1}
			args[i] = v
			_, err := m.JPEG(args[0], args[1], args[2])
			if err == nil || !strings.Contains(err.Error(), "from 0.01 to 100") {
				t.Errorf("JPEG(%v): got error %v, want one with the range", args, err)
			}
		}
	}
	// The image still works, up to the ends of the range.
	for _, v := range []float64{0.01, 100} {
		mustRender(t, m, v, 1, 1)
		mustRender(t, m, 1, v, 1)
		mustRender(t, m, 1, 1, v)
	}
}

func TestRenderClosed(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	m.Close()
	if _, err := m.JPEG(1, 1, 1); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("got error %v, want that the image is closed", err)
	}
}

// When LibRaw fails, it can free the sensor values that Measure() reads.
func TestRenderFails(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	m.lr.progress_flags = 0 // as if the file was never decoded
	if _, err := m.JPEG(1, 1, 1); err == nil || !strings.Contains(err.Error(), "Out of order call") {
		t.Errorf("got error %v, want LibRaw's", err)
	}
	if _, err := m.Measure(Region{W: 1, H: 1}); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Errorf("Measure() gives error %v, want that the image is closed", err)
	}
}

func TestRenderWrongSize(t *testing.T) {
	for _, change := range []func(*Image){
		func(m *Image) { m.width-- },
		func(m *Image) { m.width, m.height = m.height, m.width },
	} {
		m := mustDecode(t, photo.DNG())
		change(m)
		if _, err := m.JPEG(1, 1, 1); err == nil || !strings.Contains(err.Error(), "64 by 48") {
			t.Errorf("want %d by %d: got error %v, want one with LibRaw's size", m.width, m.height, err)
		}
	}
}

func TestJPEG(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	var first []byte
	for i, m := range []*Image{m, m, mustDecode(t, photo.DNG())} {
		got, err := m.JPEG(0.40/0.30, 0.40/0.35, 2)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			first = got
		}
		if !bytes.Equal(got, first) {
			t.Errorf("JPEG %d differs from the first", i+1)
		}
	}
	img, err := jpeg.Decode(bytes.NewReader(first))
	if err != nil {
		t.Fatal(err)
	}
	if size := image.Rect(0, 0, 64, 48); img.Bounds() != size {
		t.Errorf("the JPEG is %v, want %v", img.Bounds(), size)
	}
	wantRGB(t, img, inBackground, 232, 232, 232)
}

// threads returns how many threads the process has.
func threads(t *testing.T) int {
	t.Helper()
	tasks, err := os.ReadDir("/proc/self/task")
	if err != nil {
		t.Skip(err)
	}
	return len(tasks)
}

// Go renders from many threads, and LibRaw's helpers would stay on each of them.
func TestRenderLeavesNoThreads(t *testing.T) {
	if runtime.NumCPU() < 2 {
		t.Skip("LibRaw starts no helpers on one CPU")
	}
	const renders = 20
	before := threads(t)
	done := make(chan struct{})
	defer close(done)
	for range renders {
		m := mustDecode(t, photo.DNG())
		errs := make(chan error)
		go func() {
			runtime.LockOSThread() // a thread of its own, until the test ends
			img, err := m.render(1, 1, 1)
			if err == nil {
				freePixels(img)
			}
			errs <- err
			<-done
		}()
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	// Helpers that stay are at least one more thread for each render.
	if got, most := threads(t), before+renders+renders/2; got > most {
		t.Errorf("the process has %d threads, up from %d, want at most %d", got, before, most)
	}
}

// TestRealPhotoJPEG needs a photo from a real camera in COINBENCH_CR2, and writes
// the JPEG to COINBENCH_JPEG if that is set.
func TestRealPhotoJPEG(t *testing.T) {
	files := filepath.SplitList(os.Getenv("COINBENCH_CR2"))
	if len(files) == 0 {
		t.Skip("COINBENCH_CR2 is not set")
	}
	d, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	m := mustDecode(t, d)
	region := Region{X: 0.03, Y: 0.30, W: 0.10, H: 0.40}
	bg := mustMeasure(t, m, region)
	data, err := m.JPEG(bg.G/bg.R, bg.G/bg.B, 0.8/bg.G)
	if err != nil {
		t.Fatal(err)
	}
	if file := os.Getenv("COINBENCH_JPEG"); file != "" {
		if err := os.WriteFile(file, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if size := image.Rect(0, 0, m.width, m.height); img.Bounds() != size {
		t.Fatalf("the JPEG is %v, want %v", img.Bounds(), size)
	}

	var red, green, blue float64
	w, h := float64(m.width), float64(m.height)
	n := 0.0
	for y := int(region.Y * h); y < int((region.Y+region.H)*h); y++ {
		for x := int(region.X * w); x < int((region.X+region.W)*w); x++ {
			p := color.RGBAModel.Convert(img.At(x, y)).(color.RGBA)
			red += linear(p.R)
			green += linear(p.G)
			blue += linear(p.B)
			n++
		}
	}
	for _, mean := range []float64{red / n, green / n, blue / n} {
		if !(math.Abs(mean-0.80) <= 0.02) {
			t.Errorf("the background is %.4f %.4f %.4f, want 0.80", red/n, green/n, blue/n)
			break
		}
	}

	t.Logf("%d by %d, %d bytes, background %.4f %.4f %.4f", m.width, m.height, len(data), red/n, green/n, blue/n)
}
