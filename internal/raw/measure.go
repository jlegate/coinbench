package raw

import (
	"errors"
	"math"
)

// Part of the range from black to white. At ISO 100 some of the T3i's colors clip
// one count below the white level LibRaw reports. Other ISOs and cameras are not checked.
const clipMargin = 0.01

// Unevenness() splits a region into tiles by tiles parts, and each needs at
// least minTileGreen green pixels.
const (
	tiles        = 8
	minTileGreen = 16
)

var (
	ErrFewPixels = errors.New("raw: the region has too few pixels for its tiles")
	ErrNotAbove0 = errors.New("raw: the region is black in places")
)

// Region is a rectangle in fractions of the frame. X and Y are the top left corner.
type Region struct {
	X, Y, W, H float64
}

// Measurement is the average of a region. 0 is black and 1 is clipped.
type Measurement struct {
	R, G, B float64
	Clipped int // sensor pixels at the limit, any color
}

// Measure averages a region. Pixels that are only partly inside count in full.
func (m *Image) Measure(r Region) (Measurement, error) {
	x0, y0, x1, y1, err := m.pixels(r)
	if err != nil {
		return Measurement{}, err
	}
	var sums, counts [4]float64 // by color()
	clipped := 0
	for y := y0; y < y1; y++ {
		for x := x0; x < x1; x++ {
			c := m.color(x, y)
			black := m.blacks[c]
			level := float64(m.value(x, y)-black) / float64(m.white-black)
			sums[c] += level
			counts[c]++
			if level >= 1-clipMargin {
				clipped++
			}
		}
	}
	if counts[0] == 0 || counts[1]+counts[3] == 0 || counts[2] == 0 {
		return Measurement{}, errors.New("raw: the region is too small to have every color")
	}
	return Measurement{
		R:       sums[0] / counts[0],
		G:       (sums[1] + sums[3]) / (counts[1] + counts[3]),
		B:       sums[2] / counts[2],
		Clipped: clipped,
	}, nil
}

// pixels returns the pixels that r covers, partly covered ones included.
func (m *Image) pixels(r Region) (x0, y0, x1, y1 int, err error) {
	if m.lr == nil {
		return 0, 0, 0, 0, errors.New("raw: the image is closed")
	}
	// Fractions that should add up to 1 can end a little above it.
	const end = 1 + 1e-9
	inside := r.X >= 0 && r.Y >= 0 && r.W > 0 && r.H > 0 && r.X+r.W <= end && r.Y+r.H <= end
	if !inside { // also when one is NaN
		return 0, 0, 0, 0, errors.New("raw: the region is empty or outside the frame")
	}
	width, height := float64(m.width), float64(m.height)
	x0, x1 = int(r.X*width), min(int(math.Ceil((r.X+r.W)*width)), m.width)
	y0, y1 = int(r.Y*height), min(int(math.Ceil((r.Y+r.H)*height)), m.height)
	return x0, y0, x1, y1, nil
}

// Unevenness splits r into tiles, averages the green of each, and fits a flat,
// tilted plane through the averages. It returns the largest distance of a tile
// from the plane in stops, so light that changes in a straight line gives 0.
func (m *Image) Unevenness(r Region) (float64, error) {
	x0, y0, x1, y1, err := m.pixels(r)
	if err != nil {
		return 0, err
	}
	var sums, counts [tiles][tiles]float64
	for y := y0; y < y1; y++ {
		row := (y - y0) * tiles / (y1 - y0)
		for x := x0; x < x1; x++ {
			c := m.color(x, y)
			if c != 1 && c != 3 {
				continue
			}
			col := (x - x0) * tiles / (x1 - x0)
			black := m.blacks[c]
			sums[row][col] += float64(m.value(x, y)-black) / float64(m.white-black)
			counts[row][col]++
		}
	}

	// Least squares on a regular grid around 0: the mean and two slopes.
	const middle = (tiles - 1) / 2.0
	const squares = tiles * tiles * (tiles*tiles - 1) / 12.0 // of each coordinate
	var levels [tiles][tiles]float64
	var mean, slopeX, slopeY float64
	for row := range tiles {
		for col := range tiles {
			if counts[row][col] < minTileGreen {
				return 0, ErrFewPixels
			}
			level := sums[row][col] / counts[row][col]
			levels[row][col] = level
			mean += level / (tiles * tiles)
			slopeX += (float64(col) - middle) * level / squares
			slopeY += (float64(row) - middle) * level / squares
		}
	}
	worst := 0.0
	for row := range tiles {
		for col := range tiles {
			level := levels[row][col]
			plane := mean + slopeX*(float64(col)-middle) + slopeY*(float64(row)-middle)
			if !(level > 0 && plane > 0) {
				return 0, ErrNotAbove0
			}
			worst = max(worst, math.Abs(math.Log2(level/plane)))
		}
	}
	return worst, nil
}
