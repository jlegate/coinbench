// Package camera defines what coinbench needs from a camera, and a fake one.
package camera

import (
	"errors"
	"fmt"
	"slices"
)

var (
	ErrClosed   = errors.New("camera is closed")
	ErrNoCamera = errors.New("no camera found")
	ErrBusy     = errors.New("camera is in use by another program")
	// Drivers wrap ErrDisconnected when the camera is gone.
	ErrDisconnected = errors.New("camera disconnected")
	// Drivers wrap ErrNotReady when the camera is still doing something else, so
	// the same call may work a moment later.
	ErrNotReady = errors.New("the camera is not ready")
	// StopLiveView() wraps ErrNotConfirmed when it should be called again.
	ErrNotConfirmed = errors.New("the camera did not report that live view is off")
	// StopLiveView() wraps ErrMaybeOn when calling it again would not help.
	ErrMaybeOn     = errors.New("live view may still be on")
	ErrNotManual   = errors.New("the mode dial is not on M")
	ErrNotOffered  = errors.New("the camera does not offer that value")
	ErrLiveViewOff = errors.New("live view is off")
)

// Setting is one of the exposure settings.
type Setting string

const (
	ISO      Setting = "iso"
	Shutter  Setting = "shutter"
	Aperture Setting = "aperture"
)

// Photo is one RAW photo, as the camera made it.
type Photo struct {
	Data []byte
	// Ext is the file's type in lower case, without the dot, such as cr2.
	Ext string
	// AF is whether the lens was on autofocus. The camera may then have
	// refocused before the photo.
	AF bool
}

// Camera is one connected camera. It is not safe for concurrent use.
type Camera interface {
	// Model returns ErrDisconnected once the camera is gone. It doesn't
	// talk to the camera.
	Model() (string, error)

	// LiveViewFrame returns the next live view frame as a JPEG. It turns
	// live view on if it is off. The caller owns the frame.
	LiveViewFrame() ([]byte, error)

	// StopLiveView turns live view off. It does nothing if it is off already.
	// It returns ErrNotConfirmed if the camera accepted that but didn't report
	// that it is off, but only a few times in a row. Then it is left to Close().
	// So is a camera that accepted it and then doesn't answer, with ErrMaybeOn.
	StopLiveView() error

	// Setting returns the value of s and the values to choose from, under the
	// camera's names, such as 10.3, 0.5 and 1/60. The ISO's choices go from
	// low to high, the shutter's from slow to fast and the aperture's from
	// the lowest f-number to the highest. Bulb, automatic ISO and the like
	// are not among the choices, so the value itself can be missing from
	// them. With the mode dial off M it returns ErrNotManual.
	Setting(s Setting) (value string, choices []string, err error)

	// SetSetting changes s to one of its choices. For any other value it
	// returns ErrNotOffered. Like Setting() it returns ErrNotManual with the
	// mode dial off M.
	SetSetting(s Setting, value string) error

	// MagnificationChoices returns how far live view can zoom in. It starts
	// with 1, the whole frame, and that is all on a camera that coinbench
	// can't magnify. It doesn't talk to the camera.
	MagnificationChoices() []float64

	// SetMagnification makes live view show a part of the frame, or all of it
	// at zoom 1. The part has x, y in its middle, in fractions of the frame
	// from the top left corner. Near an edge it is moved to stay inside the
	// frame. For any other zoom, and for a place outside the frame, it returns
	// ErrNotOffered. With live view off it returns ErrLiveViewOff, except at
	// zoom 1. At 1, x and y are not used.
	SetMagnification(zoom, x, y float64) error

	// Magnification returns what live view shows. That is WholeFrame again
	// whenever live view goes off. It doesn't talk to the camera.
	Magnification() (zoom float64, part Part)

	// TakePhoto takes a RAW photo and returns it from the camera's memory.
	// Nothing goes to the card. It takes as long as the shutter and the
	// transfer, and no frame comes meanwhile. Afterwards live view is on or
	// off as before, and is magnified again as before if that works. With
	// the mode dial off M it returns ErrNotManual. The caller owns the photo.
	TakePhoto() (Photo, error)

	// Close turns live view off and releases the camera. Calls after it
	// return ErrClosed, but closing twice is safe. An error can mean that live
	// view may still be on, and then says so. The camera is released either way.
	Close() error
}

// Part is a rectangle in fractions of the frame. X and Y are the top left corner.
type Part struct {
	X, Y, W, H float64
}

// WholeFrame is what live view shows at zoom 1.
var WholeFrame = Part{W: 1, H: 1}

// MagnifiedPart returns the part that SetMagnification() makes live view show,
// on a camera where zoom 5 shows a fifth of the frame each way, and so on. It
// also does the checks of SetMagnification().
func MagnifiedPart(choices []float64, zoom, x, y float64) (Part, error) {
	if !slices.Contains(choices, zoom) {
		return Part{}, fmt.Errorf("%w: magnification %v", ErrNotOffered, zoom)
	}
	if zoom == 1 {
		return WholeFrame, nil
	}
	if !(x >= 0 && x <= 1 && y >= 0 && y <= 1) { // also when NaN
		return Part{}, fmt.Errorf("%w: position %v,%v", ErrNotOffered, x, y)
	}
	size := 1 / zoom
	return Part{
		X: min(max(x-size/2, 0), 1-size),
		Y: min(max(y-size/2, 0), 1-size),
		W: size,
		H: size,
	}, nil
}
