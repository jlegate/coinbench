package sharpness

import (
	"bytes"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"math"
	"strings"
	"testing"
	"testing/synctest"

	"github.com/jlegate/coinbench/internal/camera"
)

// grey returns a w by h picture, all 0 but for the pixels in set.
func grey(w, h int, set map[image.Point]uint8) *image.Gray {
	img := image.NewGray(image.Rect(0, 0, w, h))
	for p, v := range set {
		img.SetGray(p.X, p.Y, color.Gray{Y: v})
	}
	return img
}

func encode(t *testing.T, img image.Image) []byte {
	t.Helper()
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// detail returns a w by h picture with fine detail up to every edge, in color
// or in grey.
func detail(w, h int, inColor bool) image.Image {
	shade := func(x, y, seed int) uint8 {
		return uint8((x*37 + y*91 + x*y*13 + seed) % 256)
	}
	if !inColor {
		img := image.NewGray(image.Rect(0, 0, w, h))
		for y := range h {
			for x := range w {
				img.SetGray(x, y, color.Gray{Y: shade(x, y, 0)})
			}
		}
		return img
	}
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := range h {
		for x := range w {
			img.SetRGBA(x, y, color.RGBA{
				R: shade(x, y, 0),
				G: shade(y, x, 50),
				B: shade(x+y, x, 100),
				A: 255,
			})
		}
	}
	return img
}

// slow is the measure over r, written plainly, with each pixel read through
// At() of the decoded picture.
func slow(t *testing.T, frame []byte, r image.Rectangle) float64 {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		t.Fatal(err)
	}
	at := func(x, y int) float64 {
		switch img := img.(type) {
		case *image.YCbCr:
			return float64(img.YCbCrAt(x, y).Y)
		case *image.Gray:
			return float64(img.GrayAt(x, y).Y)
		}
		return float64(color.GrayModel.Convert(img.At(x, y)).(color.Gray).Y)
	}
	var sum float64
	n := 0
	for y := r.Min.Y + 1; y < r.Max.Y-1; y++ {
		for x := r.Min.X + 1; x < r.Max.X-1; x++ {
			d := 4*at(x, y) - at(x-1, y) - at(x+1, y) - at(x, y-1) - at(x, y+1)
			sum += d * d
			n++
		}
	}
	return sum / float64(n)
}

func score(t *testing.T, frame []byte) float64 {
	t.Helper()
	got, err := Score(frame)
	if err != nil {
		t.Fatalf("Score: %v", err)
	}
	return got
}

func scorePart(t *testing.T, frame []byte, part Part) float64 {
	t.Helper()
	got, err := ScorePart(frame, part)
	if err != nil {
		t.Fatalf("ScorePart(%v): %v", part, err)
	}
	return got
}

func TestMeasure(t *testing.T) {
	for _, tt := range []struct {
		name string
		img  *image.Gray
		want float64
	}{
		{"3x3 with the middle at 10", grey(3, 3, map[image.Point]uint8{{1, 1}: 10}), 1600},
		{"3x3 with the middle at 20", grey(3, 3, map[image.Point]uint8{{1, 1}: 20}), 6400},
		{"4x4 with an edge pixel at 10", grey(4, 4, map[image.Point]uint8{{0, 1}: 10}), 25},
		{"4x4 with a corner at 10", grey(4, 4, map[image.Point]uint8{{0, 0}: 10}), 0},
	} {
		if got := measure(tt.img.Pix, tt.img.Stride, tt.img.Rect); got != tt.want {
			t.Errorf("%s: got %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestMeasurePart(t *testing.T) {
	img := grey(8, 8, map[image.Point]uint8{{5, 5}: 10})
	for _, tt := range []struct {
		name string
		at   image.Point
		want float64
	}{
		{"the pixel in the middle", image.Pt(4, 4), 1600},
		{"the pixel on the left edge", image.Pt(5, 4), 100},
		{"the pixel just outside", image.Pt(2, 4), 0},
		{"the pixel far outside", image.Pt(0, 0), 0},
	} {
		r := image.Rectangle{Min: tt.at, Max: tt.at.Add(image.Pt(3, 3))}
		if got := measure(img.Pix, img.Stride, r); got != tt.want {
			t.Errorf("%s, %v: got %v, want %v", tt.name, r, got, tt.want)
		}
	}
}

func TestColorIsTheYPlane(t *testing.T) {
	frame := encode(t, detail(64, 48, true))
	img, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		t.Fatal(err)
	}
	ycbcr, ok := img.(*image.YCbCr)
	if !ok {
		t.Fatalf("the frame decodes to a %T", img)
	}
	want := measure(ycbcr.Y, ycbcr.YStride, ycbcr.Rect)
	if got := score(t, frame); got != want {
		t.Errorf("got %v, want the Y plane's %v", got, want)
	}
}

// A frame's rows can be longer than it is wide.
func TestPaddedRows(t *testing.T) {
	for _, inColor := range []bool{true, false} {
		frame := encode(t, detail(50, 37, inColor))
		img, _ := jpeg.Decode(bytes.NewReader(frame))
		stride := 0
		switch img := img.(type) {
		case *image.YCbCr:
			stride = img.YStride
		case *image.Gray:
			stride = img.Stride
		}
		if stride <= 50 {
			t.Fatalf("color %v: the stride is %d, so the test shows nothing", inColor, stride)
		}
		if got, want := score(t, frame), slow(t, frame, image.Rect(0, 0, 50, 37)); got != want {
			t.Errorf("color %v: got %v, want %v", inColor, got, want)
		}
	}
}

// Some JPEGs decode to neither Y, Cb, Cr nor grey. An Adobe marker that says
// the colors are RGB makes one.
func TestOtherKindsAreDrawnToGrey(t *testing.T) {
	plain := encode(t, detail(50, 37, true))
	adobe := []byte{0xff, 0xee, 0, 14, 'A', 'd', 'o', 'b', 'e', 0, 100, 0, 0, 0, 0, 0}
	frame := append(append(plain[:2:2], adobe...), plain[2:]...)
	img, err := jpeg.Decode(bytes.NewReader(frame))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := img.(*image.RGBA); !ok {
		t.Fatalf("the frame decodes to a %T, want *image.RGBA", img)
	}
	if got, want := score(t, frame), slow(t, frame, image.Rect(0, 0, 50, 37)); got != want {
		t.Errorf("got %v, want %v", got, want)
	}
}

func TestPartInPixels(t *testing.T) {
	for _, inColor := range []bool{true, false} {
		frame := encode(t, detail(50, 37, inColor))
		for _, tt := range []struct {
			part Part
			want image.Rectangle
		}{
			// 12.5 to 37.5 across, 9.25 to 27.75 down
			{Part{0.25, 0.25, 0.5, 0.5}, image.Rect(13, 9, 38, 28)},
			{Part{0.5, 0.5, 0.5, 0.5}, image.Rect(25, 19, 50, 37)},
			{Part{0, 0, 0.33, 0.33}, image.Rect(0, 0, 17, 12)},
			{Part{0.1, 0.4, 0.6, 0.5}, image.Rect(5, 15, 35, 33)},
		} {
			if got, want := scorePart(t, frame, tt.part), slow(t, frame, tt.want); got != want {
				t.Errorf("color %v, %v: got %v, want %v of %v", inColor, tt.part, got, want, tt.want)
			}
		}
	}
}

func TestWholeFrameAsAPart(t *testing.T) {
	for _, inColor := range []bool{true, false} {
		frame := encode(t, detail(50, 37, inColor))
		if got, want := scorePart(t, frame, Part{0, 0, 1, 1}), score(t, frame); got != want {
			t.Errorf("color %v: got %v, want Score()'s %v", inColor, got, want)
		}
	}
}

func TestPartFollowsTheDetail(t *testing.T) {
	for _, tt := range []struct {
		name        string
		sharp, flat Part
	}{
		{"detail on the right", Part{0.5, 0, 0.5, 1}, Part{0, 0, 0.5, 1}},
		{"detail at the bottom", Part{0, 0.5, 1, 0.5}, Part{0, 0, 1, 0.5}},
	} {
		img := detail(64, 64, false).(*image.Gray)
		// Flatten the half that has no detail.
		r := tt.flat.pixels(img.Rect.Size())
		for y := r.Min.Y; y < r.Max.Y; y++ {
			for x := r.Min.X; x < r.Max.X; x++ {
				img.SetGray(x, y, color.Gray{Y: 100})
			}
		}
		frame := encode(t, img)
		whole := score(t, frame)
		sharp := scorePart(t, frame, tt.sharp)
		flat := scorePart(t, frame, tt.flat)
		if sharp <= whole {
			t.Errorf("%s: the detailed half scores %v, not above the whole frame's %v", tt.name, sharp, whole)
		}
		if flat >= sharp/100 {
			t.Errorf("%s: the flat half scores %v, not under a hundredth of %v", tt.name, flat, sharp)
		}
	}
}

func TestBadParts(t *testing.T) {
	frame := encode(t, detail(50, 37, false))
	nan, inf := math.NaN(), math.Inf(1)
	bad := []Part{
		{-0.1, 0, 0.5, 0.5},
		{0, -0.1, 0.5, 0.5},
		{0, 0, 0, 0.5},
		{0, 0, 0.5, 0},
		{0, 0, -0.5, 0.5},
		{0.6, 0, 0.5, 0.5},
		{0, 0.6, 0.5, 0.5},
		{0.5, 0, 0.50001, 1}, // past the slack
		{0, 0, 0.04, 0.5},    // 2 pixels wide
		{0, 0, 0.5, 0.06},    // 2 pixels high
	}
	for _, v := range []float64{nan, inf, -inf} {
		bad = append(bad,
			Part{v, 0, 0.5, 0.5},
			Part{0, v, 0.5, 0.5},
			Part{0, 0, v, 0.5},
			Part{0, 0, 0.5, v},
		)
	}
	for _, part := range bad {
		got, err := ScorePart(frame, part)
		if !errors.Is(err, ErrPart) || got != 0 {
			t.Errorf("%v: got %v, %v, want 0 and ErrPart", part, got, err)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "bad part: ") {
			t.Errorf("%v: the error %q does not start with bad part", part, err)
		}
	}

	// The part is checked before the frame.
	for _, part := range []Part{
		{0.6, 0, 0.5, 0.5},
		{nan, 0, 0.5, 0.5},
		{0, nan, 0.5, 0.5},
		{0, 0, nan, 0.5},
		{0, 0, 0.5, nan},
	} {
		if _, err := ScorePart([]byte("junk"), part); !errors.Is(err, ErrPart) {
			t.Errorf("junk with %v: got %v, want ErrPart", part, err)
		}
	}

	// Sums of shares can land a hair over 1.
	if _, err := ScorePart(frame, Part{0.5, 0, 0.5000000001, 1}); err != nil {
		t.Errorf("a part a hair past the edge: %v", err)
	}

	// A small frame is not the part's fault.
	small := encode(t, grey(2, 2, nil))
	if _, err := ScorePart(small, Part{0, 0, 1, 1}); err == nil || errors.Is(err, ErrPart) {
		t.Errorf("a 2x2 frame: got %v, want an error that is not ErrPart", err)
	}
}

// box returns img blurred by a 3x3 mean, times over.
func box(img *image.Gray, times int) *image.Gray {
	for range times {
		out := image.NewGray(img.Rect)
		size := img.Rect.Size()
		for y := range size.Y {
			for x := range size.X {
				sum, n := 0, 0
				for dy := -1; dy <= 1; dy++ {
					for dx := -1; dx <= 1; dx++ {
						if p := image.Pt(x+dx, y+dy); p.In(img.Rect) {
							sum += int(img.GrayAt(p.X, p.Y).Y)
							n++
						}
					}
				}
				out.SetGray(x, y, color.Gray{Y: uint8(sum / n)})
			}
		}
		img = out
	}
	return img
}

func TestBlurredScoresLower(t *testing.T) {
	sharp := detail(64, 48, false).(*image.Gray)
	for _, inColor := range []bool{true, false} {
		last := math.Inf(1)
		for blur := range 3 {
			var img image.Image = box(sharp, blur)
			if inColor {
				rgba := image.NewRGBA(sharp.Rect)
				for i, v := range img.(*image.Gray).Pix {
					copy(rgba.Pix[4*i:], []uint8{v, v / 2, 255 - v, 255})
				}
				img = rgba
			}
			got := score(t, encode(t, img))
			if got >= last {
				t.Errorf("color %v: blurred %d times scores %v, not below %v", inColor, blur, got, last)
			}
			last = got
		}
	}
}

// The fake's frames go down in score with each blur level, despite the bar
// that crosses them.
func TestFakeFrames(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := camera.NewFake()
		defer f.Close()
		frame := func() []byte {
			data, err := f.LiveViewFrame()
			if err != nil {
				t.Fatal(err)
			}
			return data
		}
		frame()
		for _, zoom := range []float64{1, 5} {
			if err := f.SetMagnification(zoom, 0.5, 0.5); err != nil {
				t.Fatal(err)
			}
			lastLow := math.Inf(1)
			for _, blur := range []int{0, 2, 4} {
				f.Defocus(blur)
				low, high := math.Inf(1), 0.0
				for range 16 {
					got := score(t, frame())
					low, high = min(low, got), max(high, got)
				}
				t.Logf("%vx, blur %d: %.2f to %.2f", zoom, blur, low, high)
				if low <= 0 {
					t.Errorf("%vx, blur %d: a frame scores %v", zoom, blur, low)
				}
				if high >= lastLow {
					t.Errorf("%vx, blur %d: the highest score %v is not below the last level's lowest %v", zoom, blur, high, lastLow)
				}
				lastLow = low
			}
		}
	})
}

func TestBlankFrames(t *testing.T) {
	for _, c := range []color.Color{color.Gray{Y: 128}, color.Black, color.White, color.RGBA{200, 30, 90, 255}} {
		img := image.NewRGBA(image.Rect(0, 0, 50, 37))
		gray := image.NewGray(img.Rect)
		for y := range 37 {
			for x := range 50 {
				img.Set(x, y, c)
				gray.Set(x, y, c)
			}
		}
		for _, frame := range [][]byte{encode(t, img), encode(t, gray)} {
			if got, err := Score(frame); got != 0 || err != nil {
				t.Errorf("all %v: got %v, %v, want 0", c, got, err)
			}
		}
	}
}

func TestBrokenFrames(t *testing.T) {
	good := encode(t, detail(64, 48, true))
	damaged := bytes.Clone(good)
	damaged[0], damaged[1] = 0, 0
	for _, tt := range []struct {
		name  string
		frame []byte
	}{
		{"nil", nil},
		{"no bytes", []byte{}},
		{"text", []byte("not a frame")},
		{"half a frame", good[:len(good)/2]},
		{"damaged first bytes", damaged},
	} {
		got, err := Score(tt.frame)
		if err == nil || errors.Is(err, ErrPart) || got != 0 {
			t.Errorf("%s: got %v, %v, want 0 and an error", tt.name, got, err)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "sharpness: decode: ") {
			t.Errorf("%s: the error %q does not start with sharpness: decode", tt.name, err)
		}
	}
}

func TestTooSmall(t *testing.T) {
	for _, size := range []image.Point{{1, 1}, {2, 2}, {2, 50}, {50, 2}} {
		got, err := Score(encode(t, grey(size.X, size.Y, nil)))
		if err == nil || errors.Is(err, ErrPart) || got != 0 {
			t.Errorf("%v: got %v, %v, want 0 and an error", size, got, err)
		}
		if err != nil && !strings.HasPrefix(err.Error(), "sharpness: the frame is ") {
			t.Errorf("%v: the error %q does not start with sharpness: the frame is", size, err)
		}
	}
	got, err := Score(encode(t, grey(3, 3, map[image.Point]uint8{{1, 1}: 200})))
	if err != nil || got <= 0 {
		t.Errorf("3x3: got %v, %v, want a number", got, err)
	}
}

func TestTheFrameIsLeftAlone(t *testing.T) {
	frame := encode(t, detail(64, 48, true))
	want := bytes.Clone(frame)
	first := score(t, frame)
	if !bytes.Equal(frame, want) {
		t.Error("Score() changed the frame")
	}
	if second := score(t, frame); second != first {
		t.Errorf("the same frame scored %v, then %v", first, second)
	}
}

// One frame as the T3i sends it at 5x.
func BenchmarkScore(b *testing.B) {
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, detail(1024, 680, true), nil); err != nil {
		b.Fatal(err)
	}
	for b.Loop() {
		if _, err := Score(buf.Bytes()); err != nil {
			b.Fatal(err)
		}
	}
}
