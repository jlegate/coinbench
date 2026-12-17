package raw

import (
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jlegate/coinbench/internal/raw/rawtest"
)

func mustMeasure(t *testing.T, m *Image, r Region) Measurement {
	t.Helper()
	got, err := m.Measure(r)
	if err != nil {
		t.Fatalf("Measure(%+v): %v", r, err)
	}
	return got
}

// wantColor allows for the rounding to whole sensor values.
func wantColor(t *testing.T, got Measurement, r, g, b float64) {
	t.Helper()
	for _, c := range []struct {
		name      string
		got, want float64
	}{
		{"red", got.R, r},
		{"green", got.G, g},
		{"blue", got.B, b},
	} {
		if !(math.Abs(c.got-c.want) <= 0.0001) {
			t.Errorf("%s is %.5f, want %.5f", c.name, c.got, c.want)
		}
	}
}

func TestMeasureKnown(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	background, coin := photo.Background, photo.Coin
	tests := []struct {
		name   string
		region Region
		want   [3]float64
	}{
		{"background", Region{X: 0.5, W: 0.5, H: 0.2}, background},
		{"background from an odd pixel", Region{X: 45.0 / 64, Y: 5.0 / 48, W: 10.0 / 64, H: 30.0 / 48}, background},
		{"coin", Region{X: 28.0 / 64, Y: 20.0 / 48, W: 8.0 / 64, H: 8.0 / 48}, coin},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := mustMeasure(t, m, tt.region)
			wantColor(t, got, tt.want[0], tt.want[1], tt.want[2])
			if got.Clipped != 0 {
				t.Errorf("%d pixels are clipped, want 0", got.Clipped)
			}
		})
	}
}

// Cameras can have a different black level for each color, also for the two greens.
func TestMeasureBlackLevels(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	m.blacks = [4]int{0, 1000, 2000, 3000}
	got := mustMeasure(t, m, Region{X: 0.5, W: 0.5, H: 0.2})
	// The background is 5509, 6662 and 6086, and white is 13584.
	wantColor(t, got, 0.40555, (0.44993+0.34600)/2, 0.35273)
}

// Noise puts values below black, and a sensor can pass the white level LibRaw reports.
func TestMeasureOutsideTheRange(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	background := Region{X: 0.5, W: 0.5, H: 0.2} // 32 by 10 pixels of 5509, 6662 and 6086
	m.blacks = [4]int{7000, 7000, 7000, 7000}
	wantColor(t, mustMeasure(t, m, background), -0.22646, -0.05134, -0.13882)

	m.blacks = [4]int{}
	m.white = 6000
	got := mustMeasure(t, m, background)
	wantColor(t, got, 0.91817, 1.11033, 1.01433)
	if got.Clipped != 240 {
		t.Errorf("%d pixels are clipped, want the 240 green and blue ones", got.Clipped)
	}
}

func TestMeasureClipped(t *testing.T) {
	plain := photo
	plain.Clipped = false
	bright := plain
	bright.Background = [3]float64{0.985, 0.985, 0.985}
	brighter := plain
	brighter.Background = [3]float64{0.995, 0.995, 0.995}
	// The T3i's green can stop one count below white.
	almost := plain
	almost.Background[1] = 1 - 1.0/(rawtest.White-rawtest.Black)
	corner := Region{W: 0.25, H: 0.25} // 16 by 12 pixels
	tests := []struct {
		name   string
		photo  rawtest.Photo
		region Region
		want   int
	}{
		{"whole frame", photo, Region{W: 1, H: 1}, 64},
		{"top left quarter", photo, Region{W: 0.5, H: 0.5}, 64},
		{"partly covered pixels", photo, Region{X: 6.5 / 64, Y: 6.5 / 48, W: 0.75 / 64, H: 0.75 / 48}, 4},
		{"nothing clipped", plain, corner, 0},
		{"under the margin", bright, corner, 0},
		{"inside the margin", brighter, corner, 16 * 12},
		{"green one count below white", almost, corner, 16 * 12 / 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mustDecode(t, tt.photo.DNG())
			if got := mustMeasure(t, m, tt.region).Clipped; got != tt.want {
				t.Errorf("%d pixels are clipped, want %d", got, tt.want)
			}
		})
	}
}

func TestMeasureEdges(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	mustMeasure(t, m, Region{X: 0.7, W: 0.3, H: 1})
	whole := mustMeasure(t, m, Region{W: 1, H: 1})
	if got := mustMeasure(t, m, Region{W: 1 + 5e-10, H: 1 + 5e-10}); got != whole {
		t.Errorf("a hair over the frame gives %+v, want %+v", got, whole)
	}
}

func TestMeasureRejects(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	nan, inf := math.NaN(), math.Inf(1)
	const outside, small = "outside the frame", "too small"
	tests := []struct {
		name   string
		region Region
		want   string
	}{
		{"all zero", Region{}, outside},
		{"no width", Region{X: 0.5, H: 1}, outside},
		{"no height", Region{Y: 0.5, W: 1}, outside},
		{"negative width", Region{X: 0.5, W: -0.2, H: 1}, outside},
		{"negative height", Region{Y: 0.5, W: 1, H: -0.2}, outside},
		{"huge negative width", Region{X: 0.5, W: -1e300, H: 1}, outside},
		{"huge negative height", Region{Y: 0.5, W: 1, H: -1e300}, outside},
		{"negative X", Region{X: -0.1, W: 0.5, H: 1}, outside},
		{"negative Y", Region{Y: -0.1, W: 1, H: 0.5}, outside},
		{"too far right", Region{X: 0.6, W: 0.5, H: 1}, outside},
		{"too far down", Region{Y: 0.6, W: 1, H: 0.5}, outside},
		{"NaN X", Region{X: nan, W: 1, H: 1}, outside},
		{"NaN Y", Region{Y: nan, W: 1, H: 1}, outside},
		{"NaN width", Region{W: nan, H: 1}, outside},
		{"NaN height", Region{W: 1, H: nan}, outside},
		{"infinite width", Region{W: inf, H: 1}, outside},
		{"infinite height", Region{W: 1, H: inf}, outside},
		{"one pixel wide", Region{W: 0.001, H: 1}, small},
		{"one pixel high", Region{W: 1, H: 0.001}, small},
		{"one pixel wide without red", Region{X: 1.0 / 64, W: 0.001, H: 1}, small},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := m.Measure(tt.region)
			if err == nil {
				t.Fatalf("got %+v, want an error", got)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %q, want %q", err, tt.want)
			}
		})
	}
}

func TestMeasureClosed(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	m.Close()
	if got, err := m.Measure(Region{W: 1, H: 1}); err == nil {
		t.Errorf("got %+v, want an error", got)
	}
}

// TestRealPhotos needs photos of one setup, from a real camera, in COINBENCH_CR2.
func TestRealPhotos(t *testing.T) {
	files := filepath.SplitList(os.Getenv("COINBENCH_CR2"))
	if len(files) < 2 {
		t.Skip("COINBENCH_CR2 doesn't have two files")
	}
	var first float64
	for i, file := range files {
		d, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		got := mustMeasure(t, mustDecode(t, d), Region{X: 0.03, Y: 0.30, W: 0.10, H: 0.40})
		t.Logf("%s: %+v", filepath.Base(file), got)
		if got.Clipped != 0 {
			t.Errorf("%s: %d pixels are clipped, want 0", file, got.Clipped)
		}
		if i == 0 {
			first = got.G
		}
		if stops := math.Log2(got.G / first); !(math.Abs(stops) <= 0.07) {
			t.Errorf("%s: green is %.3f stop from the first photo, want at most 0.07", file, stops)
		}
	}
}

// evenPhoto is large enough for regionAt(): 64 by 64 pixels, tiles of 8 by 8.
var evenPhoto = rawtest.Photo{
	Width:      256,
	Height:     192,
	Background: [3]float64{0.30, 0.40, 0.35},
	Coin:       [3]float64{0.10, 0.08, 0.05},
}

// regionAt is 64 by 64 pixels of evenPhoto with its top left corner at x, y.
func regionAt(x, y int) Region {
	return Region{
		X: float64(x) / 256,
		Y: float64(y) / 192,
		W: 64.0 / 256,
		H: 64.0 / 192,
	}
}

// bare is regionAt() on bare background, left of the coin.
var bare = regionAt(8, 16)

// acrossRegion returns how far x, a fraction of the frame, is across bare: -0.5
// at its left edge and 0.5 at its right edge.
func acrossRegion(x float64) float64 {
	return (x-bare.X)/bare.W - 0.5
}

func mustUnevenness(t *testing.T, p rawtest.Photo, r Region) float64 {
	t.Helper()
	got, err := mustDecode(t, p.DNG()).Unevenness(r)
	if err != nil {
		t.Fatalf("Unevenness(%+v): %v", r, err)
	}
	return got
}

func TestUnevenness(t *testing.T) {
	lit := func(light func(x, y float64) float64) rawtest.Photo {
		p := evenPhoto
		p.Light = light
		return p
	}
	bright := evenPhoto
	bright.Coin = [3]float64{0.8, 0.9, 0.85}
	darker := evenPhoto
	darker.Coin = [3]float64{0.15, 0.2, 0.175} // a stop below the background
	// The coin's left edge is at x 80, and the region reaches to 112.
	acrossTheCoin := regionAt(48, 64)
	tests := []struct {
		name   string
		photo  rawtest.Photo
		region Region
		want   float64
		within float64
	}{
		{"even", evenPhoto, bare, 0, 0.001},
		{"steeper to the right", lit(func(x, y float64) float64 { return 1 + 3*x }), bare, 0, 0.002},
		{"steeper downwards", lit(func(x, y float64) float64 { return 1 + 3*y }), bare, 0, 0.002},
		{"steeper both ways", lit(func(x, y float64) float64 { return 1 + 1.5*x + 1.5*y }), bare, 0, 0.002},
		// A plane leaves a curve's middle and edges: 0.4724 is worked out to give 0.07.
		{"curved", lit(func(x, y float64) float64 {
			u := acrossRegion(x)
			return 1 + 0.4724*u*u
		}), bare, 0.07, 0.003},
		// Half a stop from the middle on. The plane takes up more than half of it.
		{"a step along the middle", lit(func(x, y float64) float64 {
			if acrossRegion(x) < 0 {
				return 1
			}
			return math.Sqrt2
		}), bare, 0.2236, 0.005},
		// One stop darker in the top left tile only. The plane takes up little of it.
		{"a shadow on one corner tile", lit(func(x, y float64) float64 {
			if acrossRegion(x) < -0.5+1.0/8 && y < bare.Y+bare.H/8 {
				return 0.5
			}
			return 1
		}), bare, 0.935, 0.01},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := mustUnevenness(t, tt.photo, tt.region); !(math.Abs(got-tt.want) <= tt.within) {
				t.Errorf("got %.4f stop, want %.4f within %v", got, tt.want, tt.within)
			}
		})
	}

	// Only green counts: a coin of the background's green and other red and blue.
	sameGreen := evenPhoto
	sameGreen.Coin = [3]float64{0.1, 0.4, 0.9}
	if got := mustUnevenness(t, sameGreen, acrossTheCoin); !(got <= 0.001) {
		t.Errorf("across a coin of the same green: got %.4f stop, want near 0", got)
	}

	// The coin covers 28 of the 64 pixels of the bottom right tile, and nothing
	// of the other tiles. A shadow on a corner tile is in the table above.
	cornerOnCoin := regionAt(34, 2)
	for name, p := range map[string]rawtest.Photo{"brighter": bright, "a stop darker": darker} {
		if got := mustUnevenness(t, p, acrossTheCoin); !(got > 0.5) {
			t.Errorf("across the edge of a %s coin: got %.3f stop, want over 0.5", name, got)
		}
		if got := mustUnevenness(t, p, cornerOnCoin); !(got > 0.2) {
			t.Errorf("a %s coin on one corner tile: got %.3f stop, want over 0.2", name, got)
		}
		if got := mustUnevenness(t, p, bare); !(got <= 0.001) {
			t.Errorf("beside a %s coin: got %.4f stop, want near 0", name, got)
		}
	}
}

func TestUnevennessRejects(t *testing.T) {
	m := mustDecode(t, evenPhoto.DNG())
	nan := math.NaN()
	for _, r := range []Region{
		{},
		{X: 0.5, H: 1},
		{X: -0.1, W: 0.5, H: 1},
		{X: 0.6, W: 0.5, H: 1},
		{X: nan, W: 1, H: 1},
		{W: 1, H: nan},
	} {
		if got, err := m.Unevenness(r); err == nil || !strings.Contains(err.Error(), "outside the frame") {
			t.Errorf("%+v: got %v, %v, want outside the frame", r, got, err)
		}
	}

	// Tiles of 2 by 2 pixels, with 2 green ones each.
	small := Region{
		X: bare.X,
		Y: bare.Y,
		W: 16.0 / 256,
		H: 16.0 / 192,
	}
	if got, err := m.Unevenness(small); !errors.Is(err, ErrFewPixels) {
		t.Errorf("too few pixels: got %v, %v, want %v", got, err, ErrFewPixels)
	}
	if _, err := m.Unevenness(bare); err != nil {
		t.Errorf("the same image at the full size: %v", err)
	}

	// Tiles of 4 by 8 pixels have 16 green ones. One pixel less across makes some
	// tiles 3 pixels wide.
	enough := Region{
		X: bare.X,
		Y: bare.Y,
		W: 32.0 / 256,
		H: bare.H,
	}
	if _, err := m.Unevenness(enough); err != nil {
		t.Errorf("16 green pixels a tile: %v", err)
	}
	enough.W = 31.0 / 256
	if got, err := m.Unevenness(enough); !errors.Is(err, ErrFewPixels) {
		t.Errorf("12 green pixels in some tiles: got %v, %v, want %v", got, err, ErrFewPixels)
	}

	// Nearly black but for the right column of tiles: every tile is above 0, but
	// the plane through them is below 0 on the left.
	steep := evenPhoto
	steep.Light = func(x, y float64) float64 {
		if acrossRegion(x) < 0.5-1.0/8 {
			return 0.003
		}
		return 1
	}
	if got, err := mustDecode(t, steep.DNG()).Unevenness(bare); !errors.Is(err, ErrNotAbove0) {
		t.Errorf("a plane below 0: got %v, %v, want %v", got, err, ErrNotAbove0)
	}

	// The plane is above 0 everywhere, but the top left tile is black.
	blackTile := evenPhoto
	blackTile.Light = func(x, y float64) float64 {
		if acrossRegion(x) < -0.5+1.0/8 && y < bare.Y+bare.H/8 {
			return 0
		}
		return 1
	}
	if got, err := mustDecode(t, blackTile.DNG()).Unevenness(bare); !errors.Is(err, ErrNotAbove0) {
		t.Errorf("a black tile: got %v, %v, want %v", got, err, ErrNotAbove0)
	}

	black := evenPhoto
	black.Background = [3]float64{}
	if got, err := mustDecode(t, black.DNG()).Unevenness(bare); !errors.Is(err, ErrNotAbove0) {
		t.Errorf("black: got %v, %v, want %v", got, err, ErrNotAbove0)
	}

	m.Close()
	if got, err := m.Unevenness(bare); err == nil {
		t.Errorf("closed: got %v, want an error", got)
	}
}

// TestRealPhotosUneven logs the unevenness of a region in real photos. It needs
// the files in COINBENCH_CR2 and the region as x,y,w,h in COINBENCH_REGION.
func TestRealPhotosUneven(t *testing.T) {
	files := filepath.SplitList(os.Getenv("COINBENCH_CR2"))
	text := os.Getenv("COINBENCH_REGION")
	if len(files) == 0 || text == "" {
		t.Skip("COINBENCH_CR2 or COINBENCH_REGION is not set")
	}
	var r Region
	if _, err := fmt.Sscanf(text, "%g,%g,%g,%g", &r.X, &r.Y, &r.W, &r.H); err != nil {
		t.Fatalf("COINBENCH_REGION is %q, want x,y,w,h: %v", text, err)
	}
	for _, file := range files {
		d, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		got, err := mustDecode(t, d).Unevenness(r)
		if err != nil {
			t.Errorf("%s: %v", file, err)
			continue
		}
		t.Logf("%s: %.3f stop", filepath.Base(file), got)
	}
}
