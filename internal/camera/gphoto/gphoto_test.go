package gphoto

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"image/jpeg"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
)

var (
	liveFor = flag.Duration("live", 20*time.Second, "how long TestLiveView gets frames")
	unplug  = flag.Bool("unplug", false, "run TestUnplug, which waits for the camera to be unplugged")
)

// Without port drivers libgphoto2 finds no camera. Tests for the real one call useUSB().
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "coinbench-no-port-drivers")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	os.Setenv("IOLIBS", dir)
	m.Run()
}

// useUSB gives this test the port drivers back, or skips it. It returns COINBENCH_CAMERA.
func useUSB(t *testing.T) string {
	t.Helper()
	expect := os.Getenv("COINBENCH_CAMERA")
	if expect == "" {
		t.Skip("COINBENCH_CAMERA is not set")
	}
	t.Setenv("IOLIBS", "") // puts TestMain()'s value back afterwards
	os.Unsetenv("IOLIBS")
	return expect
}

// unopened returns a driver that was never opened. It fails the test if
// libgphoto2 could find a camera.
func unopened(t *testing.T) *driver {
	t.Helper()
	if files, err := os.ReadDir(os.Getenv("IOLIBS")); err != nil || len(files) > 0 {
		t.Fatalf("IOLIBS is %q, want an empty folder", os.Getenv("IOLIBS"))
	}
	d, err := newDriver()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

var cameraErrors = []error{
	camera.ErrClosed,
	camera.ErrDisconnected,
	camera.ErrNoCamera,
	camera.ErrBusy,
}

// onlyError checks that err is want and none of the other camera errors. A nil
// want means none of them at all.
func onlyError(t *testing.T, err, want error) {
	t.Helper()
	if err == nil {
		t.Fatal("got no error")
	}
	for _, e := range cameraErrors {
		if got := errors.Is(err, e); got != (e == want) {
			t.Errorf("errors.Is(%q, %q) = %v, want %v", err, e, got, e == want)
		}
	}
}

func TestGPError(t *testing.T) {
	tests := []struct {
		rc   int
		want error
		text string
	}{
		{-53, camera.ErrBusy, "Could not claim the USB device"},
		{-52, camera.ErrDisconnected, "Could not find the requested device on the USB port"},
		{-1, nil, "Unspecified error"},
		{-7, nil, "I/O problem"},
		{-10, nil, "Timeout reading from or writing to the port"},
		{-34, nil, "Error reading from the port"},
		{-35, nil, "Error writing to the port"},
		{-105, nil, "Unknown model"},
		{-108, nil, "File not found"},
		{-110, nil, "I/O in progress"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.rc), func(t *testing.T) {
			err := gpError("open the camera", tt.rc)
			onlyError(t, err, tt.want)
			if !strings.HasPrefix(err.Error(), "open the camera: ") {
				t.Errorf("%q doesn't start with what was being done", err)
			}
			if end := fmt.Sprintf(": libgphoto2 error %d: %s", tt.rc, tt.text); !strings.HasSuffix(err.Error(), end) {
				t.Errorf("%q doesn't end with %q", err, end)
			}
		})
	}
	for _, rc := range []int{0, 1, 3} {
		if err := gpError("open the camera", rc); err != nil {
			t.Errorf("%d: %v, want nil", rc, err)
		}
	}
}

func TestChoose(t *testing.T) {
	t3i := entry{name: "Canon EOS 600D", port: "usb:001,010"}
	phone := entry{name: "USB PTP Class Camera", port: "usb:001,011"}
	card := entry{name: "Mass Storage Camera", port: "disk:/media/card"}

	for _, tt := range []struct {
		name  string
		found []entry
		want  int
	}{
		{"one camera", []entry{t3i}, 0},
		{"behind a memory card", []entry{card, t3i}, 1},
		{"before a memory card", []entry{t3i, card}, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got, err := choose(tt.found); got != tt.want || err != nil {
				t.Errorf("got %d, %v, want %d", got, err, tt.want)
			}
		})
	}
	t.Run("nothing", func(t *testing.T) {
		_, err := choose(nil)
		onlyError(t, err, camera.ErrNoCamera)
	})
	t.Run("only a memory card", func(t *testing.T) {
		_, err := choose([]entry{card})
		onlyError(t, err, camera.ErrNoCamera)
	})
	t.Run("two cameras", func(t *testing.T) {
		_, err := choose([]entry{t3i, card, phone})
		onlyError(t, err, nil)
		want := "2 cameras are connected (Canon EOS 600D, USB PTP Class Camera), unplug all but one"
		if err.Error() != want {
			t.Errorf("got %q, want %q", err, want)
		}
	})
}

func TestClose(t *testing.T) {
	d := unopened(t)
	// Live view was never on, so this must not ask the camera.
	if err := d.StopLiveView(); err != nil {
		t.Errorf("StopLiveView: %v", err)
	}
	if _, err := d.Model(); err != nil {
		t.Errorf("Model: %v", err)
	}

	for i := range 2 {
		if err := d.Close(); err != nil {
			t.Errorf("Close %d: %v", i+1, err)
		}
	}
	wantClosed(t, d)
}

func wantClosed(t *testing.T, d *driver) {
	t.Helper()
	_, err := d.LiveViewFrame()
	onlyError(t, err, camera.ErrClosed)
	onlyError(t, d.StopLiveView(), camera.ErrClosed)
	_, err = d.Model()
	onlyError(t, err, camera.ErrClosed)
}

// There is no camera, so every call that asks it fails.
func TestCloseAfterFailedFrame(t *testing.T) {
	d := unopened(t)
	frame, err := d.LiveViewFrame()
	onlyError(t, err, nil)
	if frame != nil {
		t.Error("got a frame and an error")
	}
	if !strings.HasPrefix(err.Error(), "get a live view frame: ") {
		t.Errorf("got %q, want it to say what failed", err)
	}
	// The failed call may have turned live view on, so now this asks.
	onlyError(t, d.StopLiveView(), nil)

	err = d.Close()
	onlyError(t, err, nil)
	if !strings.HasPrefix(err.Error(), "stop live view: ") {
		t.Errorf("Close: %v, want the error of the stop", err)
	}
	if err := d.Close(); err != nil {
		t.Errorf("Close 2: %v", err)
	}
	wantClosed(t, d)
}

func TestCheckJPEG(t *testing.T) {
	good := []byte{0xff, 0xd8, 0xff, 0xe0, 1, 2, 3}
	frame, err := checkJPEG(good)
	if err != nil || !bytes.Equal(frame, good) {
		t.Errorf("got % x, %v", frame, err)
	}
	for _, bad := range [][]byte{nil, {}, {0xff}, {0xd8, 0xff}, {0, 0, 0, 0x18, 'f', 't', 'y', 'p'}} {
		frame, err := checkJPEG(bad)
		onlyError(t, err, nil)
		if frame != nil {
			t.Errorf("% x: got a frame and an error", bad)
		}
	}
}

// residentKB returns how much memory the test uses.
func residentKB(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		t.Fatal(err)
	}
	var size, resident int
	if _, err := fmt.Sscan(string(data), &size, &resident); err != nil {
		t.Fatal(err)
	}
	return resident * os.Getpagesize() / 1024
}

// TestLiveView needs a T3i on USB and COINBENCH_CAMERA=open. Watch the mirror.
// A longer -live needs a longer -timeout too.
func TestLiveView(t *testing.T) {
	if useUSB(t) != "open" {
		t.Skip("COINBENCH_CAMERA is not open")
	}
	cam, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer cam.Close()

	frame := func() time.Duration {
		t.Helper()
		start := time.Now()
		data, err := cam.LiveViewFrame()
		if err != nil {
			t.Fatal(err)
		}
		took := time.Since(start)
		config, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil || config.Width != 1056 || config.Height != 704 {
			t.Fatalf("%d bytes, %dx%d, %v, want a JPEG of 1056x704", len(data), config.Width, config.Height, err)
		}
		return took
	}

	t.Logf("the first frame took %v", frame().Round(time.Millisecond))
	start := time.Now()
	var count int
	var minutes []int // the memory after each one
	for time.Since(start) < *liveFor {
		frame()
		count++
		if time.Since(start) >= time.Duration(len(minutes)+1)*time.Minute {
			minutes = append(minutes, residentKB(t))
			t.Logf("%d kB after %d minutes", minutes[len(minutes)-1], len(minutes))
		}
	}
	t.Logf("%d frames, %.1f per second", count, float64(count)/time.Since(start).Seconds())
	if len(minutes) > 1 {
		if grown := minutes[len(minutes)-1] - minutes[0]; grown > 10_000 {
			t.Errorf("memory grew by %d kB after the first minute", grown)
		}
	}

	if err := cam.StopLiveView(); err != nil {
		t.Fatal(err)
	}
	t.Log("live view is stopped")
	time.Sleep(3 * time.Second)
	if took := frame(); took < 500*time.Millisecond {
		t.Errorf("the frame after the stop took %v, so live view was still on", took)
	}

	if err := cam.Close(); err != nil {
		t.Fatal(err)
	}
	t.Log("closed with live view on")
	time.Sleep(3 * time.Second)
	cam, err = Open()
	if err != nil {
		t.Fatal(err)
	}
	if err := cam.Close(); err != nil {
		t.Error(err)
	}
}

// TestUnplug needs a T3i on USB, COINBENCH_CAMERA=open and -unplug.
func TestUnplug(t *testing.T) {
	if !*unplug {
		t.Skip("-unplug is not set")
	}
	if useUSB(t) != "open" {
		t.Skip("COINBENCH_CAMERA is not open")
	}
	cam, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer cam.Close()
	t.Log("unplug the camera now")
	deadline := time.Now().Add(2 * time.Minute)
	failed := 0
	for failed < 4 {
		start := time.Now()
		if start.After(deadline) {
			t.Fatal("the camera is still there after 2 minutes")
		}
		_, err := cam.LiveViewFrame()
		if err == nil {
			if failed > 0 {
				t.Fatal("got a frame after an error")
			}
			continue
		}
		failed++
		t.Logf("after %v: %v", time.Since(start).Round(time.Millisecond), err)
		if errors.Is(err, camera.ErrDisconnected) {
			break
		}
		if failed == 4 {
			t.Error("4 errors and none is ErrDisconnected")
		}
		// The session waits this long after a failed frame.
		time.Sleep(500 * time.Millisecond)
	}
	start := time.Now()
	err = cam.Close()
	t.Logf("Close() took %v: %v", time.Since(start).Round(time.Millisecond), err)
}

// TestOpen needs a T3i on USB, or none. Set COINBENCH_CAMERA to what to expect:
// open, none or busy. Busy means that Open() can't take it back from gvfs either.
func TestOpen(t *testing.T) {
	expect := useUSB(t)
	switch expect {
	case "open", "none", "busy":
	default:
		t.Fatalf("COINBENCH_CAMERA is %q, want open, none or busy", expect)
	}

	var after1 int
	for round := range 10 {
		start := time.Now()
		cam, err := Open()
		if round == 0 {
			t.Logf("the first Open() took %v", time.Since(start).Round(time.Millisecond))
		}
		switch expect {
		case "open":
			if err != nil {
				t.Fatalf("Open %d: %v", round+1, err)
			}
			checkOpened(t, cam)
		case "none":
			onlyError(t, err, camera.ErrNoCamera)
		case "busy":
			onlyError(t, err, camera.ErrBusy)
			if round == 0 {
				t.Log(err)
			}
		}
		if err != nil && cam != nil {
			t.Error("Open returned a camera and an error")
		}
		if round == 0 {
			after1 = openFiles(t)
		}
	}

	left := openFiles(t) - after1
	t.Logf("%d files left open", left)
	// libgphoto2 leaks a file each time the camera is busy.
	if left != 0 && expect != "busy" {
		t.Errorf("%d files left open, want 0", left)
	}
}

func checkOpened(t *testing.T, cam camera.Camera) {
	t.Helper()
	model, err := cam.Model()
	if model == "" || err != nil {
		t.Errorf("Model: %q, %v", model, err)
	}
	t.Log(model)
	for i := range 2 {
		if err := cam.Close(); err != nil {
			t.Errorf("Close %d: %v", i+1, err)
		}
	}
	_, err = cam.Model()
	onlyError(t, err, camera.ErrClosed)
}

func openFiles(t *testing.T) int {
	t.Helper()
	files, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	return len(files)
}

func TestModelWhenTheCameraIsGone(t *testing.T) {
	d := unopened(t)
	defer d.Close()
	d.model = "Canon EOS 600D"
	d.device = filepath.Join(t.TempDir(), "011")
	if err := os.WriteFile(d.device, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if model, err := d.Model(); model != d.model || err != nil {
		t.Errorf("with its device file: got %q, %v", model, err)
	}

	// A path below a file can't be read, which says nothing about the camera.
	file := d.device
	d.device = filepath.Join(file, "011")
	if model, err := d.Model(); model != d.model || err != nil {
		t.Errorf("with a device file that can't be read: got %q, %v", model, err)
	}

	d.device = file
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	model, err := d.Model()
	onlyError(t, err, camera.ErrDisconnected)
	if model != "" {
		t.Errorf("got the model %q and an error", model)
	}
}
