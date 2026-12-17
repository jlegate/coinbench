// Package rawtest generates small RAW files with known values.
package rawtest

import (
	"encoding/binary"
	"math"
)

const (
	Black = 2048  // the Canon T3i's black level
	White = 13584 // where LibRaw says the T3i clips
)

// The sensor is larger than the frame. These columns and rows are black.
const (
	borderLeft = 4
	borderTop  = 2
)

// Photo describes a generated RAW file. Levels go from 0, black, to 1, clipped.
type Photo struct {
	Width, Height int        // the frame, both even
	Background    [3]float64 // red, green, blue
	Coin          [3]float64 // a disc in the middle, half the height across
	Clipped       bool       // an 8 by 8 clipped square in the top left corner
	Rotated       bool       // tag the file as rotated 90 degrees
	Swapped       bool       // the camera's green is sRGB's blue, and its blue is green

	// Light multiplies the background's levels at x, y, in fractions of the
	// frame from 0 to 1. nil is 1 everywhere.
	Light func(x, y float64) float64

	// The camera's white balance as multipliers of red, green and blue, all above
	// 0. Empty means 1, 1, 1.
	WhiteBalance [3]float64
}

// Raw returns the sensor value at x, y in the frame. The pattern is RGGB.
func (p Photo) Raw(x, y int) uint16 {
	if p.Clipped && x < 8 && y < 8 {
		return White
	}
	levels := p.Background
	// Twice the distance from the middle, which lies between two pixels.
	dx, dy := 2*x+1-p.Width, 2*y+1-p.Height
	if dx*dx+dy*dy <= p.Height*p.Height/4 {
		levels = p.Coin
	} else if p.Light != nil {
		light := p.Light((float64(x)+0.5)/float64(p.Width), (float64(y)+0.5)/float64(p.Height))
		for i := range levels {
			levels[i] = min(levels[i]*light, 1)
		}
	}
	level := levels[x%2+y%2]
	return Black + uint16(math.Round(level*(White-Black)))
}

// TIFF field types.
const (
	typeByte      = 1
	typeASCII     = 2
	typeShort     = 3
	typeLong      = 4
	typeRational  = 5
	typeSRational = 10
)

// pixelOffset is where the pixels start. The tags need less than this.
const pixelOffset = 512

var le = binary.LittleEndian

// DNG returns the photo as an uncompressed DNG.
func (p Photo) DNG() []byte {
	width, height := p.Width+borderLeft, p.Height+borderTop
	size := 2 * width * height
	orientation := uint16(1)
	if p.Rotated {
		orientation = 6
	}

	// ColorMatrix1: XYZ to sRGB, so the camera's colors are sRGB.
	matrix := []int32{
		32406, 10000, -15372, 10000, -4986, 10000,
		-9689, 10000, 18758, 10000, 415, 10000,
		557, 10000, -2040, 10000, 10570, 10000,
	}
	if p.Swapped {
		for i := range 6 {
			matrix[6+i], matrix[12+i] = matrix[12+i], matrix[6+i]
		}
	}

	balance := p.WhiteBalance
	if balance == ([3]float64{}) {
		balance = [3]float64{1, 1, 1}
	}
	// What white looks like to the camera, so 1 / multiplier.
	var neutral []uint32
	for _, v := range balance {
		neutral = append(neutral, 10000, uint32(math.Round(v*10000)))
	}

	// TIFF wants the tags in rising order.
	tags := []struct {
		id, fieldType uint16
		count         uint32
		value         any
	}{
		{254, typeLong, 1, uint32(0)},                        // NewSubfileType: the main image
		{256, typeLong, 1, uint32(width)},                    // ImageWidth
		{257, typeLong, 1, uint32(height)},                   // ImageLength
		{258, typeShort, 1, uint16(16)},                      // BitsPerSample
		{259, typeShort, 1, uint16(1)},                       // Compression: none
		{262, typeShort, 1, uint16(32803)},                   // PhotometricInterpretation: CFA
		{271, typeASCII, 10, []byte("coinbench\x00")},        // Make
		{272, typeASCII, 5, []byte("test\x00")},              // Model
		{273, typeLong, 1, uint32(pixelOffset)},              // StripOffsets
		{274, typeShort, 1, orientation},                     // Orientation
		{277, typeShort, 1, uint16(1)},                       // SamplesPerPixel
		{278, typeLong, 1, uint32(height)},                   // RowsPerStrip
		{279, typeLong, 1, uint32(size)},                     // StripByteCounts
		{284, typeShort, 1, uint16(1)},                       // PlanarConfiguration
		{33421, typeShort, 2, []uint16{2, 2}},                // CFARepeatPatternDim
		{33422, typeByte, 4, []byte{0, 1, 1, 2}},             // CFAPattern: RGGB
		{50706, typeByte, 4, []byte{1, 4, 0, 0}},             // DNGVersion
		{50707, typeByte, 4, []byte{1, 1, 0, 0}},             // DNGBackwardVersion
		{50708, typeASCII, 15, []byte("coinbench test\x00")}, // UniqueCameraModel
		{50714, typeLong, 1, uint32(Black)},                  // BlackLevel
		{50717, typeLong, 1, uint32(White)},                  // WhiteLevel
		{50721, typeSRational, 9, matrix},
		{50728, typeRational, 3, neutral}, // AsShotNeutral
		{50778, typeShort, 1, uint16(21)}, // CalibrationIlluminant1: D65
		// ActiveArea: top, left, bottom, right
		{50829, typeLong, 4, []uint32{borderTop, borderLeft, uint32(height), uint32(width)}},
	}

	file := make([]byte, pixelOffset, pixelOffset+size)
	copy(file, "II*\x00")
	le.PutUint32(file[4:], 8)
	le.PutUint16(file[8:], uint16(len(tags)))
	entry := 10
	extra := entry + 12*len(tags) + 4 // for values over 4 bytes
	for _, t := range tags {
		le.PutUint16(file[entry:], t.id)
		le.PutUint16(file[entry+2:], t.fieldType)
		le.PutUint32(file[entry+4:], t.count)
		at := entry + 8
		if n := binary.Size(t.value); n > 4 {
			le.PutUint32(file[at:], uint32(extra))
			at = extra
			extra += n + n%2
		}
		if _, err := binary.Encode(file[at:], le, t.value); err != nil {
			panic(err)
		}
		entry += 12
	}

	for y := range height {
		for x := range width {
			v := uint16(Black)
			if x >= borderLeft && y >= borderTop {
				v = p.Raw(x-borderLeft, y-borderTop)
			}
			file = le.AppendUint16(file, v)
		}
	}
	return file
}
