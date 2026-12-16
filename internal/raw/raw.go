// Package raw reads RAW files with LibRaw.
package raw

/*
#cgo pkg-config: libraw_r
#include <libraw.h>

// LibRaw 0.22 widened the offset.
#if LIBRAW_VERSION < LIBRAW_MAKE_VERSION(0, 22, 0)
typedef int data_offset;
#else
typedef INT64 data_offset;
#endif

static void on_data_error(void *bad, const char *file, data_offset offset) {
	*(int *)bad = 1;
}

// libraw_unpack() succeeds on damaged pixels and only tells the handler. It also
// succeeds when a damaged header puts the frame partly outside the sensor.
// Afterwards LibRaw no longer points to buf.
static int decode(libraw_data_t *lr, const void *buf, size_t size) {
	const libraw_image_sizes_t *s = &lr->sizes;
	int bad = 0;
	int rc;

	libraw_set_dataerror_handler(lr, on_data_error, &bad);
	rc = libraw_open_buffer(lr, (void *)buf, size);
	if (rc == LIBRAW_SUCCESS)
		rc = libraw_unpack(lr);
	libraw_recycle_datastream(lr);
	libraw_set_dataerror_handler(lr, NULL, NULL);
	if (rc != LIBRAW_SUCCESS)
		return rc;
	if (bad || s->left_margin + s->width > s->raw_pitch / 2 ||
	    s->top_margin + s->height > s->raw_height)
		return LIBRAW_DATA_ERROR;
	return LIBRAW_SUCCESS;
}
*/
import "C"

import (
	"errors"
	"fmt"
	"slices"
	"unsafe"
)

// Image is a decoded RAW file. Use it from one goroutine at a time.
type Image struct {
	lr *C.libraw_data_t // nil once closed

	// The frame. The sensor is larger, and its border is masked.
	width, height int
	left, top     int

	pix     []uint16 // the whole sensor, in LibRaw's memory
	stride  int
	filters uint32
	white   int
	blacks  [4]int // by color()

	// The camera's white balance as multipliers of red, green and blue. Only
	// their ratios mean something.
	balance [3]float64
}

// Decode reads a RAW file. LibRaw doesn't notice all damage, so a damaged file can
// give wrong values without an error. Close the Image when done.
func Decode(data []byte) (*Image, error) {
	if len(data) == 0 {
		return nil, errors.New("raw: the file is empty")
	}
	lr := C.libraw_init(0)
	if lr == nil {
		return nil, errors.New("raw: out of memory")
	}
	if rc := C.decode(lr, unsafe.Pointer(&data[0]), C.size_t(len(data))); rc != C.LIBRAW_SUCCESS {
		C.libraw_close(lr)
		return nil, fmt.Errorf("raw: %s", C.GoString(C.libraw_strerror(rc)))
	}
	// Small filters values stand for other layouts, or for none.
	pix := lr.rawdata.raw_image
	if pix == nil || lr.idata.colors != 3 || lr.idata.filters < 1000 {
		C.libraw_close(lr)
		return nil, errors.New("raw: the file has no red, green and blue Bayer data")
	}
	// Some DNG files have black levels that repeat in a pattern. LibRaw keeps
	// those apart from the ones read below.
	if lr.color.cblack[4] != 0 || lr.color.cblack[5] != 0 {
		C.libraw_close(lr)
		return nil, errors.New("raw: black levels in a pattern are not supported")
	}

	// Copied, because rendering changes the black and white levels in lr.
	m := &Image{
		lr:      lr,
		width:   int(lr.sizes.width),
		height:  int(lr.sizes.height),
		left:    int(lr.sizes.left_margin),
		top:     int(lr.sizes.top_margin),
		stride:  int(lr.sizes.raw_pitch) / 2,
		filters: uint32(lr.idata.filters),
		white:   int(lr.color.maximum),
	}
	m.pix = unsafe.Slice((*uint16)(pix), m.stride*int(lr.sizes.raw_height))
	for c := range m.blacks {
		m.blacks[c] = int(lr.color.black + lr.color.cblack[c])
	}
	for c := range m.balance {
		m.balance[c] = float64(lr.color.cam_mul[c])
	}
	if m.white <= slices.Max(m.blacks[:]) {
		m.Close()
		return nil, errors.New("raw: the white level is not above the black level")
	}
	return m, nil
}

// Close frees the image. Calling it again does nothing.
func (m *Image) Close() {
	if m.lr == nil {
		return
	}
	C.libraw_close(m.lr)
	m.lr = nil
	m.pix = nil
}

// WhiteBalance returns the white balance that the camera stored in the file, as
// multipliers for JPEG(). It is not ok if the file has none that JPEG() takes.
func (m *Image) WhiteBalance() (red, blue float64, ok bool) {
	green := m.balance[1]
	red, blue = m.balance[0]/green, m.balance[2]/green
	// Written so that NaN and infinity fail.
	if !(green > 0 && red >= 0.01 && red <= 100 && blue >= 0.01 && blue <= 100) {
		return 0, 0, false
	}
	return red, blue, true
}

// value returns the sensor value at x, y in the frame.
func (m *Image) value(x, y int) int {
	return int(m.pix[(y+m.top)*m.stride+x+m.left])
}

// color returns the color at x, y in the frame: 0 is red, 1 is green, 2 is blue
// and 3 is the second green.
func (m *Image) color(x, y int) int {
	return int(m.filters >> ((y<<1&14 | x&1) << 1) & 3)
}
