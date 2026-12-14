package raw

import (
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
