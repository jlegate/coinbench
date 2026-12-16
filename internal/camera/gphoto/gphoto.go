// Package gphoto drives a camera over USB with libgphoto2.
//
// Calls into this package must not overlap, not even for different cameras.
package gphoto

/*
#cgo pkg-config: libgphoto2
#include <malloc.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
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

// value points to an int for a toggle, and is the string itself for a choice
// or a text.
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

// keep_focus_line is a log function. It keeps the first debug line about the
// camera's focus info that has a size in it, see sensorSize().
static void keep_focus_line(GPLogLevel level, const char *domain, const char *str, void *line) {
	if (*(char *)line == 0 && strstr(str, "d1d3") && strstr(str, "size="))
		snprintf(line, 512, "%s", str);
}

static int log_focus_line(char *line) {
	return gp_log_add_func(GP_LOG_DEBUG, keep_focus_line, line);
}

// keep_output_line is a log function. It keeps the newest debug line with what
// the camera reports for property d1b0, see outputReport().
static void keep_output_line(GPLogLevel level, const char *domain, const char *str, void *line) {
	if (strstr(str, "currentvalue of d1b0 is ") || strstr(str, "prop d1b0 value == "))
		snprintf(line, 512, "%s", str);
}

static int log_output_line(char *line) {
	return gp_log_add_func(GP_LOG_DEBUG, keep_output_line, line);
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
	"image"
	"io/fs"
	"math"
	"os"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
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
	// reports is whether the log showed where the camera sends live view when
	// it connected. Only then can a stop be confirmed, see stopOnce().
	reports bool
	// unsure is whether the camera accepted the last stop of live view but
	// hasn't reported that it is off. stops counts the tries since live view
	// was on, see stopLiveView().
	unsure bool
	stops  int
	// What live view shows, see Magnification(). The camera can't be asked
	// about this either.
	zoom float64
	part camera.Part
	// The whole frame in sensor pixels, or why it is not known.
	sensor    image.Point
	sensorErr error
}

// Open connects to the camera on USB, sets it to RAW and sets its aspect ratio
// to the sensor's shape. There has to be exactly one. If gvfs has mounted it,
// Open() unmounts it first.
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
	focus := logFocus()
	defer focus.stop()
	output := logOutput()
	defer output.stop()
	if err := d.connect(); err != nil {
		_ = d.Close()
		return nil, d.port, err
	}
	if err := d.afterConnect(d.config, d.setConfig, focus.text); err != nil {
		_ = d.Close()
		return nil, d.port, err
	}
	_, d.reports = outputReport(output.text())
	return d, d.port, nil
}

func newDriver() (*driver, error) {
	var cam *C.Camera
	// When this fails, cam points to memory that is already freed.
	if err := gpError("set up libgphoto2", int(C.gp_camera_new(&cam))); err != nil {
		return nil, err
	}
	return &driver{
		cam:  cam,
		zoom: 1,
		part: camera.WholeFrame,
	}, nil
}

// keptLine is one line of libgphoto2's debug log. libgphoto2 logs what the
// camera reports when it reads the camera's events. Several can listen at once.
type keptLine struct {
	id   C.int
	line *C.char
}

// logFocus keeps the first line about the camera's focus info that has a size
// in it.
func logFocus() keptLine {
	line := (*C.char)(C.calloc(512, 1))
	return keptLine{
		id:   C.log_focus_line(line),
		line: line,
	}
}

// logOutput keeps the newest line about where the camera sends live view. It
// is not for use during live view, as each frame would cost more.
func logOutput() keptLine {
	line := (*C.char)(C.calloc(512, 1))
	return keptLine{
		id:   C.log_output_line(line),
		line: line,
	}
}

func (l keptLine) text() string {
	return C.GoString(l.line)
}

func (l keptLine) clear() {
	*l.line = 0
}

// off returns whether the camera's newest report, on a line of logOutput(), is
// that live view is off.
func (l keptLine) off() bool {
	output, ok := outputReport(l.text())
	return ok && output == 0
}

func (l keptLine) stop() {
	if l.id >= C.GP_OK {
		C.gp_log_remove_func(l.id)
	}
	C.free(unsafe.Pointer(l.line))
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
	d.unsure = false // it was about a stop before this frame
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
	if !d.live && !d.unsure {
		return nil
	}
	return d.stopLiveView(d.sendStop, d.config)
}

func (d *driver) sendStop() error {
	return gpError("stop live view", int(C.stop_live_view(d.cam)))
}

// stopLimit is how long stopForGood() tries. A call that has started isn't cut
// off.
const stopLimit = 2 * time.Second

// maxStops is how often stopLiveView() asks to be called again. A camera whose
// live view is off already may have nothing to report.
const maxStops = 5

// stopLiveView is StopLiveView() with the camera behind stop() and read(). It
// tries once, as coinbench is in use.
func (d *driver) stopLiveView(stop func() error, read readFunc) error {
	if d.live {
		d.stops = 0
	}
	d.stops++
	err := d.stopOnce(stop, read)
	if err == nil || d.live || errors.Is(err, camera.ErrDisconnected) {
		return err
	}
	if errors.Is(err, errNoAnswer) {
		// Each further try could hold up everything else for as long again.
		return fmt.Errorf("%w: %w", camera.ErrMaybeOn, err)
	}
	if d.stops >= maxStops {
		return nil // Close() goes on
	}
	if errors.Is(err, camera.ErrNotConfirmed) {
		return err
	}
	return fmt.Errorf("%w: %v", camera.ErrNotConfirmed, err)
}

// stopForGood stops live view before the camera is closed, and again until the
// camera has reported that it is off.
func (d *driver) stopForGood(stop func() error, read readFunc) error {
	for start := time.Now(); ; time.Sleep(busyWait) {
		err := d.stopOnce(stop, read)
		if err == nil || errors.Is(err, camera.ErrDisconnected) {
			return err
		}
		if errors.Is(err, errNoAnswer) || time.Since(start)+busyWait > stopLimit {
			return fmt.Errorf("live view may still be on, switch the camera off and on: %w", err)
		}
	}
}

// stopOnce returns nil if live view is known to be off. On a camera that
// doesn't report it, an accepted stop has to do.
func (d *driver) stopOnce(stop func() error, read readFunc) error {
	if !d.reports {
		if err := stop(); err != nil {
			return err
		}
		d.stopped()
		return nil
	}
	log := logOutput()
	defer log.stop()

	// Any read makes libgphoto2 fetch what the camera has to report. This one
	// takes what is from before the stop.
	before, _, err := read("output")
	if errors.Is(err, camera.ErrDisconnected) || errors.Is(err, errNoAnswer) {
		return err
	}
	if !d.live && log.off() {
		d.unsure = false // the last stop's report came late
		return nil
	}
	log.clear()
	// libgphoto2's own copy of output turns Off with an accepted stop, so Off
	// proves nothing after one. Before any, it means that live view never came
	// on, so there is nothing to report.
	neverOn := before == "Off" && !d.unsure
	if err := stop(); err != nil {
		return err
	}
	d.stopped()
	if neverOn {
		return nil
	}
	d.unsure = true
	_, _, err = read("output")
	if log.off() {
		d.unsure = false
		return nil
	}
	if err != nil {
		return err
	}
	return camera.ErrNotConfirmed
}

// stopped notes that the camera has accepted a stop.
func (d *driver) stopped() {
	d.live = false
	d.zoom, d.part = 1, camera.WholeFrame
}

// outputReport returns where the camera sends live view, from a line of
// logOutput(). 0 is nowhere, so live view is off. libgphoto2 2.5.31 and older
// end the line with "currentvalue of d1b0 is 0", and later ones with
// "prop d1b0 value == 0x00000000 (u32)".
func outputReport(line string) (uint64, bool) {
	_, value, found := strings.Cut(line, "currentvalue of d1b0 is ")
	if !found {
		_, value, _ = strings.Cut(line, "prop d1b0 value == 0x")
	}
	value, _, _ = strings.Cut(value, " ")
	output, err := strconv.ParseUint(value, 16, 32)
	return output, err == nil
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
	return tryAgain(setSetting(d.config, d.setConfig, s, value))
}

// tryAgain changes the error of a change that the camera wasn't ready for to
// what the page shows.
func tryAgain(err error) error {
	if errors.Is(err, camera.ErrNotReady) {
		return fmt.Errorf("%w, try again (libgphoto2 error %d)", camera.ErrNotReady, C.GP_ERROR_CAMERA_BUSY)
	}
	return err
}

func setting(read readFunc, s camera.Setting) (string, []string, error) {
	name, ok := configNames[s]
	if !ok {
		return "", nil, fmt.Errorf("unknown setting %q", s)
	}
	if err := checkManual(read); err != nil {
		return "", nil, err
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

// checkManual returns ErrNotManual unless the mode dial is on M.
func checkManual(read readFunc) error {
	mode, _, err := read("autoexposuremode")
	if err != nil {
		return err
	}
	if mode != "Manual" {
		return camera.ErrNotManual
	}
	return nil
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
	return writeWhenReady(write, configNames[s], value)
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
	if err := writeWhenReady(write, "imageformat", "RAW"); err != nil {
		return fmt.Errorf("could not set the camera to RAW: %w", err)
	}
	return nil
}

// matchingRatio returns the choice, such as "3:2", that is nearest to the
// sensor's shape, if one is within 1 percent of it. Of equal ones the first wins.
func matchingRatio(choices []string, sensor image.Point) (string, bool) {
	if sensor.X <= 0 || sensor.Y <= 0 {
		return "", false
	}
	shape := float64(sensor.X) / float64(sensor.Y)
	best, bestOff := "", math.Inf(1)
	for _, choice := range choices {
		w, h, _ := strings.Cut(choice, ":")
		width, wErr := strconv.Atoi(w)
		height, hErr := strconv.Atoi(h)
		if wErr != nil || hErr != nil || width <= 0 || height <= 0 {
			continue
		}
		off := math.Abs(float64(width)/float64(height)-shape) / shape
		if off < bestOff {
			best, bestOff = choice, off
		}
	}
	if bestOff > 0.01 {
		return "", false
	}
	return best, true
}

// useSensorRatio sets the aspect ratio to the sensor's shape. At another one a
// Canon EOS keeps 5x inside its cropped picture, away from the frame's edges.
func useSensorRatio(read readFunc, write writeFunc, sensor image.Point) error {
	ratio, choices, err := read("aspectratio")
	if err != nil {
		return fmt.Errorf("could not set the aspect ratio: %w", err)
	}
	want, ok := matchingRatio(choices, sensor)
	if !ok {
		return fmt.Errorf("could not set the aspect ratio: none of %q has the shape of %dx%d", choices, sensor.X, sensor.Y)
	}
	if ratio == want {
		return nil
	}
	if err := writeWhenReady(write, "aspectratio", want); err != nil {
		return fmt.Errorf("could not set the aspect ratio to %s: %w", want, err)
	}
	return nil
}

// busyTries is how often writeWhenReady() writes while the camera is busy,
// busyWait how long it waits in between.
const busyTries = 5

var busyWait = 100 * time.Millisecond

// writeWhenReady writes a setting, and again while the camera answers busy, as
// it can right after connecting. Such a write may have worked all the same. So
// this is only for a value that can be sent twice, and not for a step, such as
// moving the focus a bit further.
func writeWhenReady(write writeFunc, name, value string) error {
	err := write(name, value)
	for try := 1; try < busyTries && errors.Is(err, camera.ErrNotReady); try++ {
		time.Sleep(busyWait)
		err = write(name, value)
	}
	return err
}

// sensorSize finds the size of the whole frame in sensor pixels. Canon EOS
// cameras report it with their focus info. libgphoto2 2.5.31 and older put it
// in the setting focusinfo, and later ones only in the debug line that
// logged() returns, once focusinfo was read.
func sensorSize(read readFunc, logged func() string) (image.Point, error) {
	info, _, err := read("focusinfo")
	for _, text := range []string{info, logged()} {
		var size image.Point
		_, after, _ := strings.Cut(text, "size=")
		if _, scanErr := fmt.Sscanf(after, "%dx%d", &size.X, &size.Y); scanErr == nil && size.X > 0 && size.Y > 0 {
			return size, nil
		}
	}
	if err != nil {
		return image.Point{}, err
	}
	return image.Point{}, fmt.Errorf("no sensor size in focusinfo %.60q or in the log", info)
}

// afterConnect sets up a camera that has just connected. logged() is the focus
// log of connecting, see sensorSize().
func (d *driver) afterConnect(read readFunc, write writeFunc, logged func() string) error {
	if err := useRAW(read, write); err != nil {
		return err
	}
	// Only magnifying needs it, so a camera that doesn't say can still be used.
	d.sensor, d.sensorErr = sensorSize(read, logged)
	// The ratio only matters at the edges of 5x, so a camera that can't be set
	// still connects. One that went away is found by Model(), which the
	// session calls next, as for sensorSize(). #65 will log the error.
	_ = useSensorRatio(read, write, d.sensor)
	return nil
}

// MagnificationChoices has to know that a Canon EOS has 5x. libgphoto2 doesn't say.
func (d *driver) MagnificationChoices() []float64 {
	if d.sensorErr != nil {
		return []float64{1}
	}
	return []float64{1, 5}
}

func (d *driver) SetMagnification(zoom, x, y float64) error {
	if d.cam == nil {
		return camera.ErrClosed
	}
	return tryAgain(d.magnify(d.setConfig, zoom, x, y))
}

func (d *driver) Magnification() (float64, camera.Part) {
	return d.zoom, d.part
}

// magnify is SetMagnification() with the camera's settings behind write().
func (d *driver) magnify(write writeFunc, zoom, x, y float64) error {
	part, err := camera.MagnifiedPart([]float64{1, 5}, zoom, x, y)
	if err != nil {
		return err
	}
	if zoom != 1 && d.sensorErr != nil {
		// The reason is not %w: an old error, such as ErrDisconnected, would be
		// taken for a new one.
		return fmt.Errorf("%w: can't magnify on this camera: %v", camera.ErrNotOffered, d.sensorErr)
	}
	if zoom == 1 {
		// Sent at 1x too: a 5x that failed can still have reached the camera.
		if d.sensorErr != nil || !d.live {
			return nil
		}
		if err := writeWhenReady(write, "eoszoom", "1"); err != nil {
			return err
		}
		d.zoom, d.part = 1, part
		return nil
	}
	if !d.live {
		return camera.ErrLiveViewOff
	}
	// The camera magnifies at the position it has, so the position goes first.
	// It is the top left corner, in sensor pixels.
	left := part.X * float64(d.sensor.X)
	top := part.Y * float64(d.sensor.Y)
	if err := writeWhenReady(write, "eoszoomposition", fmt.Sprintf("%.0f,%.0f", left, top)); err != nil {
		return err
	}
	if d.zoom == zoom {
		d.part = part // the picture has moved already
	}
	if err := writeWhenReady(write, "eoszoom", strconv.FormatFloat(zoom, 'f', -1, 64)); err != nil {
		return err
	}
	d.zoom, d.part = zoom, part
	return nil
}

// library is what a photo needs from libgphoto2. The tests have their own.
type library interface {
	// capture takes the photo and returns where libgphoto2 lists it.
	capture() (folder, name string, err error)
	// download also returns the size that the camera announced.
	download(folder, name string) (data []byte, size uint64, err error)
	remove(folder, name string)
}

func (d *driver) TakePhoto() (camera.Photo, error) {
	if d.cam == nil {
		return camera.Photo{}, camera.ErrClosed
	}
	return d.takePhoto(d.config, d.setConfig, d)
}

// takePhoto is TakePhoto() with the camera behind read(), write() and lib.
func (d *driver) takePhoto(read readFunc, write writeFunc, lib library) (camera.Photo, error) {
	af, err := prepare(read, write)
	if err != nil {
		return camera.Photo{}, err
	}
	// Whatever the outcome of the shot, always show the view again: even a
	// failed shot may have fired the shutter, which puts live view back at 1x.
	defer d.showAgain(write)
	return shoot(lib, af)
}

// prepare checks the mode dial and the format, and makes the camera keep the
// photo in its memory. It reports whether the lens is on autofocus.
func prepare(read readFunc, write writeFunc) (af bool, err error) {
	if err := checkManual(read); err != nil {
		return false, err
	}
	format, _, err := read("imageformat")
	if err != nil {
		return false, err
	}
	if format != "RAW" {
		return false, fmt.Errorf("take a photo: the camera is set to %s, not to RAW", format)
	}
	// libgphoto2 takes the target from ~/.gphoto/settings when it starts, and
	// sends it to the camera before each photo.
	target, _, err := read("capturetarget")
	if err != nil {
		return false, err
	}
	if target != "Internal RAM" {
		if err := writeWhenReady(write, "capturetarget", "Internal RAM"); err != nil {
			return false, err
		}
	}
	focus, _, err := read("focusmode")
	if err != nil {
		return false, err
	}
	return focus != "Manual", nil
}

// shoot takes the photo and fetches it from the camera's memory.
func shoot(lib library, af bool) (camera.Photo, error) {
	folder, name, err := lib.capture()
	if err != nil {
		if af {
			err = fmt.Errorf("%w (the lens is on AF, so the camera may not have found focus)", err)
		}
		return camera.Photo{}, err
	}
	// libgphoto2 gives a photo in the camera's memory a name of its own. Only
	// for those does it answer the delete itself, without asking the camera.
	if !strings.HasPrefix(name, "capt") {
		return camera.Photo{}, fmt.Errorf("take a photo: the camera saved it to its card as %s", path.Join(folder, name))
	}
	data, size, err := lib.download(folder, name)
	lib.remove(folder, name)
	if err != nil {
		return camera.Photo{}, err
	}
	if len(data) == 0 || uint64(len(data)) != size {
		return camera.Photo{}, fmt.Errorf("download the photo: got %d of %d bytes", len(data), size)
	}
	return camera.Photo{
		Data: data,
		Ext:  strings.ToLower(strings.TrimPrefix(path.Ext(name), ".")),
		AF:   af,
	}, nil
}

// showAgain magnifies live view as it was before a photo. The camera goes
// back to the whole frame when it takes one.
func (d *driver) showAgain(write writeFunc) {
	zoom, part := d.zoom, d.part
	if zoom == 1 {
		return
	}
	// If this fails, Magnification() says the whole frame, which is what the
	// camera shows after a photo.
	d.zoom, d.part = 1, camera.WholeFrame
	_ = d.magnify(write, zoom, part.X+part.W/2, part.Y+part.H/2)
}

func (d *driver) capture() (folder, name string, err error) {
	var where C.CameraFilePath
	rc := C.gp_camera_capture(d.cam, C.GP_CAPTURE_IMAGE, &where, nil)
	if err := gpError("take a photo", int(rc)); err != nil {
		return "", "", err
	}
	return C.GoString(&where.folder[0]), C.GoString(&where.name[0]), nil
}

func (d *driver) download(folder, name string) ([]byte, uint64, error) {
	const doing = "download the photo"
	cfolder := C.CString(folder)
	defer C.free(unsafe.Pointer(cfolder))
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))

	var info C.CameraFileInfo
	if err := gpError(doing, int(C.gp_camera_file_get_info(d.cam, cfolder, cname, &info, nil))); err != nil {
		return nil, 0, err
	}
	if info.file.fields&C.GP_FILE_INFO_SIZE == 0 {
		return nil, 0, errors.New(doing + ": the camera did not say how large it is")
	}
	var file *C.CameraFile
	if err := gpError(doing, int(C.gp_file_new(&file))); err != nil {
		return nil, 0, err
	}
	defer C.gp_file_unref(file)
	rc := C.gp_camera_file_get(d.cam, cfolder, cname, C.GP_FILE_TYPE_NORMAL, file, nil)
	if err := gpError(doing, int(rc)); err != nil {
		return nil, 0, err
	}
	// data belongs to file.
	var data *C.char
	var size C.ulong
	if err := gpError(doing, int(C.gp_file_get_data_and_size(file, &data, &size))); err != nil {
		return nil, 0, err
	}
	return C.GoBytes(unsafe.Pointer(data), C.int(size)), uint64(info.file.size), nil
}

// remove frees libgphoto2's copy of a photo that was in the camera's memory.
// If that fails nothing is lost, and libgphoto2 frees it when the camera is
// closed.
func (d *driver) remove(folder, name string) {
	cfolder := C.CString(folder)
	defer C.free(unsafe.Pointer(cfolder))
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	C.gp_camera_file_delete(d.cam, cfolder, cname, nil)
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
	if C.gp_widget_get_type(widget, &kind); kind != C.GP_WIDGET_RADIO && kind != C.GP_WIDGET_TEXT {
		return "", nil, fmt.Errorf("%s: not a text or a list of choices", doing)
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
	var stopErr error
	if d.live || d.unsure {
		// Closing alone may leave the mirror up.
		stopErr = d.stopForGood(d.sendStop, d.config)
	}
	rc := C.gp_camera_unref(d.cam)
	d.cam = nil
	d.live = false
	d.zoom, d.part = 1, camera.WholeFrame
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

// errNoAnswer is libgphoto2's GP_ERROR_TIMEOUT.
var errNoAnswer = errors.New("the camera does not answer")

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
	case C.GP_ERROR_TIMEOUT:
		return fmt.Errorf("%s: %w: libgphoto2 error %d: %s", doing, errNoAnswer, rc, text)
	case C.GP_ERROR_CAMERA_BUSY:
		return fmt.Errorf("%s: %w: libgphoto2 error %d: %s", doing, camera.ErrNotReady, rc, text)
	}
	return fmt.Errorf("%s: libgphoto2 error %d: %s", doing, rc, text)
}
