package raw

/*
#include <libraw.h>
#include <omp.h>
#include <stdlib.h>

// The last five settings are LibRaw's defaults.
static libraw_processed_image_t *render(libraw_data_t *lr, float red, float blue, float bright, int *rc) {
	libraw_output_params_t *p = &lr->params;
	libraw_processed_image_t *out;

	p->user_mul[0] = red;
	p->user_mul[1] = 1;
	p->user_mul[2] = blue;
	p->user_mul[3] = 1;
	p->bright = bright;
	p->no_auto_bright = 1;
	p->adjust_maximum_thr = 0; // or the brightest pixel becomes the white level
	p->user_flip = 0;          // ignore the orientation tag
	p->gamm[0] = 1 / 2.4;      // the sRGB curve
	p->gamm[1] = 12.92;
	p->use_camera_wb = 0;
	p->use_auto_wb = 0;
	p->highlight = 0;    // clip to white
	p->output_color = 1; // sRGB
	p->output_bps = 8;

	*rc = libraw_dcraw_process(lr);
	// Or LibRaw's helper threads stay, with their memory, on every thread Go renders from.
	omp_pause_resource_all(omp_pause_hard);
	if (*rc != LIBRAW_SUCCESS)
		return NULL;
	out = libraw_dcraw_make_mem_image(lr, rc);
	libraw_free_image(lr); // 8 bytes for each pixel
	return out;
}
*/
import "C"

import (
	"bytes"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"unsafe"
)

const jpegQuality = 95

// JPEG renders the frame as an sRGB JPEG. It ignores the orientation tag. red and
// blue are white balance multipliers, and green's is 1. All three arguments have to
// be from 0.01 to 100.
//
// A linear value v comes out as gain * min(v * multiplier, limit), where limit is
// the smallest of red, blue and 1. So clipped pixels have no color, but a gain below
// 1 makes them grey.
//
// Decode again for each JPEG. LibRaw 0.20 ends the process after about 250 of one
// Image. When LibRaw fails, the Image is closed.
func (m *Image) JPEG(red, blue, gain float64) ([]byte, error) {
	img, err := m.render(red, blue, gain)
	if err != nil {
		return nil, err
	}
	defer freePixels(img)
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: jpegQuality}); err != nil {
		return nil, fmt.Errorf("raw: %w", err)
	}
	return buf.Bytes(), nil
}

// freePixels frees an image from render().
func freePixels(img *image.RGBA) {
	C.free(unsafe.Pointer(&img.Pix[0]))
}

// render returns an image with its pixels in C memory, where they don't wait for
// Go to collect them. Free it with freePixels().
func (m *Image) render(red, blue, gain float64) (*image.RGBA, error) {
	if m.lr == nil {
		return nil, errors.New("raw: the image is closed")
	}
	// Far outside this range LibRaw's integers overflow, without an error.
	for _, v := range []float64{red, blue, gain} {
		if !(v >= 0.01 && v <= 100) { // also when NaN
			return nil, fmt.Errorf("raw: red, blue and gain have to be from 0.01 to 100, got %v, %v and %v", red, blue, gain)
		}
	}
	// LibRaw divides the multipliers by the smallest one.
	bright := gain * min(red, blue, 1)

	var rc C.int
	out := C.render(m.lr, C.float(red), C.float(blue), C.float(bright), &rc)
	if out == nil {
		m.Close() // LibRaw may have freed the sensor values
		return nil, fmt.Errorf("raw: %s", C.GoString(C.libraw_strerror(rc)))
	}
	defer C.libraw_dcraw_clear_mem(out)
	if int(out.width) != m.width || int(out.height) != m.height || int(out.data_size) != 3*m.width*m.height {
		return nil, fmt.Errorf("raw: LibRaw rendered %d by %d pixels in %d bytes, want %d by %d",
			out.width, out.height, out.data_size, m.width, m.height)
	}

	rgb := unsafe.Slice((*byte)(&out.data[0]), out.data_size)
	size := 4 * m.width * m.height
	img := &image.RGBA{
		Pix:    unsafe.Slice((*byte)(C.malloc(C.size_t(size))), size),
		Stride: 4 * m.width,
		Rect:   image.Rect(0, 0, m.width, m.height),
	}
	for i := range m.width * m.height {
		copy(img.Pix[4*i:], rgb[3*i:3*i+3])
		img.Pix[4*i+3] = 255
	}
	return img, nil
}
