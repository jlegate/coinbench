// Package camera defines what coinbench needs from a camera, and a fake one.
package camera

import "errors"

var (
	ErrClosed   = errors.New("camera is closed")
	ErrNoCamera = errors.New("no camera found")
	ErrBusy     = errors.New("camera is in use by another program")
	// Drivers wrap ErrDisconnected when the camera is gone.
	ErrDisconnected = errors.New("camera disconnected")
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

	// Close turns live view off and releases the camera. Calls after it
	// return ErrClosed, but closing twice is safe.
	Close() error
}
