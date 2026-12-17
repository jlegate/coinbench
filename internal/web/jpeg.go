package web

import (
	"fmt"

	"github.com/jlegate/coinbench/internal/calibrate"
	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/raw"
)

// Where the white balance of a plain JPEG comes from.
const (
	cameraBalance = "camera"
	noBalance     = "none" // the RAW file has none that can be used
)

// plainGain makes a plain JPEG 0.7 stop brighter, about as bright as the camera's
// own. It costs the detail in the brightest 0.7 stop.
const plainGain = 1.62

// madeJPEG is a JPEG and what it was made with.
type madeJPEG struct {
	data         []byte
	correction   *calibrate.Correction // nil for a plain JPEG
	whiteBalance string                // only for a plain JPEG
}

// makeJPEG makes a JPEG from a RAW file, corrected with p and adjust, in stops.
// Without p it is a plain one, and adjust is not used. On an error there is no
// data, but there can be a correction.
func makeJPEG(data []byte, p *profile.Profile, adjust float64) (madeJPEG, error) {
	image, err := raw.Decode(data)
	if err != nil {
		return madeJPEG{}, fmt.Errorf("the photo can't be read as a RAW file: %w", err)
	}
	defer image.Close()
	if p == nil {
		return plainJPEG(image)
	}

	m, err := image.Measure(raw.Region(p.SamplingRegion))
	if err != nil {
		return madeJPEG{}, err
	}
	c, err := calibrate.Correct(*p, calibrate.Measurement(m), adjust)
	if err != nil {
		return madeJPEG{}, err
	}
	jpeg, err := image.JPEG(c.Red, c.Blue, c.Gain)
	return madeJPEG{
		data:       jpeg,
		correction: &c,
	}, err
}

// plainJPEG uses the camera's white balance, or none, and plainGain.
func plainJPEG(image *raw.Image) (madeJPEG, error) {
	balance := cameraBalance
	red, blue, ok := image.WhiteBalance()
	if !ok {
		balance = noBalance
		red, blue = 1, 1
	}
	jpeg, err := image.JPEG(red, blue, plainGain)
	if err != nil {
		return madeJPEG{}, err
	}
	return madeJPEG{
		data:         jpeg,
		whiteBalance: balance,
	}, nil
}
