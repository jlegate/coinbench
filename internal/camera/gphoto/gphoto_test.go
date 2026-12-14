package gphoto

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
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

// unopened returns a driver that was never opened, unless there are port drivers.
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

	_, err := d.LiveViewFrame()
	onlyError(t, err, camera.ErrClosed)
	onlyError(t, d.StopLiveView(), camera.ErrClosed)
	_, err = d.Model()
	onlyError(t, err, camera.ErrClosed)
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
