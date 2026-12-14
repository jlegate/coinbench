// Package gphoto drives a camera over USB with libgphoto2.
//
// Calls into this package must not overlap, not even for different cameras.
package gphoto

/*
#cgo pkg-config: libgphoto2
#include <gphoto2/gphoto2.h>

// Only the port is set, so gp_camera_init() finds the model for it.
static int open_camera(Camera *cam, CameraList *found, int i) {
	GPPortInfoList *ports;
	GPPortInfo info;
	const char *path;
	int rc;

	if ((rc = gp_list_get_value(found, i, &path)) < GP_OK)
		return rc;
	if ((rc = gp_port_info_list_new(&ports)) < GP_OK)
		return rc;
	if ((rc = gp_port_info_list_load(ports)) >= GP_OK &&
	    (rc = gp_port_info_list_lookup_path(ports, path)) >= GP_OK &&
	    (rc = gp_port_info_list_get_info(ports, rc, &info)) >= GP_OK)
		rc = gp_camera_set_port_info(cam, info);
	gp_port_info_list_free(ports);
	return rc < GP_OK ? rc : gp_camera_init(cam, NULL);
}
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/jlegate/coinbench/internal/camera"
)

type driver struct {
	cam   *C.Camera // nil once closed
	model string
	port  string // of the camera that connect() chose, such as usb:001,011
}

// Open connects to the camera on USB. There has to be exactly one. If gvfs has
// mounted it, Open() unmounts it first.
func Open() (camera.Camera, error) {
	return openFreed(openOnce, func(port string) error {
		ctx, cancel := context.WithTimeout(context.Background(), gioTimeout)
		defer cancel()
		return unmount(ctx, port)
	})
}

// openFreed opens the camera. If it is busy, it calls free() with the camera's
// port and then tries once more.
func openFreed(open func() (camera.Camera, string, error), free func(port string) error) (camera.Camera, error) {
	cam, port, err := open()
	if !errors.Is(err, camera.ErrBusy) {
		return cam, err
	}
	if err := free(port); err != nil {
		return nil, fmt.Errorf("%w: %v", camera.ErrBusy, err)
	}
	cam, _, err = open()
	if err != nil {
		return nil, fmt.Errorf("after unmounting it from gvfs: %w", err)
	}
	return cam, nil
}

// openOnce also returns the port of the camera, if it found one.
func openOnce() (camera.Camera, string, error) {
	d, err := newDriver()
	if err != nil {
		return nil, "", err
	}
	if err := d.connect(); err != nil {
		_ = d.Close()
		return nil, d.port, err
	}
	return d, d.port, nil
}

func newDriver() (*driver, error) {
	var cam *C.Camera
	// When this fails, cam points to memory that is already freed.
	if err := gpError("set up libgphoto2", int(C.gp_camera_new(&cam))); err != nil {
		return nil, err
	}
	return &driver{cam: cam}, nil
}

func (d *driver) connect() error {
	const looking = "look for a camera"
	var list *C.CameraList
	if err := gpError(looking, int(C.gp_list_new(&list))); err != nil {
		return err
	}
	defer C.gp_list_free(list)

	count := int(C.gp_camera_autodetect(list, nil))
	if err := gpError(looking, count); err != nil {
		return err
	}
	found := make([]entry, count)
	for i := range found {
		var name, port *C.char
		if err := gpError(looking, int(C.gp_list_get_name(list, C.int(i), &name))); err != nil {
			return err
		}
		if err := gpError(looking, int(C.gp_list_get_value(list, C.int(i), &port))); err != nil {
			return err
		}
		found[i] = entry{
			name: C.GoString(name),
			port: C.GoString(port),
		}
	}

	i, err := choose(found)
	if err != nil {
		return err
	}
	d.port = found[i].port
	if err := gpError("open the camera", int(C.open_camera(d.cam, list, C.int(i)))); err != nil {
		return err
	}
	d.model = found[i].name
	return nil
}

func (d *driver) Model() (string, error) {
	if d.cam == nil {
		return "", camera.ErrClosed
	}
	return d.model, nil
}

func (d *driver) LiveViewFrame() ([]byte, error) {
	if d.cam == nil {
		return nil, camera.ErrClosed
	}
	return nil, errors.New("live view is not supported yet")
}

func (d *driver) StopLiveView() error {
	if d.cam == nil {
		return camera.ErrClosed
	}
	return nil
}

func (d *driver) Close() error {
	if d.cam == nil {
		return nil
	}
	rc := C.gp_camera_unref(d.cam)
	d.cam = nil
	return gpError("close the camera", int(rc))
}

type entry struct {
	name string
	port string
}

// choose returns the index of the only USB camera. The list can also have
// memory cards, which are on other ports.
func choose(found []entry) (int, error) {
	var index int
	var names []string
	for i, e := range found {
		if strings.HasPrefix(e.port, "usb:") {
			index = i
			names = append(names, e.name)
		}
	}
	switch len(names) {
	case 0:
		return 0, camera.ErrNoCamera
	case 1:
		return index, nil
	}
	return 0, fmt.Errorf("%d cameras are connected (%s), unplug all but one",
		len(names), strings.Join(names, ", "))
}

// gpError turns a libgphoto2 result into an error. Only failures are negative.
func gpError(doing string, rc int) error {
	if rc >= C.GP_OK {
		return nil
	}
	text := C.GoString(C.gp_result_as_string(C.int(rc)))
	switch rc {
	case C.GP_ERROR_IO_USB_CLAIM:
		return fmt.Errorf("%s: %w: libgphoto2 error %d: %s", doing, camera.ErrBusy, rc, text)
	case C.GP_ERROR_IO_USB_FIND:
		return fmt.Errorf("%s: %w: libgphoto2 error %d: %s", doing, camera.ErrDisconnected, rc, text)
	}
	return fmt.Errorf("%s: libgphoto2 error %d: %s", doing, rc, text)
}
