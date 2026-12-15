// Package sharpness scores how sharp a JPEG frame is. Higher is sharper. A
// score only compares with others of the same view of the same scene.
package sharpness

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/draw"
	"image/jpeg"
	"math"
)

// ErrPart is wrapped by the errors for a part that can't be scored.
var ErrPart = errors.New("bad part")

// Part is a rectangle of a frame, in shares of its width and height. X and Y
// are the top left corner.
type Part struct {
	X float64
	Y float64
	W float64
	H float64
}

var whole = Part{
	X: 0,
	Y: 0,
	W: 1,
	H: 1,
}

// Score scores the whole frame. A blank frame scores 0.
func Score(frame []byte) (float64, error) {
	return ScorePart(frame, whole)
}

// ScorePart scores only part of the frame. A part that is outside the frame
// or under 3 pixels wide or high returns an error that wraps ErrPart. A frame
// that does not decode, or is under 3 pixels wide or high, returns an error
// that does not.
func ScorePart(frame []byte, part Part) (float64, error) {
	if err := part.check(); err != nil {
		return 0, err
	}
	pix, stride, size, err := decode(frame)
	if err != nil {
		return 0, err
	}
	if size.X < 3 || size.Y < 3 {
		return 0, fmt.Errorf("sharpness: the frame is %dx%d pixels, under 3 wide or high", size.X, size.Y)
	}
	r := part.pixels(size)
	if r.Dx() < 3 || r.Dy() < 3 {
		return 0, fmt.Errorf("%w: %dx%d pixels, under 3", ErrPart, r.Dx(), r.Dy())
	}
	return measure(pix, stride, r), nil
}

func (p Part) check() error {
	// Shares that should add up to 1 can end a little above it.
	const end = 1 + 1e-9
	inside := p.X >= 0 && p.Y >= 0 && p.W > 0 && p.H > 0 && p.X+p.W <= end && p.Y+p.H <= end
	if !inside { // also when one is NaN
		return fmt.Errorf("%w: x %v, y %v, w %v, h %v is empty or outside the frame", ErrPart, p.X, p.Y, p.W, p.H)
	}
	return nil
}

// pixels returns the part's rectangle in a frame of size, with each edge at
// the nearest pixel.
func (p Part) pixels(size image.Point) image.Rectangle {
	edge := func(share float64, length int) int {
		return min(int(math.Floor(share*float64(length)+0.5)), length)
	}
	return image.Rect(
		edge(p.X, size.X),
		edge(p.Y, size.Y),
		edge(p.X+p.W, size.X),
		edge(p.Y+p.H, size.Y),
	)
}

// decode returns the frame's grey pixels, with pix[0] at its top left corner.
// A row can be longer than the frame is wide, so rows are stride apart.
func decode(frame []byte) (pix []uint8, stride int, size image.Point, err error) {
	img, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		return nil, 0, image.Point{}, fmt.Errorf("sharpness: decode: %w", err)
	}
	size = img.Bounds().Size()
	switch img := img.(type) {
	case *image.YCbCr:
		return img.Y, img.YStride, size, nil
	case *image.Gray:
		return img.Pix, img.Stride, size, nil
	}
	grey := image.NewGray(img.Bounds())
	draw.Draw(grey, grey.Rect, img, img.Bounds().Min, draw.Src)
	return grey.Pix, grey.Stride, size, nil
}

// measure returns the mean square of 4 times each pixel minus its four
// neighbours, over the pixels of r that are not on its edge. r is at least
// 3x3, and its edge pixels only count as neighbours.
func measure(pix []uint8, stride int, r image.Rectangle) float64 {
	var sum int64
	for y := r.Min.Y + 1; y < r.Max.Y-1; y++ {
		for x := r.Min.X + 1; x < r.Max.X-1; x++ {
			i := y*stride + x
			d := 4*int64(pix[i]) - int64(pix[i-1]) - int64(pix[i+1]) - int64(pix[i-stride]) - int64(pix[i+stride])
			sum += d * d
		}
	}
	return float64(sum) / float64((r.Dx()-2)*(r.Dy()-2))
}
