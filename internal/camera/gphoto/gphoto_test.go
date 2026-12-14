package gphoto

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"image/jpeg"
	"maps"
	"os"
	"path/filepath"
	"slices"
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
	camera.ErrNotManual,
	camera.ErrNotOffered,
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
	_, _, err = d.Setting(camera.ISO)
	onlyError(t, err, camera.ErrClosed)
	onlyError(t, d.SetSetting(camera.ISO, "100"), camera.ErrClosed)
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

// What the T3i answered on 2026-12-13, with the 17-40mm f/4 lens.
// Of the formats and the modes it has only some.
var t3iLists = map[string][]string{
	"iso": strings.Fields("Auto 100 200 400 800 1600 3200 6400 12800"),
	"shutterspeed": strings.Fields("bulb 30 25 20 15 13 10.3 8 6.3 5 4 3.2 2.5 2 1.6 1.3 1 0.8 0.6 0.5 0.4 0.3 " +
		"1/4 1/5 1/6 1/8 1/10 1/13 1/15 1/20 1/25 1/30 1/40 1/50 1/60 1/80 1/100 1/125 1/160 1/200 " +
		"1/250 1/320 1/400 1/500 1/640 1/800 1/1000 1/1250 1/1600 1/2000 1/2500 1/3200 1/4000"),
	"aperture":         strings.Fields("4 4.5 5 5.6 6.3 7.1 8 9 10 11 13 14 16 18 20 22"),
	"imageformat":      {"Large Fine JPEG", "RAW + Large Fine JPEG", "RAW"},
	"autoexposuremode": {"P", "TV", "AV", "Manual", "Bulb", "Green"},
}

// testCamera stands in for the camera's settings. It starts as the T3i was.
type testCamera struct {
	values   map[string]string
	choices  map[string][]string
	failRead string // the name whose read fails
	writeErr error
	writes   []string
}

func newTestCamera() *testCamera {
	return &testCamera{
		values: map[string]string{
			"iso":              "100",
			"shutterspeed":     "1/13",
			"aperture":         "8",
			"imageformat":      "RAW",
			"autoexposuremode": "Manual",
		},
		choices: maps.Clone(t3iLists),
	}
}

// withoutContacts is the T3i with a lens that tells it nothing.
func withoutContacts() *testCamera {
	c := newTestCamera()
	c.values["aperture"] = "implicit auto"
	c.choices["aperture"] = []string{"implicit auto"}
	return c
}

var errTestRead = errors.New("read failed")

func (c *testCamera) read(name string) (string, []string, error) {
	choices, ok := c.choices[name]
	if !ok || name == c.failRead {
		return "", nil, errTestRead
	}
	return c.values[name], slices.Clone(choices), nil
}

func (c *testCamera) write(name, value string) error {
	c.writes = append(c.writes, name+"="+value)
	if c.writeErr != nil {
		return c.writeErr
	}
	c.values[name] = value
	return nil
}

func TestSetting(t *testing.T) {
	for _, tt := range []struct {
		setting camera.Setting
		value   string
		choices []string
	}{
		{camera.ISO, "100", t3iLists["iso"][1:]},
		{camera.Shutter, "1/13", t3iLists["shutterspeed"][1:]},
		{camera.Aperture, "8", t3iLists["aperture"]},
	} {
		value, choices, err := setting(newTestCamera().read, tt.setting)
		if err != nil || value != tt.value || !slices.Equal(choices, tt.choices) {
			t.Errorf("%s: got %q, %q, %v, want %q, %q", tt.setting, value, choices, err, tt.value, tt.choices)
		}
		value, choices, err = camera.NewFake().Setting(tt.setting)
		if err != nil || value != tt.value || !slices.Equal(choices, tt.choices) {
			t.Errorf("%s of the fake camera: got %q, %q, %v, want %q, %q", tt.setting, value, choices, err, tt.value, tt.choices)
		}
	}

	t.Run("on bulb", func(t *testing.T) {
		c := newTestCamera()
		c.values["shutterspeed"] = "bulb"
		value, choices, err := setting(c.read, camera.Shutter)
		if err != nil || value != "bulb" || !slices.Equal(choices, t3iLists["shutterspeed"][1:]) {
			t.Errorf("got %q, %q, %v", value, choices, err)
		}
	})
	t.Run("newer name for automatic ISO", func(t *testing.T) {
		c := newTestCamera()
		c.choices["iso"] = []string{"Auto ISO", "100", "200"}
		_, choices, err := setting(c.read, camera.ISO)
		if err != nil || !slices.Equal(choices, []string{"100", "200"}) {
			t.Errorf("got %q, %v", choices, err)
		}
	})
	t.Run("lens without contacts", func(t *testing.T) {
		value, choices, err := setting(withoutContacts().read, camera.Aperture)
		if err != nil || value != "implicit auto" || len(choices) != 0 {
			t.Errorf("got %q, %q, %v, want no choices", value, choices, err)
		}
	})
	for _, mode := range []string{"AV", "Bulb", "Green", ""} {
		t.Run("dial on "+mode, func(t *testing.T) {
			c := newTestCamera()
			c.values["autoexposuremode"] = mode
			value, choices, err := setting(c.read, camera.Shutter)
			onlyError(t, err, camera.ErrNotManual)
			if err.Error() != "the mode dial is not on M" {
				t.Errorf("got %q", err)
			}
			if value != "" || choices != nil {
				t.Errorf("got %q, %q and an error", value, choices)
			}
		})
	}
	for _, name := range []string{"autoexposuremode", "aperture"} {
		t.Run("no "+name, func(t *testing.T) {
			c := newTestCamera()
			c.failRead = name
			value, choices, err := setting(c.read, camera.Aperture)
			onlyError(t, err, nil)
			if !errors.Is(err, errTestRead) || value != "" || choices != nil {
				t.Errorf("got %q, %q, %v", value, choices, err)
			}
		})
	}
	t.Run("unknown setting", func(t *testing.T) {
		_, _, err := setting(newTestCamera().read, "zoom")
		onlyError(t, err, nil)
		if err.Error() != `unknown setting "zoom"` {
			t.Errorf("got %q", err)
		}
	})
}

func TestSetSetting(t *testing.T) {
	for _, tt := range []struct {
		setting camera.Setting
		value   string
		write   string
	}{
		{camera.ISO, "12800", "iso=12800"},
		{camera.Shutter, "1/60", "shutterspeed=1/60"},
		{camera.Shutter, "0.5", "shutterspeed=0.5"},
		{camera.Shutter, "10.3", "shutterspeed=10.3"},
		{camera.Shutter, "2", "shutterspeed=2"},
		{camera.Shutter, "1/4000", "shutterspeed=1/4000"},
		{camera.Aperture, "4", "aperture=4"},
	} {
		c := newTestCamera()
		if err := setSetting(c.read, c.write, tt.setting, tt.value); err != nil {
			t.Errorf("%s to %q: %v", tt.setting, tt.value, err)
		}
		if !slices.Equal(c.writes, []string{tt.write}) {
			t.Errorf("%s to %q: wrote %q, want %q", tt.setting, tt.value, c.writes, tt.write)
		}
	}

	for _, tt := range []struct {
		setting camera.Setting
		value   string
	}{
		{camera.Shutter, "bulb"},
		{camera.Shutter, "1/8000"}, // libgphoto2 has a name for it, the T3i stops at 1/4000
		{camera.Shutter, ""},
		{camera.ISO, "Auto"},
		{camera.Aperture, "2.8"}, // wider than the lens
	} {
		c := newTestCamera()
		err := setSetting(c.read, c.write, tt.setting, tt.value)
		onlyError(t, err, camera.ErrNotOffered)
		if want := fmt.Sprintf("the camera does not offer that value: %s %q", tt.setting, tt.value); err.Error() != want || c.writes != nil {
			t.Errorf("got %q, wrote %q, want %q and no write", err, c.writes, want)
		}
	}
	t.Run("lens without contacts", func(t *testing.T) {
		c := withoutContacts()
		onlyError(t, setSetting(c.read, c.write, camera.Aperture, "implicit auto"), camera.ErrNotOffered)
		if c.writes != nil {
			t.Errorf("wrote %q", c.writes)
		}
	})

	t.Run("dial on TV", func(t *testing.T) {
		c := newTestCamera()
		c.values["autoexposuremode"] = "TV"
		onlyError(t, setSetting(c.read, c.write, camera.Aperture, "4"), camera.ErrNotManual)
		if c.writes != nil {
			t.Errorf("wrote %q", c.writes)
		}
	})
	t.Run("the camera refuses", func(t *testing.T) {
		c := newTestCamera()
		c.writeErr = gpError("set iso", -1)
		err := setSetting(c.read, c.write, camera.ISO, "200")
		onlyError(t, err, nil)
		if !errors.Is(err, c.writeErr) {
			t.Errorf("got %v", err)
		}
	})
}

func TestUseRAW(t *testing.T) {
	c := newTestCamera()
	if err := useRAW(c.read, c.write); err != nil || c.writes != nil {
		t.Errorf("already RAW: %v, wrote %q", err, c.writes)
	}

	c.values["imageformat"] = "RAW + Large Fine JPEG"
	if err := useRAW(c.read, c.write); err != nil || !slices.Equal(c.writes, []string{"imageformat=RAW"}) {
		t.Errorf("RAW and JPEG: %v, wrote %q", err, c.writes)
	}

	t.Run("the camera refuses", func(t *testing.T) {
		c := newTestCamera()
		c.values["imageformat"] = "Large Fine JPEG"
		c.writeErr = gpError("set imageformat", -52)
		err := useRAW(c.read, c.write)
		onlyError(t, err, camera.ErrDisconnected)
		want := "could not set the camera to RAW: " + c.writeErr.Error()
		if err.Error() != want {
			t.Errorf("got %q, want %q", err, want)
		}
	})
	t.Run("no such setting", func(t *testing.T) {
		c := newTestCamera()
		c.failRead = "imageformat"
		err := useRAW(c.read, c.write)
		onlyError(t, err, nil)
		if err.Error() != "could not set the camera to RAW: read failed" || c.writes != nil {
			t.Errorf("got %q, wrote %q", err, c.writes)
		}
	})
}

// There is no camera, so every call that asks it fails.
func TestSettingWithoutCamera(t *testing.T) {
	d := unopened(t)
	defer d.Close()
	wantStart := func(err error, start string) {
		t.Helper()
		onlyError(t, err, nil)
		if !strings.HasPrefix(err.Error(), start) {
			t.Errorf("got %q, want it to start with %q", err, start)
		}
	}

	value, choices, err := d.Setting(camera.ISO)
	wantStart(err, "read autoexposuremode: ")
	if value != "" || choices != nil {
		t.Errorf("got %q, %q and an error", value, choices)
	}
	wantStart(d.SetSetting(camera.ISO, "200"), "read autoexposuremode: ")
	wantStart(d.setConfig("iso", "200"), "set iso: ")
}

// TestSettings needs a T3i on USB with the mode dial on M, and
// COINBENCH_CAMERA=open. It changes the settings and puts them back.
func TestSettings(t *testing.T) {
	if useUSB(t) != "open" {
		t.Skip("COINBENCH_CAMERA is not open")
	}
	cam, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	old := map[camera.Setting]string{}
	t.Cleanup(func() {
		for s, value := range old {
			if err := cam.SetSetting(s, value); err != nil {
				t.Errorf("put %s back to %s: %v", s, value, err)
			}
		}
		cam.Close()
	})
	// Only a new connection asks the camera. An open one repeats what it sent.
	reconnect := func() {
		t.Helper()
		if err := cam.Close(); err != nil {
			t.Fatal(err)
		}
		again, err := Open()
		if err != nil {
			t.Fatal(err)
		}
		cam = again
	}

	// The next Open() has to undo this. The name of a JPEG format depends on
	// the version of libgphoto2, so take the camera's first one.
	_, formats, err := cam.(*driver).config("imageformat")
	if err != nil || len(formats) == 0 || formats[0] == "RAW" {
		t.Fatalf("the image formats are %q, %v, want a JPEG one first", formats, err)
	}
	if err := cam.(*driver).setConfig("imageformat", formats[0]); err != nil {
		t.Fatal(err)
	}
	reconnect()

	next := map[camera.Setting]string{}
	for _, s := range []camera.Setting{camera.ISO, camera.Shutter, camera.Aperture} {
		value, choices, err := cam.Setting(s)
		if err != nil {
			t.Fatalf("%s: %v", s, err)
		}
		t.Logf("%s is %s of %q", s, value, choices)
		// The aperture's choices depend on the lens.
		if name := configNames[s]; s != camera.Aperture {
			if _, all, err := cam.(*driver).config(name); err != nil || !slices.Equal(all, t3iLists[name]) {
				t.Errorf("%s has the choices %q, %v, want %q", name, all, err, t3iLists[name])
			}
		}
		i := slices.Index(choices, value)
		if i < 0 {
			t.Fatalf("%s is %q, which is not one of the choices", s, value)
		}
		old[s] = value
		next[s] = choices[(i+1)%len(choices)]
		start := time.Now()
		if err := cam.SetSetting(s, next[s]); err != nil {
			t.Fatalf("%s to %s: %v", s, next[s], err)
		}
		t.Logf("%s set to %s in %v", s, next[s], time.Since(start).Round(time.Millisecond))
	}

	// Not with Open(), which would set RAW again and then read back its own value.
	if err := cam.Close(); err != nil {
		t.Fatal(err)
	}
	d, err := newDriver()
	if err != nil {
		t.Fatal(err)
	}
	if err := d.connect(); err != nil {
		d.Close()
		t.Fatal(err)
	}
	cam = d
	if format, _, err := d.config("imageformat"); format != "RAW" || err != nil {
		t.Errorf("the image format is %q, %v in a new connection, want RAW", format, err)
	}
	for s, want := range next {
		if value, _, err := cam.Setting(s); value != want || err != nil {
			t.Errorf("%s is %q, %v in a new connection, want %s", s, value, err, want)
		}
	}

	// Between two live view frames.
	if _, err := cam.LiveViewFrame(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := cam.SetSetting(camera.Shutter, old[camera.Shutter]); err != nil {
		t.Errorf("during live view: %v", err)
	}
	t.Logf("the shutter was set back in %v during live view", time.Since(start).Round(time.Millisecond))
	if _, err := cam.LiveViewFrame(); err != nil {
		t.Errorf("the frame after it: %v", err)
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
