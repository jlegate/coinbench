// Package gphoto drives a camera over USB with libgphoto2.
//
// Calls into this package must not overlap, not even for different cameras.
package gphoto

/*
#cgo pkg-config: libgphoto2
#include <malloc.h>
#include <stdlib.h>
#include <gphoto2/gphoto2.h>

// Each look for a camera needs about 7 MB, and malloc() would keep that much
// for every thread that has looked. With one arena the threads share it. Go
// starts threads before its init() functions run, so that would be too late.
__attribute__((constructor)) static void use_one_arena(void) {
	mallopt(M_ARENA_MAX, 1);
}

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

// value points to an int for a toggle, and is the string itself for a choice.
static int set_config(Camera *cam, const char *name, const void *value) {
	CameraWidget *widget = NULL; // a get can succeed without a widget
	int rc;

	if ((rc = gp_camera_get_single_config(cam, name, &widget, NULL)) < GP_OK)
		return rc;
	if ((rc = gp_widget_set_value(widget, value)) >= GP_OK)
		rc = gp_camera_set_single_config(cam, name, widget, NULL);
	gp_widget_free(widget);
	return rc;
}

static int stop_live_view(Camera *cam) {
	int off = 0;

	return set_config(cam, "viewfinder", &off);
}
*/
import "C"

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"slices"
	"strings"
	"unsafe"

	"github.com/jlegate/coinbench/internal/camera"
)

type driver struct {
	cam    *C.Camera // nil once closed
	model  string
	port   string // of the camera that connect() chose, such as usb:001,011
	device string // the camera's file once connected, see deviceFile()
	// live is whether live view may be on. The camera can't be asked: its
	// viewfinder setting still reads 1 after a stop.
	live bool
}

// Open connects to the camera on USB and sets it to RAW. There has to be
// exactly one. If gvfs has mounted it, Open() unmounts it first.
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
	if err := useRAW(d.config, d.setConfig); err != nil {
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
	d.device = deviceFile(d.port)
	return nil
}

func (d *driver) Model() (string, error) {
	if d.cam == nil {
		return "", camera.ErrClosed
	}
	if d.device != "" {
		// Any other error says nothing about the camera.
		if _, err := os.Stat(d.device); errors.Is(err, fs.ErrNotExist) {
			return "", camera.ErrDisconnected
		}
	}
	return d.model, nil
}

func (d *driver) LiveViewFrame() ([]byte, error) {
	const doing = "get a live view frame"
	if d.cam == nil {
		return nil, camera.ErrClosed
	}
	var file *C.CameraFile
	if err := gpError(doing, int(C.gp_file_new(&file))); err != nil {
		return nil, err
	}
	defer C.gp_file_unref(file)

	// Even a failed call can leave live view on.
	d.live = true
	if err := gpError(doing, int(C.gp_camera_capture_preview(d.cam, file, nil))); err != nil {
		return nil, err
	}
	// data belongs to file.
	var data *C.char
	var size C.ulong
	if err := gpError(doing, int(C.gp_file_get_data_and_size(file, &data, &size))); err != nil {
		return nil, err
	}
	return checkJPEG(C.GoBytes(unsafe.Pointer(data), C.int(size)))
}

// checkJPEG returns frame if it starts like a JPEG. In movie mode the camera
// may send something else.
func checkJPEG(frame []byte) ([]byte, error) {
	if !bytes.HasPrefix(frame, []byte{0xff, 0xd8}) {
		return nil, errors.New("get a live view frame: the camera did not send a JPEG")
	}
	return frame, nil
}

func (d *driver) StopLiveView() error {
	if d.cam == nil {
		return camera.ErrClosed
	}
	if !d.live {
		return nil
	}
	if err := gpError("stop live view", int(C.stop_live_view(d.cam))); err != nil {
		return err
	}
	d.live = false
	return nil
}

// What libgphoto2 calls the settings.
var configNames = map[camera.Setting]string{
	camera.ISO:      "iso",
	camera.Shutter:  "shutterspeed",
	camera.Aperture: "aperture",
}

// Choices that coinbench can't use. Bulb has no time, automatic ISO would
// change between photos, and a lens without contacts has no other aperture
// than "implicit auto". libgphoto2 2.5.33 calls automatic ISO "Auto ISO" on
// some cameras.
var unusable = []string{"bulb", "Auto", "Auto ISO", "implicit auto"}

// The camera, as far as the settings need it. Both take libgphoto2's name.
type (
	readFunc  func(name string) (value string, choices []string, err error)
	writeFunc func(name, value string) error
)

func (d *driver) Setting(s camera.Setting) (string, []string, error) {
	if d.cam == nil {
		return "", nil, camera.ErrClosed
	}
	return setting(d.config, s)
}

func (d *driver) SetSetting(s camera.Setting, value string) error {
	if d.cam == nil {
		return camera.ErrClosed
	}
	return setSetting(d.config, d.setConfig, s, value)
}

func setting(read readFunc, s camera.Setting) (string, []string, error) {
	name, ok := configNames[s]
	if !ok {
		return "", nil, fmt.Errorf("unknown setting %q", s)
	}
	mode, _, err := read("autoexposuremode")
	if err != nil {
		return "", nil, err
	}
	if mode != "Manual" {
		return "", nil, camera.ErrNotManual
	}
	value, choices, err := read(name)
	if err != nil {
		return "", nil, err
	}
	choices = slices.DeleteFunc(choices, func(choice string) bool {
		return slices.Contains(unusable, choice)
	})
	return value, choices, nil
}

func setSetting(read readFunc, write writeFunc, s camera.Setting, value string) error {
	_, choices, err := setting(read, s)
	if err != nil {
		return err
	}
	// libgphoto2 sends any value it has a name for, also one that this camera
	// or lens doesn't offer.
	if !slices.Contains(choices, value) {
		return fmt.Errorf("%w: %s %q", camera.ErrNotOffered, s, value)
	}
	return write(configNames[s], value)
}

// useRAW sets the image format to RAW, the only one coinbench works with.
func useRAW(read readFunc, write writeFunc) error {
	format, _, err := read("imageformat")
	if err != nil {
		return fmt.Errorf("could not set the camera to RAW: %w", err)
	}
	if format == "RAW" {
		return nil
	}
	if err := write("imageformat", "RAW"); err != nil {
		return fmt.Errorf("could not set the camera to RAW: %w", err)
	}
	return nil
}

// config reads a setting under libgphoto2's name for it.
func (d *driver) config(name string) (value string, choices []string, err error) {
	doing := "read " + name
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var widget *C.CameraWidget
	if err := gpError(doing, int(C.gp_camera_get_single_config(d.cam, cname, &widget, nil))); err != nil {
		return "", nil, err
	}
	defer C.gp_widget_free(widget)

	// A toggle or a range would store a number in current.
	var kind C.CameraWidgetType
	if C.gp_widget_get_type(widget, &kind); kind != C.GP_WIDGET_RADIO {
		return "", nil, fmt.Errorf("%s: not a list of choices", doing)
	}
	var current *C.char
	if err := gpError(doing, int(C.gp_widget_get_value(widget, unsafe.Pointer(&current)))); err != nil {
		return "", nil, err
	}
	for i := range int(C.gp_widget_count_choices(widget)) {
		var choice *C.char
		if err := gpError(doing, int(C.gp_widget_get_choice(widget, C.int(i), &choice))); err != nil {
			return "", nil, err
		}
		choices = append(choices, C.GoString(choice))
	}
	return C.GoString(current), choices, nil
}

func (d *driver) setConfig(name, value string) error {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	cvalue := C.CString(value)
	defer C.free(unsafe.Pointer(cvalue))
	return gpError("set "+name, int(C.set_config(d.cam, cname, unsafe.Pointer(cvalue))))
}

func (d *driver) Close() error {
	if d.cam == nil {
		return nil
	}
	// Closing alone may leave the mirror up.
	stopErr := d.StopLiveView()
	rc := C.gp_camera_unref(d.cam)
	d.cam = nil
	return errors.Join(stopErr, gpError("close the camera", int(rc)))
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
