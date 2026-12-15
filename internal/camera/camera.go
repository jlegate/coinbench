// Package camera defines what coinbench needs from a camera, and a fake one.
package camera

import "errors"

var (
	ErrClosed   = errors.New("camera is closed")
	ErrNoCamera = errors.New("no camera found")
	ErrBusy     = errors.New("camera is in use by another program")
	// Drivers wrap ErrDisconnected when the camera is gone.
	ErrDisconnected = errors.New("camera disconnected")
	ErrNotManual    = errors.New("the mode dial is not on M")
	ErrNotOffered   = errors.New("the camera does not offer that value")
)

// Setting is one of the exposure settings.
type Setting string

const (
	ISO      Setting = "iso"
	Shutter  Setting = "shutter"
	Aperture Setting = "aperture"
)

// Camera is one connected camera. It is not safe for concurrent use.
type Camera interface {
	// Model returns ErrDisconnected once the camera is gone. It doesn't
	// talk to the camera.
	Model() (string, error)

	// LiveViewFrame returns the next live view frame as a JPEG. It turns
	// live view on if it is off. The caller owns the frame.
	LiveViewFrame() ([]byte, error)

	// StopLiveView turns live view off. It does nothing if it is off already.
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

	// Close turns live view off and releases the camera. Calls after it
	// return ErrClosed, but closing twice is safe.
	Close() error
}
