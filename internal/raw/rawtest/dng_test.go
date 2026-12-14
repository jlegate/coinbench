package rawtest

import (
	"bytes"
	"encoding/binary"
	"testing"
)

var photo = Photo{
	Width:      64,
	Height:     48,
	Background: [3]float64{0.30, 0.40, 0.35},
	Coin:       [3]float64{0.10, 0.08, 0.05},
}

func TestRaw(t *testing.T) {
	clipped := photo
	clipped.Clipped = true
	tests := []struct {
		name  string
		photo Photo
		x, y  int
		want  uint16
	}{
		{"background red", photo, 10, 10, 5509},
		{"background green", photo, 11, 10, 6662},
		{"background second green", photo, 10, 11, 6662},
		{"background blue", photo, 11, 11, 6086},
		{"coin red", photo, 32, 24, 3202},
		{"coin green", photo, 33, 24, 2971},
		{"coin blue", photo, 33, 25, 2625},
		{"left edge of the coin", photo, 20, 24, 3202},
		{"left of the coin", photo, 19, 24, 6662},
		{"top edge of the coin", photo, 32, 12, 3202},
		{"above the coin", photo, 32, 11, 6662},
		{"corner, not clipped", photo, 0, 0, 5509},
		{"corner, clipped", clipped, 0, 0, White},
		{"end of the clipped square", clipped, 7, 7, White},
		{"right of the clipped square", clipped, 8, 7, 6662},
		{"below the clipped square", clipped, 7, 8, 6662},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.photo.Raw(tt.x, tt.y); got != tt.want {
				t.Errorf("Raw(%d, %d) = %d, want %d", tt.x, tt.y, got, tt.want)
			}
		})
	}
}

func TestDNGLayout(t *testing.T) {
	d := photo.DNG()
	if !bytes.HasPrefix(d, []byte("II*\x00")) {
		t.Fatalf("starts with % x, want a little endian TIFF header", d[:4])
	}

	ifd := int(binary.LittleEndian.Uint32(d[4:]))
	count := int(binary.LittleEndian.Uint16(d[ifd:]))
	var last uint16
	var offset uint32
	for i := range count {
		entry := d[ifd+2+12*i:]
		id := binary.LittleEndian.Uint16(entry)
		if id <= last {
			t.Errorf("tag %d comes after tag %d", id, last)
		}
		last = id
		if id == 273 { // StripOffsets
			offset = binary.LittleEndian.Uint32(entry[8:])
		}
	}
	if want := int(offset) + 2*(64+4)*(48+2); offset == 0 || len(d) != want {
		t.Fatalf("%d bytes with the pixels at %d, want %d", len(d), offset, want)
	}
	if got := binary.LittleEndian.Uint16(d[offset:]); got != Black {
		t.Errorf("the border starts with %d, want %d", got, Black)
	}
}
