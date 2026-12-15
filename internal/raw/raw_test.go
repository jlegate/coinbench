package raw

import (
	"bytes"
	"encoding/binary"
	"image"
	"image/jpeg"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jlegate/coinbench/internal/raw/rawtest"
)

var photo = rawtest.Photo{
	Width:      64,
	Height:     48,
	Background: [3]float64{0.30, 0.40, 0.35},
	Coin:       [3]float64{0.10, 0.08, 0.05},
	Clipped:    true,
}

func mustDecode(t *testing.T, data []byte) *Image {
	t.Helper()
	m, err := Decode(data)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.Close)
	return m
}

// wantError checks that data doesn't decode, and that the error is from LibRaw
// or Decode() and says want.
func wantError(t *testing.T, data []byte, want string) {
	t.Helper()
	m, err := Decode(data)
	if m != nil {
		m.Close()
		t.Error("got an Image")
	}
	if err == nil {
		t.Fatalf("got no error, want %q", want)
	}
	if !strings.HasPrefix(err.Error(), "raw: ") || !strings.Contains(err.Error(), want) {
		t.Errorf("got %q, want raw: and %q", err, want)
	}
}

func TestDecodePixels(t *testing.T) {
	rotated := photo
	rotated.Rotated = true
	tests := []struct {
		name  string
		photo rawtest.Photo
		flip  int // LibRaw's name for the orientation
	}{
		{"upright", photo, 0},
		{"rotated", rotated, 6},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mustDecode(t, tt.photo.DNG())
			if got := int(m.lr.sizes.flip); got != tt.flip {
				t.Errorf("flip is %d, want %d", got, tt.flip)
			}
			if m.width != 64 || m.height != 48 {
				t.Fatalf("got %d by %d, want 64 by 48", m.width, m.height)
			}
			rggb := [2][2]int{
				{0, 1},
				{3, 2},
			}
			for y := range m.height {
				for x := range m.width {
					if got, want := m.value(x, y), int(tt.photo.Raw(x, y)); got != want {
						t.Fatalf("value(%d, %d) = %d, want %d", x, y, got, want)
					}
					if got, want := m.color(x, y), rggb[y%2][x%2]; got != want {
						t.Fatalf("color(%d, %d) = %d, want %d", x, y, got, want)
					}
				}
			}
		})
	}
}

func TestDecodeLevels(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	if m.white != 13584 {
		t.Errorf("white is %d, want 13584", m.white)
	}
	if want := [4]int{2048, 2048, 2048, 2048}; m.blacks != want {
		t.Errorf("blacks are %v, want %v", m.blacks, want)
	}
}

// dngWith returns the DNG with the start of one tag's value replaced.
func dngWith(t *testing.T, id uint16, value ...byte) []byte {
	t.Helper()
	d := photo.DNG()
	copy(tag(t, d, id)[8:], value)
	return d
}

// blackPattern returns the DNG with black levels that repeat every 2 by 2 pixels.
func blackPattern(t *testing.T) []byte {
	t.Helper()
	d := photo.DNG()
	// BlackLevelRepeatDim in place of the camera's name, which LibRaw doesn't need.
	entry := tag(t, d, 50708)
	binary.LittleEndian.PutUint16(entry, 50713)
	binary.LittleEndian.PutUint16(entry[2:], 3) // 16 bit numbers
	binary.LittleEndian.PutUint32(entry[4:], 2)
	copy(entry[8:], []byte{2, 0, 2, 0})
	return d
}

// tag returns the part of the DNG that starts with the entry of a tag.
func tag(t *testing.T, d []byte, id uint16) []byte {
	t.Helper()
	count := int(binary.LittleEndian.Uint16(d[8:]))
	for i := range count {
		entry := d[10+12*i:]
		if binary.LittleEndian.Uint16(entry) == id {
			return entry
		}
	}
	t.Fatalf("the DNG has no tag %d", id)
	return nil
}

func TestDecodeErrors(t *testing.T) {
	var frame bytes.Buffer
	if err := jpeg.Encode(&frame, image.NewGray(image.Rect(0, 0, 64, 48)), nil); err != nil {
		t.Fatal(err)
	}
	dng := photo.DNG()
	scrambled := photo.DNG()
	for i := 8; i < 300; i++ {
		scrambled[i] ^= 0x5a
	}
	tests := []struct {
		name string
		data []byte
		want string
	}{
		{"empty", []byte{}, "empty"},
		{"text", bytes.Repeat([]byte("not a photo\n"), 125), "not RAW"},
		{"JPEG", frame.Bytes(), "not RAW"},
		{"scrambled tags", scrambled, "not RAW"},
		{"cut in half", dng[:len(dng)/2], "Input/output error"},
		{"cut to 100 bytes", dng[:100], "Input/output error"},
		{"one column short", dngWith(t, 256, 67), "Corrupted data"},
		{"one row short", dngWith(t, 257, 49), "Corrupted data"},
		{"no color filter", dngWith(t, 262, 0x4c, 0x88), "Bayer"}, // LinearRaw
		{"6 by 6 filter", dngWith(t, 33421, 6, 0, 6, 0), "Bayer"},
		{"four colors", dngWith(t, 33422, 0, 1, 3, 2), "Bayer"},
		{"white at the black level", dngWith(t, 50717, 0, 8), "white level"}, // 2048
		{"black level pattern", blackPattern(t), "black levels in a pattern"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			wantError(t, tt.data, tt.want)
		})
	}
}

// Any bytes are valid uncompressed pixels, so this marks the DNG as lossless
// JPEG. The first value in the stream is too big for the 14 bits in its header.
func TestDecodeDamagedPixels(t *testing.T) {
	d := dngWith(t, 259, 7)
	pixels := d[len(d)-2*68*50:]
	for i := range pixels {
		pixels[i] = 0x7f
	}
	copy(pixels, []byte{
		0xff, 0xd8, // start
		0xff, 0xc4, 0, 20, 0, // one Huffman code, one bit long, for a 14 bit value
		1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0,
		14,
		0xff, 0xc3, 0, 11, 14, 0, 50, 0, 68, 1, 1, 0x11, 0, // 14 bits, 50 rows, 68 columns
		0xff, 0xda, 0, 8, 1, 1, 0, 1, 0, 0, // the values follow
	})
	wantError(t, d, "Corrupted data")
}

func TestWhiteBalance(t *testing.T) {
	with := func(red, green, blue float64) []byte {
		p := photo
		p.WhiteBalance = [3]float64{red, green, blue}
		return p.DNG()
	}
	// The first number of AsShotNeutral, red's, becomes 0.
	zero := photo.DNG()
	at := binary.LittleEndian.Uint32(tag(t, zero, 50728)[8:])
	clear(zero[at:][:4])
	// A tag that LibRaw doesn't know, in its place.
	missing := photo.DNG()
	binary.LittleEndian.PutUint16(tag(t, missing, 50728), 50729)

	tests := []struct {
		name      string
		data      []byte
		red, blue float64
		ok        bool
	}{
		{"red 2, blue 1.5", with(2, 1, 1.5), 2, 1.5, true},
		{"green is not 1", with(4, 2, 3), 2, 1.5, true},
		{"neutral", photo.DNG(), 1, 1, true},
		{"no white balance", missing, 0, 0, false},
		{"a zero", zero, 0, 0, false},
		{"red is too large", with(101, 1, 1), 0, 0, false},
		{"red is too small", with(0.5, 100, 100), 0, 0, false},
		{"blue is too large", with(1, 1, 101), 0, 0, false},
		{"blue is too small", with(100, 100, 0.5), 0, 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := mustDecode(t, tt.data)
			t.Logf("LibRaw has %v", m.balance)
			red, blue, ok := m.WhiteBalance()
			if math.Abs(red-tt.red) > 0.001 || math.Abs(blue-tt.blue) > 0.001 || ok != tt.ok {
				t.Errorf("got %v, %v, %v, want %v, %v, %v", red, blue, ok, tt.red, tt.blue, tt.ok)
			}
		})
	}
}

// LibRaw reports a missing white balance as 0, 1, 0. Nothing says that it can't
// report these.
func TestWhiteBalanceBadValues(t *testing.T) {
	for _, balance := range [][3]float64{
		{1, 0, 1},
		{0, 0, 0},
		{-2, -1, -1.5},
		{-2, 1, 1.5},
		{math.NaN(), 1, 1},
		{1, math.NaN(), 1},
		{1, 1, math.NaN()},
		{math.Inf(1), 1, 1},
		{1, math.Inf(1), 1},
		{1, 1, math.Inf(1)},
	} {
		m := Image{balance: balance}
		if red, blue, ok := m.WhiteBalance(); red != 0 || blue != 0 || ok {
			t.Errorf("%v: got %v, %v, %v, want 0, 0, false", balance, red, blue, ok)
		}
	}
}

// TestRealPhotoWhiteBalance needs a photo from a real camera in COINBENCH_CR2. It
// logs the white balance, to compare with what exiftool says.
func TestRealPhotoWhiteBalance(t *testing.T) {
	files := filepath.SplitList(os.Getenv("COINBENCH_CR2"))
	if len(files) == 0 {
		t.Skip("COINBENCH_CR2 is not set")
	}
	for _, file := range files {
		d, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		m := mustDecode(t, d)
		red, blue, ok := m.WhiteBalance()
		t.Logf("%s: red %.6f, blue %.6f, from %v", filepath.Base(file), red, blue, m.balance)
		if !ok {
			t.Errorf("%s has no white balance", file)
		}
	}
}

func TestCloseTwice(t *testing.T) {
	m := mustDecode(t, photo.DNG())
	m.Close()
	if m.pix != nil {
		t.Error("pix still points to freed memory")
	}
	m.Close()
}

// TestDecodeDamagedCR2 needs a real RAW file. COINBENCH_CR2 is a list of them,
// separated by colons, and this takes the first.
func TestDecodeDamagedCR2(t *testing.T) {
	files := filepath.SplitList(os.Getenv("COINBENCH_CR2"))
	if len(files) == 0 {
		t.Skip("COINBENCH_CR2 is not set")
	}
	d, err := os.ReadFile(files[0])
	if err != nil {
		t.Fatal(err)
	}
	mustDecode(t, d)

	clear(d[len(d)/2:][:4096])
	wantError(t, d, "Corrupted data")
}
