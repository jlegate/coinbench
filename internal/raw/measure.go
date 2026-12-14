package raw

import (
	"errors"
	"math"
)

// Part of the range from black to white. At ISO 100 some of the T3i's colors clip
// one count below the white level LibRaw reports. Other ISOs and cameras are not checked.
const clipMargin = 0.01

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
	if m.lr == nil {
		return Measurement{}, errors.New("raw: the image is closed")
	}
	// Fractions that should add up to 1 can end a little above it.
	const end = 1 + 1e-9
	inside := r.X >= 0 && r.Y >= 0 && r.W > 0 && r.H > 0 && r.X+r.W <= end && r.Y+r.H <= end
	if !inside { // also when one is NaN
		return Measurement{}, errors.New("raw: the region is empty or outside the frame")
	}
	width, height := float64(m.width), float64(m.height)
	x0, x1 := int(r.X*width), min(int(math.Ceil((r.X+r.W)*width)), m.width)
	y0, y1 := int(r.Y*height), min(int(math.Ceil((r.Y+r.H)*height)), m.height)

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
