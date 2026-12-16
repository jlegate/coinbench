package gphoto

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"image"
	"image/jpeg"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jlegate/coinbench/internal/calibrate"
	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/raw"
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
	camera.ErrNotReady,
	camera.ErrNotConfirmed,
	camera.ErrMaybeOn,
	camera.ErrNotManual,
	camera.ErrNotOffered,
	camera.ErrLiveViewOff,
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

const (
	// What the page shows for a change that a busy camera didn't take.
	tryAgainText = "the camera is not ready, try again (libgphoto2 error -110)"
	// What it shows elsewhere, after what was being done.
	notReady = "the camera is not ready: libgphoto2 error -110: I/O in progress"
)

// wantError is onlyError() with the whole text.
func wantError(t *testing.T, err, want error, text string) {
	t.Helper()
	onlyError(t, err, want)
	if err.Error() != text {
		t.Errorf("got %q, want %q", err, text)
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
		{-110, camera.ErrNotReady, "I/O in progress"},
		{-10, nil, "Timeout reading from or writing to the port"},
		{-34, nil, "Error reading from the port"},
		{-35, nil, "Error writing to the port"},
		{-105, nil, "Unknown model"},
		{-108, nil, "File not found"},
	}
	for _, tt := range tests {
		t.Run(fmt.Sprint(tt.rc), func(t *testing.T) {
			err := gpError("open the camera", tt.rc)
			onlyError(t, err, tt.want)
			if got := errors.Is(err, errNoAnswer); got != (tt.rc == -10) {
				t.Errorf("errors.Is(%q, errNoAnswer) = %v", err, got)
			}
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
	onlyError(t, d.SetMagnification(1, 0, 0), camera.ErrClosed)
	_, err = d.TakePhoto()
	onlyError(t, err, camera.ErrClosed)
	wantView(t, d, whole)
}

// There is no camera, so every call that asks it fails. Close() tries the stop
// for a while, which takes no real time in here.
func TestCloseAfterFailedFrame(t *testing.T) {
	for _, reports := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) { closeAfterFailedFrame(t, reports) })
	}
}

func closeAfterFailedFrame(t *testing.T, reports bool) {
	d := unopened(t)
	d.reports = reports
	frame, err := d.LiveViewFrame()
	onlyError(t, err, nil)
	if frame != nil {
		t.Error("got a frame and an error")
	}
	if !strings.HasPrefix(err.Error(), "get a live view frame: ") {
		t.Errorf("got %q, want it to say what failed", err)
	}
	// The failed call may have turned live view on, so now this asks. After a
	// first call that failed, libgphoto2 answers all others with -110.
	wantError(t, d.StopLiveView(), camera.ErrNotReady, "stop live view: "+notReady)

	start := time.Now()
	wantError(t, d.Close(), camera.ErrNotReady, mayBeOn+"stop live view: "+notReady)
	if took := time.Since(start); took < time.Second {
		t.Errorf("Close gave up after %v", took)
	}
	if err := d.Close(); err != nil {
		t.Errorf("Close 2: %v", err)
	}
	wantClosed(t, d)
}

const mayBeOn = "live view may still be on, switch the camera off and on: "

// stopCamera is a camera with live view, behind the real log. Like libgphoto2,
// it logs what the camera has reported when the next call fetches it, and keeps
// a copy of output that an accepted stop turns Off.
type stopCamera struct {
	t       *testing.T
	log     *driver
	on      bool
	copy    string
	waiting []string  // reports not fetched yet
	late    time.Time // if set, when it reports that live view is off
	calls   string    // each stop as s and each read as r

	stops  []int // libgphoto2's results for the first stops, then 0
	reads  []int // and for the first reads
	report func(stops int) []string
}

// says is a report with output at value, as libgphoto2 2.5.27 words it.
func says(value int) string {
	return fmt.Sprintf("event 0: currentvalue of d1b0 is %d", value)
}

// newStopCamera returns a camera and a driver with live view on. It reports Off
// after a stop, if live view was on.
func newStopCamera(t *testing.T) (*stopCamera, *driver) {
	c := &stopCamera{
		t:    t,
		log:  unopened(t),
		on:   true,
		copy: "PC",
	}
	c.report = func(int) []string {
		if !c.on {
			return nil
		}
		return []string{says(0)}
	}
	t.Cleanup(func() { c.log.Close() })
	return c, &driver{
		live:    true,
		reports: true,
		zoom:    5,
	}
}

// say makes libgphoto2 log text, see TestKeptLines().
func say(t *testing.T, d *driver, text string) {
	t.Helper()
	if _, _, err := d.download("/", text+" "); err == nil {
		t.Fatal("got a file without a camera")
	}
}

func (c *stopCamera) fetch() {
	if !c.late.IsZero() && time.Now().After(c.late) {
		c.waiting = append(c.waiting, says(0))
		c.late = time.Time{}
	}
	for _, line := range c.waiting {
		say(c.t, c.log, line)
		if line == says(0) {
			c.copy = "Off"
		}
	}
	c.waiting = nil
}

func next(results *[]int) int {
	if len(*results) == 0 {
		return 0
	}
	rc := (*results)[0]
	*results = (*results)[1:]
	return rc
}

func (c *stopCamera) stop() error {
	c.calls += "s"
	c.fetch() // before it sends, as set_config() does
	if rc := next(&c.stops); rc < 0 {
		return gpError("stop live view", rc)
	}
	c.waiting = c.report(strings.Count(c.calls, "s"))
	c.on = false
	c.copy = "Off"
	return nil
}

func (c *stopCamera) read(name string) (string, []string, error) {
	c.calls += "r"
	if name != "output" {
		c.t.Errorf("read %s", name)
	}
	c.fetch()
	if rc := next(&c.reads); rc < 0 {
		return "", nil, gpError("read output", rc)
	}
	return c.copy, nil, nil
}

// wantOff checks what the driver knows after a stop.
func wantOff(t *testing.T, d *driver, live, unsure bool) {
	t.Helper()
	if d.live != live || d.unsure != unsure {
		t.Errorf("live %v, unsure %v, want %v, %v", d.live, d.unsure, live, unsure)
	}
	if !live {
		wantView(t, d, whole)
	}
}

func TestStopForGood(t *testing.T) {
	const unset = "the camera did not report that live view is off"
	silent := func(int) []string { return nil }
	always := func(rc int) []int { return slices.Repeat([]int{rc}, 100) }
	gone := gpError("stop live view", -52).Error()
	for _, tt := range []struct {
		name    string
		setup   func(c *stopCamera, d *driver)
		calls   string
		wantErr string
		live    bool
		unsure  bool
	}{
		{"off at once", func(c *stopCamera, d *driver) {}, "rsr", "", false, false},
		{"reported as 2.5.33 does", func(c *stopCamera, d *driver) {
			c.report = func(int) []string { return []string{"    prop d1b0 value == 0x00000000 (u32)"} }
		}, "rsr", "", false, false},
		{"busy, then off", func(c *stopCamera, d *driver) { c.stops = []int{-110, -110} }, "rsrsrsr", "", false, false},
		{"refused, then off", func(c *stopCamera, d *driver) { c.stops = []int{-1} }, "rsrsr", "", false, false},
		{"still on, then off", func(c *stopCamera, d *driver) {
			c.report = func(stops int) []string { return []string{says(2 - 2*(stops/2))} }
		}, "rsrrsr", "", false, false},
		{"on and off again", func(c *stopCamera, d *driver) {
			c.report = func(int) []string { return []string{says(2), says(0)} }
		}, "rsr", "", false, false},
		{"a report that comes late", func(c *stopCamera, d *driver) {
			c.report = func(int) []string {
				c.late = time.Now().Add(50 * time.Millisecond)
				return nil
			}
		}, "rsrr", "", false, false},
		{"a first read that fails", func(c *stopCamera, d *driver) { c.reads = []int{-7} }, "rsr", "", false, false},
		{"reported by a read that fails", func(c *stopCamera, d *driver) { c.reads = []int{0, -110} }, "rsr", "", false, false},

		// libgphoto2's own copy of output says Off all the same.
		{"nothing is reported", func(c *stopCamera, d *driver) { c.report = silent },
			strings.Repeat("rsr", 21), mayBeOn + unset, false, true},
		{"reported on", func(c *stopCamera, d *driver) {
			c.report = func(int) []string { return []string{says(2)} }
		}, strings.Repeat("rsr", 21), mayBeOn + unset, false, true},
		{"a broken report", func(c *stopCamera, d *driver) {
			c.report = func(int) []string { return []string{"event 0: currentvalue of d1b0 is"} }
		}, strings.Repeat("rsr", 21), mayBeOn + unset, false, true},
		{"reported off before the stop", func(c *stopCamera, d *driver) {
			// Live view came on again, and that is all that is fetched first.
			c.waiting = []string{says(0), says(2)}
			c.copy = "PC"
			c.fetch()
			c.waiting = []string{says(0)}
			d.unsure = true
			c.report = silent
		}, strings.Repeat("rsr", 21), mayBeOn + unset, false, true},
		{"always busy", func(c *stopCamera, d *driver) { c.stops = always(-110) },
			strings.Repeat("rs", 21), mayBeOn + "stop live view: " + notReady, true, false},

		{"gone at the stop", func(c *stopCamera, d *driver) { c.stops = always(-52) }, "rs", gone, true, false},
		{"busy, then gone", func(c *stopCamera, d *driver) { c.stops = []int{-110, -52} }, "rsrs", gone, true, false},
		{"gone before the stop", func(c *stopCamera, d *driver) { c.reads = always(-52) },
			"r", gpError("read output", -52).Error(), true, false},
		{"no answer before the stop", func(c *stopCamera, d *driver) { c.reads = always(-10) },
			"r", mayBeOn + gpError("read output", -10).Error(), true, false},
		{"no answer to the stop", func(c *stopCamera, d *driver) { c.stops = always(-10) },
			"rs", mayBeOn + gpError("stop live view", -10).Error(), true, false},
		{"gone after the stop", func(c *stopCamera, d *driver) {
			c.report = silent
			c.reads = []int{0, -52}
		}, "rsr", gpError("read output", -52).Error(), false, true},
		{"no answer after the stop", func(c *stopCamera, d *driver) {
			c.report = silent
			c.reads = []int{0, -10}
		}, "rsr", mayBeOn + gpError("read output", -10).Error(), false, true},

		// The first frame failed. The camera reports nothing, as nothing changes.
		{"live view never came on", func(c *stopCamera, d *driver) {
			c.on = false
			c.copy = "Off"
		}, "rs", "", false, false},
		// An earlier stop wrote that Off, so it proves nothing.
		{"live view never came on after an unsure stop", func(c *stopCamera, d *driver) {
			c.on = false
			c.copy = "Off"
			d.unsure = true
		}, strings.Repeat("rsr", 21), mayBeOn + unset, false, true},

		// Without reports the stop's own answer counts and nothing is read.
		{"no reports", func(c *stopCamera, d *driver) { d.reports = false }, "s", "", false, false},
		{"no reports, busy at first", func(c *stopCamera, d *driver) {
			d.reports = false
			c.stops = []int{-110}
		}, "ss", "", false, false},
		{"no reports, always refused", func(c *stopCamera, d *driver) {
			d.reports = false
			c.stops = always(-1)
		}, strings.Repeat("s", 21), mayBeOn + gpError("stop live view", -1).Error(), true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, d := newStopCamera(t)
				tt.setup(c, d)
				start := time.Now()
				err := d.stopForGood(c.stop, c.read)
				if tt.wantErr == "" && err != nil || tt.wantErr != "" && (err == nil || err.Error() != tt.wantErr) {
					t.Errorf("got the error %v, want %q", err, tt.wantErr)
				}
				if c.calls != tt.calls {
					t.Errorf("made the calls %s, want %s", c.calls, tt.calls)
				}
				wantOff(t, d, tt.live, tt.unsure)
				if took := time.Since(start); took > stopLimit {
					t.Errorf("it took %v", took)
				}
			})
		})
	}

	t.Run("slow calls", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			_, d := newStopCamera(t)
			d.reports = false
			start := time.Now()
			err := d.stopForGood(func() error {
				time.Sleep(200 * time.Millisecond)
				return gpError("stop live view", -110)
			}, nil)
			onlyError(t, err, camera.ErrNotReady)
			if took := time.Since(start); took < 1500*time.Millisecond || took > 2200*time.Millisecond {
				t.Errorf("it took %v, want about 2 s", took)
			}
		})
	})
}

// The session stops live view when nobody watches, and calls again as long as
// it gets ErrNotConfirmed. The camera is closed some time later.
func TestStopBeforeClose(t *testing.T) {
	const unset = mayBeOn + "the camera did not report that live view is off"
	silent := func(int) []string { return nil }
	second := func(stops int) []string {
		if stops == 1 {
			return nil
		}
		return []string{says(0)}
	}
	five := strings.Repeat("rsr", 5)
	for _, tt := range []struct {
		name    string
		setup   func(c *stopCamera)
		wait    func(c *stopCamera) // between two calls
		tries   int
		stops   string // the calls of all tries
		unsure  bool
		close   string // the calls at close, if there is anything to do
		wantErr string
	}{
		{"confirmed", func(c *stopCamera) {}, nil, 1, "rsr", false, "", ""},
		{"confirmed by the second stop", func(c *stopCamera) { c.report = second }, nil, 2, "rsrrsr", false, "", ""},
		{"reported late", func(c *stopCamera) { c.report = silent },
			func(c *stopCamera) { c.waiting = []string{says(0)} }, 2, "rsrr", false, "", ""},
		{"a read that fails", func(c *stopCamera) {
			c.report = second
			c.reads = []int{0, -7}
		}, nil, 2, "rsrrsr", false, "", ""},
		{"never confirmed", func(c *stopCamera) { c.report = silent }, nil, 5, five, true,
			strings.Repeat("rsr", 21), unset},
		{"refused from the second try on", func(c *stopCamera) {
			c.report = silent
			c.stops = append([]int{0}, slices.Repeat([]int{-110}, 100)...)
		}, nil, 5, "rsrrsrsrsrs", true, strings.Repeat("rs", 21), mayBeOn + "stop live view: " + notReady},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				c, d := newStopCamera(t)
				tt.setup(c)
				start := time.Now()
				for try := 1; ; try++ {
					err := d.stopLiveView(c.stop, c.read)
					if (err == nil) != (try == tt.tries) || err != nil && !errors.Is(err, camera.ErrNotConfirmed) {
						t.Fatalf("try %d: got %v", try, err)
					}
					wantOff(t, d, false, err != nil || tt.unsure)
					if err == nil {
						break
					}
					if tt.wait != nil {
						tt.wait(c)
					}
				}
				if took := time.Since(start); took != 0 || c.calls != tt.stops {
					t.Errorf("made the calls %s and waited %v, want %s and no wait", c.calls, took, tt.stops)
				}
				if !tt.unsure {
					return
				}

				err := d.stopForGood(c.stop, c.read)
				if err == nil || err.Error() != tt.wantErr {
					t.Errorf("got the error %v, want %q", err, tt.wantErr)
				}
				if got := strings.TrimPrefix(c.calls, tt.stops); got != tt.close {
					t.Errorf("closing made the calls %s, want %s", got, tt.close)
				}
				wantOff(t, d, false, true)
			})
		})
	}

	// Here too Close() needs only one more stop.
	t.Run("confirmed at close", func(t *testing.T) {
		c, d := newStopCamera(t)
		d.live = false
		d.unsure = true
		if err := d.stopForGood(c.stop, c.read); err != nil || c.calls != "rsr" {
			t.Errorf("got %v after the calls %s", err, c.calls)
		}
		wantOff(t, d, false, false)
	})
	t.Run("live view was on again in between", func(t *testing.T) {
		c, d := newStopCamera(t)
		c.report = silent
		for range 2 {
			for range maxStops - 1 {
				onlyError(t, d.stopLiveView(c.stop, c.read), camera.ErrNotConfirmed)
			}
			d.live = true
		}
	})
	// The reason is passed on, not hidden behind ErrNotConfirmed.
	t.Run("gone or silent after the stop", func(t *testing.T) {
		for _, tt := range []struct {
			rc   int
			want error
			text string
		}{
			{-52, camera.ErrDisconnected, ""},
			{-10, camera.ErrMaybeOn, "live view may still be on: "},
		} {
			c, d := newStopCamera(t)
			c.report = silent
			c.reads = []int{0, tt.rc}
			text := tt.text + gpError("read output", tt.rc).Error()
			wantError(t, d.stopLiveView(c.stop, c.read), tt.want, text)
			wantOff(t, d, false, true)

			// Only at the second try.
			c, d = newStopCamera(t)
			c.report = silent
			c.reads = []int{0, 0, tt.rc}
			wantError(t, d.stopLiveView(c.stop, c.read), camera.ErrNotConfirmed, "the camera did not report that live view is off")
			wantError(t, d.stopLiveView(c.stop, c.read), tt.want, text)
			if c.calls != "rsrr" {
				t.Errorf("%d: made the calls %s", tt.rc, c.calls)
			}
			wantOff(t, d, false, true)
		}
	})
	// Live view is on, so here the session has to try again.
	t.Run("no answer to the stop", func(t *testing.T) {
		c, d := newStopCamera(t)
		c.stops = []int{-10}
		err := d.stopLiveView(c.stop, c.read)
		wantError(t, err, nil, gpError("stop live view", -10).Error())
		wantOff(t, d, true, false)
	})
	// A stop that the camera refused leaves live view on. The session tries
	// again without end.
	t.Run("refused", func(t *testing.T) {
		c, d := newStopCamera(t)
		c.stops = slices.Repeat([]int{-110}, 2*maxStops)
		for range 2 * maxStops {
			wantError(t, d.stopLiveView(c.stop, c.read), camera.ErrNotReady, "stop live view: "+notReady)
			if !d.live || d.unsure {
				t.Errorf("live %v, unsure %v", d.live, d.unsure)
			}
		}
	})
}

// Close() asks the camera exactly when live view may be on. There is none here,
// so it can only fail then.
func TestCloseAsksWhenUnsure(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for _, tt := range []struct{ live, unsure, want bool }{
			{false, false, false},
			{true, false, true},
			{false, true, true},
		} {
			d := unopened(t)
			d.reports = true
			d.live = tt.live
			d.unsure = tt.unsure
			if err := d.StopLiveView(); (err != nil) != tt.want {
				t.Errorf("live %v, unsure %v: StopLiveView() gave %v", tt.live, tt.unsure, err)
			}
			err := d.Close()
			if got := err != nil && strings.HasPrefix(err.Error(), mayBeOn); got != tt.want {
				t.Errorf("live %v, unsure %v: got %v", tt.live, tt.unsure, err)
			}
			wantClosed(t, d)
		}
	})
}

// Two can listen at once, as they do while connecting. libgphoto2 logs the name
// of a file that it is asked about, also without a camera.
func TestKeptLines(t *testing.T) {
	d := unopened(t)
	defer d.Close()
	log := func(text string) {
		t.Helper()
		say(t, d, text)
	}
	const (
		size = "d1d3 size=5184x3456"
		on   = "prop d1b0 value == 0x00000002 (u32)"
		off  = "prop d1b0 value == 0x00000000 (u32)"
	)
	wantLines := func(when string, focus, output keptLine, wantFocus, wantOutput string) {
		t.Helper()
		if got := focus.text(); !strings.Contains(got, wantFocus) || (got == "") != (wantFocus == "") {
			t.Errorf("%s: the focus line is %q, want %q", when, got, wantFocus)
		}
		if got := output.text(); !strings.Contains(got, wantOutput) || (got == "") != (wantOutput == "") {
			t.Errorf("%s: the output line is %q, want %q", when, got, wantOutput)
		}
	}

	focus := logFocus()
	output := logOutput()
	wantLines("at first", focus, output, "", "")
	log("IMG_0001.CR2")
	wantLines("after another line", focus, output, "", "")
	log(on)
	log(size)
	log(size + " again")
	log(says(0)) // the other wording
	wantLines("with both", focus, output, size+" '", says(0))
	if !output.off() {
		t.Errorf("%q isn't taken for off", output.text())
	}
	output.clear()
	wantLines("after clear()", focus, output, size+" '", "")
	if output.off() {
		t.Error("off without a line")
	}
	log(off)
	wantLines("with a new line", focus, output, size+" '", off)
	focus.stop()

	// The other one goes on, and one that starts now gets what comes now.
	log(on)
	later := logFocus()
	log(size)
	wantLines("with the first one stopped", later, output, size, on)
	output.stop()
	log(off)
	wantLines("with no output", later, later, size, size)
	later.stop()
}

func TestOutputReport(t *testing.T) {
	for _, tt := range []struct {
		line string
		want uint64
		ok   bool
	}{
		{"event 0: currentvalue of d1b0 is 0", 0, true},
		{"event 40: currentvalue of d1b0 is 2", 2, true},
		{"event 0: currentvalue of d1b0 is a", 10, true},
		{"event 0: currentvalue of d1b0 is 0 and more", 0, true},
		{"    prop d1b0 value == 0x00000000 (u32)", 0, true},
		{"    prop d1b0 value == 0x00000002 (u32)", 2, true},
		{"", 0, false},
		{"event 0: currentvalue of d1b0 is ", 0, false},
		{"event 0: currentvalue of d1b0 is off", 0, false},
		{"event 0: currentvalue of d1b1 is 0", 0, false},
		{"    prop d1b0 value == ", 0, false},
		{"    prop d1b0 value == 0x (u32)", 0, false},
		{"event 40: EOS prop d1b0 (EOS_EVFOutputDevice) info record, datasize is 4", 0, false},
	} {
		if got, ok := outputReport(tt.line); got != tt.want || ok != tt.ok {
			t.Errorf("%q: got %d, %v, want %d, %v", tt.line, got, ok, tt.want, tt.ok)
		}
	}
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
	"capturetarget":    {"Internal RAM", "Memory card"},
	"focusmode":        {"One Shot", "AI Focus", "AI Servo"},
}

// testCamera stands in for the camera's settings and for libgphoto2's calls
// for a photo. It starts as the T3i was, with the lens on MF.
type testCamera struct {
	values   map[string]string
	choices  map[string][]string
	failRead string // the name whose read fails
	writeErr error
	writes   []string // and the calls for a photo

	folder      string // where capture() says the photo is
	name        string
	photo       []byte
	size        uint64 // what the camera announced
	captureErr  error
	downloadErr error
}

func newTestCamera() *testCamera {
	return &testCamera{
		values: map[string]string{
			"iso":              "100",
			"shutterspeed":     "1/13",
			"aperture":         "8",
			"imageformat":      "RAW",
			"autoexposuremode": "Manual",
			"capturetarget":    "Internal RAM",
			"focusmode":        "Manual",
		},
		choices: maps.Clone(t3iLists),
		folder:  "/",
		name:    "capt0000.cr2",
		photo:   []byte("II*\x00 a photo"),
		size:    12,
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

func (c *testCamera) capture() (string, string, error) {
	c.writes = append(c.writes, "capture")
	if c.captureErr != nil {
		return "", "", c.captureErr
	}
	return c.folder, c.name, nil
}

func (c *testCamera) download(folder, name string) ([]byte, uint64, error) {
	c.writes = append(c.writes, "download "+folder+" "+name)
	if c.downloadErr != nil {
		return nil, 0, c.downloadErr
	}
	return slices.Clone(c.photo), c.size, nil
}

func (c *testCamera) remove(folder, name string) {
	c.writes = append(c.writes, "remove "+folder+" "+name)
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
		if !errors.Is(err, c.writeErr) || len(c.writes) != 1 {
			t.Errorf("got %v, wrote %q", err, c.writes)
		}
	})
	t.Run("busy at first", func(t *testing.T) {
		shortBusyWait(t)
		c := newTestCamera()
		err := setSetting(c.read, busyFirst(c, 2), camera.ISO, "200")
		if err != nil || !slices.Equal(c.writes, slices.Repeat([]string{"iso=200"}, 3)) || c.values["iso"] != "200" {
			t.Errorf("got %v, wrote %q, iso is %q", err, c.writes, c.values["iso"])
		}
	})
	t.Run("always busy", func(t *testing.T) {
		shortBusyWait(t)
		c := newTestCamera()
		err := setSetting(c.read, busyFirst(c, always), camera.ISO, "200")
		onlyError(t, err, camera.ErrNotReady)
		if err.Error() != "set iso: "+notReady || !slices.Equal(c.writes, slices.Repeat([]string{"iso=200"}, 5)) || c.values["iso"] != "100" {
			t.Errorf("got %q, wrote %q, iso is %q", err, c.writes, c.values["iso"])
		}
	})
	t.Run("never sent to a busy camera", func(t *testing.T) {
		c := newTestCamera()
		onlyError(t, setSetting(c.read, busyFirst(c, always), camera.ISO, "Auto"), camera.ErrNotOffered)
		c.values["autoexposuremode"] = "TV"
		onlyError(t, setSetting(c.read, busyFirst(c, always), camera.ISO, "200"), camera.ErrNotManual)
		if c.writes != nil {
			t.Errorf("wrote %q", c.writes)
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
	t.Run("busy", func(t *testing.T) {
		shortBusyWait(t)
		c := newTestCamera()
		c.values["imageformat"] = "Large Fine JPEG"
		err := useRAW(c.read, busyFirst(c, 1))
		if err != nil || !slices.Equal(c.writes, []string{"imageformat=RAW", "imageformat=RAW"}) || c.values["imageformat"] != "RAW" {
			t.Errorf("once: %v, wrote %q, the format is %q", err, c.writes, c.values["imageformat"])
		}

		c = newTestCamera()
		c.values["imageformat"] = "Large Fine JPEG"
		err = useRAW(c.read, busyFirst(c, always))
		onlyError(t, err, camera.ErrNotReady)
		if want := "could not set the camera to RAW: set imageformat: " + notReady; err.Error() != want || len(c.writes) != 5 {
			t.Errorf("always: got %q, wrote %q, want %q", err, c.writes, want)
		}

		c = newTestCamera()
		if err := useRAW(c.read, busyFirst(c, always)); err != nil || c.writes != nil {
			t.Errorf("already RAW: %v, wrote %q", err, c.writes)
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

// The T3i's choices for aspectratio, in its order.
var t3iRatios = []string{"3:2", "4:3", "16:9", "1:1"}

func TestMatchingRatio(t *testing.T) {
	t3i := image.Pt(5184, 3456)
	for _, tt := range []struct {
		choices []string
		sensor  image.Point
		want    string
	}{
		{t3iRatios, t3i, "3:2"},
		{[]string{"1:1", "16:9", "4:3", "3:2"}, t3i, "3:2"},
		{t3iRatios, image.Pt(5183, 3456), "3:2"},
		{t3iRatios, image.Pt(4608, 3456), "4:3"},
		{t3iRatios, image.Pt(6000, 4000), "3:2"},
		{t3iRatios, image.Pt(1920, 1080), "16:9"},
		// Within 1 percent, and just over.
		{t3iRatios, image.Pt(1515, 1000), "3:2"},
		{t3iRatios, image.Pt(1486, 1000), "3:2"},
		{t3iRatios, image.Pt(1516, 1000), ""},
		{t3iRatios, image.Pt(1485, 1000), ""},
		// Equal ones: the first wins. Near ones: the nearest wins.
		{[]string{"6:4", "3:2"}, t3i, "6:4"},
		{[]string{"3:2", "301:200"}, image.Pt(3010, 2000), "301:200"},
		{[]string{"301:200", "3:2"}, t3i, "3:2"},
		// No shape near enough, such as about 1.42.
		{t3iRatios, image.Pt(4970, 3500), ""},
		{[]string{"4:3", "16:9", "1:1"}, t3i, ""},
		{nil, t3i, ""},
		{[]string{"1.6x", "", "3:0", "0:2", "a:b", "3:2:1", "-3:-2", ":", "3:", ":2"}, t3i, ""},
		// No size.
		{t3iRatios, image.Point{}, ""},
		{t3iRatios, image.Pt(5184, 0), ""},
		{t3iRatios, image.Pt(0, 3456), ""},
		{t3iRatios, image.Pt(-3, -2), ""},
	} {
		got, ok := matchingRatio(tt.choices, tt.sensor)
		if got != tt.want || ok != (tt.want != "") {
			t.Errorf("%q at %v: got %q, %v, want %q", tt.choices, tt.sensor, got, ok, tt.want)
		}
	}
}

// shortBusyWait makes writeWhenReady() wait 1 ms for the test.
func shortBusyWait(t *testing.T) {
	t.Helper()
	old := busyWait
	busyWait = time.Millisecond
	t.Cleanup(func() { busyWait = old })
}

// busyFirst writes to c, but answers busy the first n times.
func busyFirst(c *testCamera, n int) writeFunc {
	return func(name, value string) error {
		if n == 0 {
			return c.write(name, value)
		}
		n--
		c.writes = append(c.writes, name+"="+value)
		return gpError("set "+name, -110)
	}
}

// busyOn is busyFirst() for one setting. Writes of any other go through.
func busyOn(c *testCamera, setting string, n int) writeFunc {
	busy := busyFirst(c, n)
	return func(name, value string) error {
		if name != setting {
			return c.write(name, value)
		}
		return busy(name, value)
	}
}

const always = 1 << 30

func TestWriteWhenReady(t *testing.T) {
	shortBusyWait(t)
	for busy := range busyTries {
		c := newTestCamera()
		start := time.Now()
		err := writeWhenReady(busyFirst(c, busy), "iso", "200")
		took := time.Since(start)
		if err != nil || len(c.writes) != busy+1 || c.values["iso"] != "200" {
			t.Errorf("busy %d times: %v, wrote %q, iso is %q", busy, err, c.writes, c.values["iso"])
		}
		if took < time.Duration(busy)*busyWait {
			t.Errorf("busy %d times: took %v, want at least %v", busy, took, time.Duration(busy)*busyWait)
		}
	}

	t.Run("always busy", func(t *testing.T) {
		c := newTestCamera()
		err := writeWhenReady(busyFirst(c, busyTries+1), "iso", "200")
		onlyError(t, err, camera.ErrNotReady)
		if want := "set iso: " + notReady; err.Error() != want {
			t.Errorf("got %q, want %q", err, want)
		}
		if len(c.writes) != 5 || c.values["iso"] != "100" {
			t.Errorf("wrote %q, iso is %q", c.writes, c.values["iso"])
		}
	})
	for name, refusal := range map[string]error{
		"refused":   errTestWrite,
		"went away": gpError("set iso", -52),
		"timeout":   gpError("set iso", -10),
	} {
		t.Run(name, func(t *testing.T) {
			c := newTestCamera()
			c.writeErr = refusal
			err := writeWhenReady(c.write, "iso", "200")
			if err != refusal || len(c.writes) != 1 {
				t.Errorf("got %v, wrote %q", err, c.writes)
			}
		})
	}
	t.Run("busy, then refused", func(t *testing.T) {
		c := newTestCamera()
		c.writeErr = errTestWrite
		err := writeWhenReady(busyFirst(c, 1), "iso", "200")
		if err != errTestWrite || len(c.writes) != 2 {
			t.Errorf("got %v, wrote %q", err, c.writes)
		}
	})
}

// ratioCamera is the T3i with an aspectratio setting at value.
func ratioCamera(value string) *testCamera {
	c := newTestCamera()
	c.values["aspectratio"] = value
	c.choices["aspectratio"] = t3iRatios
	return c
}

func TestUseSensorRatio(t *testing.T) {
	t3i := image.Pt(5184, 3456)

	c := ratioCamera("1:1")
	if err := useSensorRatio(c.read, c.write, t3i); err != nil || !slices.Equal(c.writes, []string{"aspectratio=3:2"}) {
		t.Errorf("1:1: %v, wrote %q", err, c.writes)
	}
	if c.values["aspectratio"] != "3:2" {
		t.Errorf("1:1: the ratio is %q afterwards", c.values["aspectratio"])
	}

	c = ratioCamera("3:2")
	if err := useSensorRatio(c.read, c.write, t3i); err != nil || c.writes != nil {
		t.Errorf("already 3:2: %v, wrote %q", err, c.writes)
	}

	// The match is not the first choice.
	c = ratioCamera("1:1")
	if err := useSensorRatio(c.read, c.write, image.Pt(4608, 3456)); err != nil || !slices.Equal(c.writes, []string{"aspectratio=4:3"}) {
		t.Errorf("a 4:3 sensor: %v, wrote %q", err, c.writes)
	}

	t.Run("busy at first", func(t *testing.T) {
		shortBusyWait(t)
		c := ratioCamera("1:1")
		err := useSensorRatio(c.read, busyFirst(c, 2), t3i)
		want := slices.Repeat([]string{"aspectratio=3:2"}, 3)
		if err != nil || !slices.Equal(c.writes, want) || c.values["aspectratio"] != "3:2" {
			t.Errorf("got %v, wrote %q, the ratio is %q", err, c.writes, c.values["aspectratio"])
		}
	})

	t.Run("no such setting", func(t *testing.T) {
		c := newTestCamera()
		err := useSensorRatio(c.read, c.write, t3i)
		onlyError(t, err, nil)
		if !errors.Is(err, errTestRead) || err.Error() != "could not set the aspect ratio: read failed" || c.writes != nil {
			t.Errorf("got %q, wrote %q", err, c.writes)
		}
	})
	t.Run("no matching choice", func(t *testing.T) {
		c := ratioCamera("1:1")
		c.choices["aspectratio"] = []string{"4:3", "16:9", "1:1"}
		err := useSensorRatio(c.read, c.write, t3i)
		onlyError(t, err, nil)
		want := `could not set the aspect ratio: none of ["4:3" "16:9" "1:1"] has the shape of 5184x3456`
		if err.Error() != want || c.writes != nil {
			t.Errorf("got %q, wrote %q, want %q", err, c.writes, want)
		}
	})
	t.Run("no sensor size", func(t *testing.T) {
		c := ratioCamera("1:1")
		err := useSensorRatio(c.read, c.write, image.Point{})
		onlyError(t, err, nil)
		if c.writes != nil {
			t.Errorf("wrote %q", c.writes)
		}
	})
	t.Run("the camera refuses", func(t *testing.T) {
		c := ratioCamera("1:1")
		c.writeErr = gpError("set aspectratio", -52)
		err := useSensorRatio(c.read, c.write, t3i)
		onlyError(t, err, camera.ErrDisconnected)
		want := "could not set the aspect ratio to 3:2: " + c.writeErr.Error()
		if err.Error() != want || !slices.Equal(c.writes, []string{"aspectratio=3:2"}) {
			t.Errorf("got %q, wrote %q, want %q", err, c.writes, want)
		}
	})
}

func TestAfterConnect(t *testing.T) {
	const info = "eosversion=0,size=5184x3456,size2=5184x3456,points={{-1477,0,186,139}},select={},unknown={1000}"
	// connected is the T3i after connecting, with the focus info and at ratio.
	connected := func(ratio string) *testCamera {
		c := ratioCamera(ratio)
		c.values["focusinfo"] = info
		c.choices["focusinfo"] = nil
		return c
	}
	noLog := func() string { return "" }
	// check runs afterConnect() and wants no error, the writes and the choices.
	check := func(t *testing.T, c *testCamera, writes []string, choices []float64) *driver {
		t.Helper()
		d := unopened(t)
		t.Cleanup(func() { d.Close() })
		if err := d.afterConnect(c.read, c.write, noLog); err != nil {
			t.Errorf("got %v", err)
		}
		if !slices.Equal(c.writes, writes) {
			t.Errorf("wrote %q, want %q", c.writes, writes)
		}
		if got := d.MagnificationChoices(); !slices.Equal(got, choices) {
			t.Errorf("MagnificationChoices: got %v, want %v", got, choices)
		}
		return d
	}

	t.Run("the usual case", func(t *testing.T) {
		c := connected("1:1")
		d := check(t, c, []string{"aspectratio=3:2"}, []float64{1, 5})
		if d.sensor != image.Pt(5184, 3456) || d.sensorErr != nil {
			t.Errorf("the sensor is %v, %v", d.sensor, d.sensorErr)
		}
	})
	t.Run("JPEG and 1:1", func(t *testing.T) {
		c := connected("1:1")
		c.values["imageformat"] = "Large Fine JPEG"
		check(t, c, []string{"imageformat=RAW", "aspectratio=3:2"}, []float64{1, 5})
		if c.values["imageformat"] != "RAW" || c.values["aspectratio"] != "3:2" {
			t.Errorf("the camera is at %q and %q", c.values["imageformat"], c.values["aspectratio"])
		}
	})
	t.Run("no sensor size leaves the ratio alone", func(t *testing.T) {
		c := ratioCamera("1:1")
		d := check(t, c, nil, []float64{1})
		if d.sensorErr == nil {
			t.Error("no error for the sensor size")
		}
	})
	for name, refusal := range map[string]error{
		"the camera refuses":   errors.New("refused"),
		"the camera goes away": gpError("set aspectratio", -52),
	} {
		t.Run(name, func(t *testing.T) {
			c := connected("1:1")
			c.writeErr = refusal
			d := check(t, c, []string{"aspectratio=3:2"}, []float64{1, 5})
			if d.sensor != image.Pt(5184, 3456) || d.sensorErr != nil {
				t.Errorf("the sensor is %v, %v", d.sensor, d.sensorErr)
			}
		})
	}
	t.Run("no such setting", func(t *testing.T) {
		c := connected("1:1")
		delete(c.choices, "aspectratio")
		check(t, c, nil, []float64{1, 5})
	})
	t.Run("RAW can't be set", func(t *testing.T) {
		c := connected("1:1")
		c.values["imageformat"] = "Large Fine JPEG"
		c.writeErr = errors.New("refused")
		d := unopened(t)
		defer d.Close()
		err := d.afterConnect(c.read, c.write, noLog)
		onlyError(t, err, nil)
		if !errors.Is(err, c.writeErr) || err.Error() != "could not set the camera to RAW: refused" {
			t.Errorf("got %v", err)
		}
		if !slices.Equal(c.writes, []string{"imageformat=RAW"}) {
			t.Errorf("wrote %q", c.writes)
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
	// After a first call that failed, libgphoto2 answers all others with -110.
	// Only a change says to try again.
	wantError(t, d.SetSetting(camera.ISO, "200"), camera.ErrNotReady, tryAgainText)
	wantError(t, d.setConfig("iso", "200"), camera.ErrNotReady, "set iso: "+notReady)
	_, _, err = d.Setting(camera.ISO)
	wantError(t, err, camera.ErrNotReady, "read autoexposuremode: "+notReady)
	fresh := unopened(t)
	defer fresh.Close()
	wantStart(fresh.SetSetting(camera.ISO, "200"), "read autoexposuremode: ")
}

// view is what live view shows, with the part's corner in fractions of the frame.
type view struct {
	zoom float64
	x, y float64
}

var (
	whole   = view{1, 0, 0}
	corner  = view{5, 0, 0}
	spot    = view{5, 0.2, 0.5} // around 0.3, 0.6
	farSpot = view{5, 0.8, 0.8}
)

func wantView(t *testing.T, cam camera.Camera, want view) {
	t.Helper()
	zoom, part := cam.Magnification()
	size := 1 / float64(want.zoom)
	near := func(a, b float64) bool {
		return math.Abs(a-b) < 1e-9
	}
	if zoom != want.zoom || !near(part.X, want.x) || !near(part.Y, want.y) || !near(part.W, size) || !near(part.H, size) {
		t.Errorf("live view shows %v, %v, want %v", zoom, part, want)
	}
}

func TestSensorSize(t *testing.T) {
	const (
		// libgphoto2 2.5.31 and older
		info = "eosversion=0,size=5184x3456,size2=5184x3456,points={{-1477,0,186,139}},select={},unknown={1000}"
		// The same in 2.5.32 and later, and the debug line that has the size.
		points = "{}"
		logged = "                prop d1d3 version is 0 with 9 focus points in struct and 9 in use, size=5184x3456, size2=5184x3456"
		// The debug line in 2.5.27.
		loggedBefore = "event 56: decoded focus info, currentvalue of d1d3 is " + info
	)
	t3i := image.Pt(5184, 3456)
	for _, tt := range []struct {
		info, logged string
		want         image.Point
	}{
		{info, "", t3i},
		{info, logged, t3i},
		{points, logged, t3i},
		{points, loggedBefore, t3i},
		{"eosversion=4,size=6960x4640,size2=1x1,points={}", "", image.Pt(6960, 4640)},
		{points, "", image.Point{}},
		{"no focus points returned by camera", "", image.Point{}},
		{"bad size 1", "", image.Point{}},
		{"", "", image.Point{}},
		{"eosversion=0,size=5184,points={}", "", image.Point{}},
		{"eosversion=0,size=0x3456,points={}", "", image.Point{}},
		{"eosversion=0,size=5184x0,points={}", "", image.Point{}},
		{points, "prop d1d3 version is 0, size=-1x3456, size2=5184x3456", image.Point{}},
	} {
		got, err := sensorSize(func(name string) (string, []string, error) {
			if name != "focusinfo" {
				t.Errorf("read %q", name)
			}
			return tt.info, nil, nil
		}, func() string { return tt.logged })
		if got != tt.want || (err == nil) != (tt.want != image.Point{}) {
			t.Errorf("%q and %q: got %v, %v, want %v", tt.info, tt.logged, got, err, tt.want)
		}
		if err != nil && !strings.Contains(err.Error(), fmt.Sprintf("no sensor size in focusinfo %q or in the log", tt.info)) {
			t.Errorf("%q: got error %q", tt.info, err)
		}
	}

	failed := func(string) (string, []string, error) {
		return "", nil, camera.ErrDisconnected
	}
	if got, err := sensorSize(failed, func() string { return logged }); got != t3i || err != nil {
		t.Errorf("a failed read with the size logged: got %v, %v", got, err)
	}
	_, err := sensorSize(failed, func() string { return "" })
	onlyError(t, err, camera.ErrDisconnected)
}

// magnify calls magnify() on a camera that shows from and has nothing behind
// it. It returns what was written. With failAt over 0, that write fails.
func magnify(t *testing.T, from view, live bool, failAt int, zoom, x, y float64) (*driver, []string, error) {
	t.Helper()
	size := 1 / float64(from.zoom)
	d := &driver{
		live:   live,
		zoom:   from.zoom,
		part:   camera.Part{X: from.x, Y: from.y, W: size, H: size},
		sensor: image.Pt(6000, 4000),
	}
	var writes []string
	err := d.magnify(func(name, value string) error {
		writes = append(writes, name+"="+value)
		if len(writes) == failAt {
			return errTestWrite
		}
		return nil
	}, zoom, x, y)
	return d, writes, err
}

var errTestWrite = errors.New("write failed")

func TestMagnify(t *testing.T) {
	atSpot := []string{"eoszoomposition=1200,2000", "eoszoom=5"}
	for _, tt := range []struct {
		from   view
		zoom   float64
		x, y   float64
		writes []string
		want   view
	}{
		{whole, 5, 0.3, 0.6, atSpot, spot},
		{whole, 5, 1, 1, []string{"eoszoomposition=4800,3200", "eoszoom=5"}, farSpot},
		{spot, 5, 0, 0, []string{"eoszoomposition=0,0", "eoszoom=5"}, corner},
		{spot, 5, 0.3, 0.6, atSpot, spot},
		{spot, 1, 0.3, 0.6, []string{"eoszoom=1"}, whole},
		{whole, 1, 0, 0, []string{"eoszoom=1"}, whole}, // 5x may have arrived and failed
	} {
		d, writes, err := magnify(t, tt.from, true, 0, tt.zoom, tt.x, tt.y)
		if err != nil || !slices.Equal(writes, tt.writes) {
			t.Errorf("%v to %v: %v, wrote %q, want %q", tt.from, tt.want, err, writes, tt.writes)
		}
		wantView(t, d, tt.want)
	}

	// The places that the page sends for a click, on a sensor of 5184x3456.
	t.Run("the corner in sensor pixels", func(t *testing.T) {
		for _, tt := range []struct {
			x, y float64
			want string
		}{
			{0.5, 0.5, "2074,1382"},
			{0.31, 0.62, "1089,1797"},
			{0, 0, "0,0"},
			{1, 1, "4147,2765"},
			{0.05, 0.5, "0,1382"},
			{0.65, 0.35, "2851,864"},
			{0.475, 0.5, "1944,1382"},
		} {
			d := &driver{live: true, zoom: 1, part: camera.WholeFrame, sensor: image.Pt(5184, 3456)}
			var writes []string
			err := d.magnify(func(name, value string) error {
				writes = append(writes, name+"="+value)
				return nil
			}, 5, tt.x, tt.y)
			if want := []string{"eoszoomposition=" + tt.want, "eoszoom=5"}; err != nil || !slices.Equal(writes, want) {
				t.Errorf("5x at %v,%v: %v, wrote %q, want %q", tt.x, tt.y, err, writes, want)
			}
		}
	})
	t.Run("not offered", func(t *testing.T) {
		for _, tt := range []struct {
			zoom float64
			x    float64
			live bool
			want string
		}{
			{10, 0.5, true, "magnification 10"},
			{5, 1.1, true, "position 1.1,0.5"},
			{5, 1.1, false, "position 1.1,0.5"},
		} {
			d, writes, err := magnify(t, spot, tt.live, 0, tt.zoom, tt.x, 0.5)
			onlyError(t, err, camera.ErrNotOffered)
			if want := "the camera does not offer that value: " + tt.want; err.Error() != want || writes != nil {
				t.Errorf("got %q, wrote %q, want %q and no write", err, writes, want)
			}
			wantView(t, d, spot)
		}
	})
	t.Run("live view is off", func(t *testing.T) {
		d, writes, err := magnify(t, whole, false, 0, 5, 0.3, 0.6)
		onlyError(t, err, camera.ErrLiveViewOff)
		if writes != nil {
			t.Errorf("5x: wrote %q", writes)
		}
		wantView(t, d, whole)
		if _, writes, err := magnify(t, whole, false, 0, 1, 0, 0); err != nil || writes != nil {
			t.Errorf("1x: got %v, wrote %q", err, writes)
		}
	})
	t.Run("the camera refuses", func(t *testing.T) {
		for _, tt := range []struct {
			from   view
			failAt int
			zoom   float64
			writes int
			want   view
		}{
			{whole, 1, 5, 1, whole},
			{whole, 2, 5, 2, whole},
			{spot, 1, 5, 1, spot},
			{spot, 2, 5, 2, corner},
			{spot, 1, 1, 1, spot},
		} {
			d, writes, err := magnify(t, tt.from, true, tt.failAt, tt.zoom, 0, 0)
			if !errors.Is(err, errTestWrite) || len(writes) != tt.writes {
				t.Errorf("%v to %vx: got %v, wrote %q, want %d", tt.from, tt.zoom, err, writes, tt.writes)
			}
			wantView(t, d, tt.want)
		}
	})
	t.Run("the camera is busy", func(t *testing.T) {
		shortBusyWait(t)
		const toCorner, to5x, to1x = "eoszoomposition=0,0", "eoszoom=5", "eoszoom=1"
		five := func(write string) []string { return slices.Repeat([]string{write}, 5) }
		for _, tt := range []struct {
			name   string
			from   view
			zoom   float64
			busy   string
			times  int
			writes []string
			want   view
			ok     bool
		}{
			{"position once", whole, 5, "eoszoomposition", 1, []string{toCorner, toCorner, to5x}, corner, true},
			{"position always", spot, 5, "eoszoomposition", always, five(toCorner), spot, false},
			{"zoom once", whole, 5, "eoszoom", 1, []string{toCorner, to5x, to5x}, corner, true},
			{"zoom always from 1x", whole, 5, "eoszoom", always, slices.Concat([]string{toCorner}, five(to5x)), whole, false},
			// The picture has moved, only the 5x after it failed.
			{"zoom always at 5x", spot, 5, "eoszoom", always, slices.Concat([]string{toCorner}, five(to5x)), corner, false},
			{"back to 1x once", spot, 1, "eoszoom", 1, []string{to1x, to1x}, whole, true},
			{"back to 1x always", spot, 1, "eoszoom", always, five(to1x), spot, false},
		} {
			c := newTestCamera()
			d := showing(tt.from)
			err := d.magnify(busyOn(c, tt.busy, tt.times), tt.zoom, 0, 0)
			if (err == nil) != tt.ok || !slices.Equal(c.writes, tt.writes) {
				t.Errorf("%s: got %v, wrote %q, want %q", tt.name, err, c.writes, tt.writes)
			}
			if !tt.ok {
				onlyError(t, err, camera.ErrNotReady)
			}
			wantView(t, d, tt.want)
		}
	})
	t.Run("the sensor size is not known", func(t *testing.T) {
		d := unopened(t)
		defer d.Close()
		d.live = true
		d.sensorErr = errors.New("no size")
		if got := d.MagnificationChoices(); !slices.Equal(got, []float64{1}) {
			t.Errorf("MagnificationChoices: got %v, want only 1", got)
		}
		write := func(name, value string) error {
			t.Errorf("wrote %s=%s", name, value)
			return nil
		}
		err := d.magnify(write, 5, 0.5, 0.5)
		onlyError(t, err, camera.ErrNotOffered)
		if want := "the camera does not offer that value: can't magnify on this camera: no size"; err.Error() != want {
			t.Errorf("5x: got %q, want %q", err, want)
		}
		// An old ErrDisconnected must not read as a new one.
		d.sensorErr = camera.ErrDisconnected
		onlyError(t, d.magnify(write, 5, 0.5, 0.5), camera.ErrNotOffered)
		onlyError(t, d.magnify(write, 10, 0.5, 0.5), camera.ErrNotOffered)
		if err := d.magnify(write, 1, 0, 0); err != nil {
			t.Errorf("1x: %v", err)
		}
		wantView(t, d, whole)
		d.live = false // or Close() would ask the camera
		// Not a 409 for live view being off: the camera can't magnify at all.
		onlyError(t, d.magnify(write, 5, 0.5, 0.5), camera.ErrNotOffered)
	})
}

// There is no camera, so every call that asks it fails.
func TestMagnificationWithoutCamera(t *testing.T) {
	synctest.Test(t, magnificationWithoutCamera) // Close() tries for a while
}

func magnificationWithoutCamera(t *testing.T) {
	d := unopened(t)
	defer d.Close()
	wantView(t, d, whole)
	if got := d.MagnificationChoices(); !slices.Equal(got, []float64{1, 5}) {
		t.Errorf("MagnificationChoices: got %v", got)
	}
	onlyError(t, d.SetMagnification(5, 0, 0), camera.ErrLiveViewOff)
	// Both numbers are wrong, so the text shows a swap.
	err := d.SetMagnification(5, 2, 3)
	onlyError(t, err, camera.ErrNotOffered)
	if err.Error() != "the camera does not offer that value: position 2,3" {
		t.Errorf("outside the frame: got %q", err)
	}
	// A failed frame may have turned live view on, so now 5x asks.
	if _, err := d.LiveViewFrame(); err == nil {
		t.Fatal("got a frame without a camera")
	}
	// After a first call that failed, libgphoto2 answers all others with -110.
	wantError(t, d.SetMagnification(5, 0, 0), camera.ErrNotReady, tryAgainText)
	wantView(t, d, whole)

	// As if 5x had worked.
	d.zoom, d.part = 5, camera.Part{X: 0.2, Y: 0.5, W: 0.2, H: 0.2}
	wantError(t, d.SetMagnification(1, 0, 0), camera.ErrNotReady, tryAgainText)
	wantView(t, d, spot)
	if err := d.Close(); err == nil {
		t.Error("Close: got no error from the stop")
	}
	wantView(t, d, whole)
}

func TestPrepare(t *testing.T) {
	c := newTestCamera()
	if af, err := prepare(c.read, c.write); af || err != nil || c.writes != nil {
		t.Errorf("the T3i on MF: af %v, %v, wrote %q", af, err, c.writes)
	}
	for _, focus := range t3iLists["focusmode"] {
		c := newTestCamera()
		c.values["focusmode"] = focus
		if af, err := prepare(c.read, c.write); !af || err != nil || c.writes != nil {
			t.Errorf("focus mode %s: af %v, %v, wrote %q", focus, af, err, c.writes)
		}
	}

	// Each of these is refused before anything is changed.
	onCard := func() *testCamera {
		c := newTestCamera()
		c.values["capturetarget"] = "Memory card"
		c.values["focusmode"] = "One Shot"
		return c
	}
	for _, mode := range []string{"AV", "TV", "P", "Bulb", "Green", ""} {
		c := onCard()
		c.values["autoexposuremode"] = mode
		af, err := prepare(c.read, c.write)
		onlyError(t, err, camera.ErrNotManual)
		if err.Error() != "the mode dial is not on M" || af || c.writes != nil {
			t.Errorf("dial on %q: af %v, %q, wrote %q", mode, af, err, c.writes)
		}
	}
	for _, format := range []string{"Large Fine JPEG", "RAW + Large Fine JPEG", ""} {
		c := onCard()
		c.values["imageformat"] = format
		af, err := prepare(c.read, c.write)
		onlyError(t, err, nil)
		want := "take a photo: the camera is set to " + format + ", not to RAW"
		if err.Error() != want || af || c.writes != nil {
			t.Errorf("format %q: af %v, %q, wrote %q, want %q", format, af, err, c.writes, want)
		}
	}
	for _, name := range []string{"autoexposuremode", "imageformat", "capturetarget", "focusmode"} {
		c := newTestCamera()
		c.values["focusmode"] = "One Shot"
		c.failRead = name
		if af, err := prepare(c.read, c.write); af || !errors.Is(err, errTestRead) || c.writes != nil {
			t.Errorf("failed read of %s: af %v, %v, wrote %q", name, af, err, c.writes)
		}
	}

	c = onCard()
	want := []string{"capturetarget=Internal RAM"}
	if af, err := prepare(c.read, c.write); !af || err != nil || !slices.Equal(c.writes, want) {
		t.Errorf("target on the card: af %v, %v, wrote %q, want %q", af, err, c.writes, want)
	}
	c = onCard()
	c.writeErr = errTestWrite
	if af, err := prepare(c.read, c.write); af || err != errTestWrite {
		t.Errorf("the target can't be set: af %v, %v", af, err)
	}
	shortBusyWait(t)
	c = onCard()
	want = slices.Repeat(want, 2)
	if af, err := prepare(c.read, busyFirst(c, 1)); !af || err != nil || !slices.Equal(c.writes, want) || c.values["capturetarget"] != "Internal RAM" {
		t.Errorf("busy once: af %v, %v, wrote %q, want %q", af, err, c.writes, want)
	}
	c = onCard()
	c.failRead = "focusmode" // must not be reached
	_, err := prepare(c.read, busyFirst(c, always))
	onlyError(t, err, camera.ErrNotReady)
	if len(c.writes) != 5 {
		t.Errorf("always busy: wrote %q", c.writes)
	}
	c = onCard()
	c.writeErr = gpError("set capturetarget", -52)
	af, err := prepare(c.read, c.write)
	onlyError(t, err, camera.ErrDisconnected)
	if err != c.writeErr || af {
		t.Errorf("the target can't be set: af %v, %q", af, err)
	}
}

func TestShoot(t *testing.T) {
	const file = "/ capt0000.cr2"
	all := []string{"capture", "download " + file, "remove " + file}
	// failed checks a photo that must not come back.
	failed := func(t *testing.T, c *testCamera, af bool, wantErr string, wantCalls ...string) error {
		t.Helper()
		photo, err := shoot(c, af)
		if err == nil || err.Error() != wantErr {
			t.Errorf("got the error %v, want %q", err, wantErr)
		}
		if photo.Data != nil || photo.Ext != "" || photo.AF {
			t.Errorf("got the photo %q %q, AF %v, and an error", photo.Data, photo.Ext, photo.AF)
		}
		if !slices.Equal(c.writes, wantCalls) {
			t.Errorf("made the calls %q, want %q", c.writes, wantCalls)
		}
		return err
	}

	for _, af := range []bool{false, true} {
		c := newTestCamera()
		photo, err := shoot(c, af)
		if err != nil || !bytes.Equal(photo.Data, c.photo) || photo.Ext != "cr2" || photo.AF != af {
			t.Errorf("AF %v: got %q %q, AF %v, %v", af, photo.Data, photo.Ext, photo.AF, err)
		}
		if !slices.Equal(c.writes, all) {
			t.Errorf("AF %v: made the calls %q, want %q", af, c.writes, all)
		}
	}
	for name, want := range map[string]string{"capt0012.CR2": "cr2", "capt0000.nef": "nef", "capt0000": "", "capt.b.arw": "arw"} {
		c := newTestCamera()
		c.name = name
		if photo, err := shoot(c, false); err != nil || photo.Ext != want {
			t.Errorf("%s: got the type %q, %v, want %q", name, photo.Ext, err, want)
		}
	}
	t.Run("in memory under the card's folder", func(t *testing.T) {
		// libgphoto2 lists a Nikon's photo in memory like this.
		c := newTestCamera()
		c.folder = "/store_00010001"
		c.name = "capt0000.nef"
		const file = "/store_00010001 capt0000.nef"
		want := []string{"capture", "download " + file, "remove " + file}
		photo, err := shoot(c, false)
		if err != nil || !bytes.Equal(photo.Data, c.photo) || !slices.Equal(c.writes, want) {
			t.Errorf("got %q, %v after the calls %q, want %q", photo.Data, err, c.writes, want)
		}
	})

	t.Run("no photo", func(t *testing.T) {
		const hint = " (the lens is on AF, so the camera may not have found focus)"
		c := newTestCamera()
		c.captureErr = gpError("take a photo", -110)
		onlyError(t, failed(t, c, false, c.captureErr.Error(), "capture"), camera.ErrNotReady)
		c = newTestCamera()
		c.captureErr = gpError("take a photo", -1)
		onlyError(t, failed(t, c, true, c.captureErr.Error()+hint, "capture"), nil)
		c = newTestCamera()
		c.captureErr = gpError("take a photo", -52)
		onlyError(t, failed(t, c, false, c.captureErr.Error(), "capture"), camera.ErrDisconnected)
		c = newTestCamera()
		c.captureErr = gpError("take a photo", -52)
		onlyError(t, failed(t, c, true, c.captureErr.Error()+hint, "capture"), camera.ErrDisconnected)
	})
	t.Run("on the card", func(t *testing.T) {
		// Nothing on the card is read or deleted.
		c := newTestCamera()
		c.folder = "/store_00020001/DCIM/100CANON"
		c.name = "IMG_8752.CR2"
		failed(t, c, false, "take a photo: the camera saved it to its card as /store_00020001/DCIM/100CANON/IMG_8752.CR2", "capture")
		c = newTestCamera()
		c.name = "IMG_8752.CR2"
		failed(t, c, true, "take a photo: the camera saved it to its card as /IMG_8752.CR2", "capture")
		c = newTestCamera()
		c.name = "cap_0001.cr2"
		failed(t, c, false, "take a photo: the camera saved it to its card as /cap_0001.cr2", "capture")
	})
	t.Run("no download", func(t *testing.T) {
		c := newTestCamera()
		c.downloadErr = gpError("download the photo", -7)
		onlyError(t, failed(t, c, false, c.downloadErr.Error(), all...), nil)
		c = newTestCamera()
		c.downloadErr = gpError("download the photo", -52)
		onlyError(t, failed(t, c, true, c.downloadErr.Error(), all...), camera.ErrDisconnected)
	})
	t.Run("part of the photo", func(t *testing.T) {
		for _, test := range []struct {
			photo string
			size  uint64
			want  string
		}{
			{"123456789", 10, "download the photo: got 9 of 10 bytes"},
			{"1234567890", 9, "download the photo: got 10 of 9 bytes"},
			{"", 25000000, "download the photo: got 0 of 25000000 bytes"},
			{"", 0, "download the photo: got 0 of 0 bytes"},
		} {
			c := newTestCamera()
			c.photo = []byte(test.photo)
			c.size = test.size
			onlyError(t, failed(t, c, true, test.want, all...), nil)
		}
	})
}

// showing returns a driver whose live view is on and shows v.
func showing(v view) *driver {
	size := 1 / v.zoom
	return &driver{
		live:   true,
		zoom:   v.zoom,
		part:   camera.Part{X: v.x, Y: v.y, W: size, H: size},
		sensor: image.Pt(6000, 4000),
	}
}

func TestTakePhoto(t *testing.T) {
	capture := []string{"capture"}
	photoCalls := []string{"capture", "download / capt0000.cr2", "remove / capt0000.cr2"}
	toMemory := []string{"capturetarget=Internal RAM"}
	atSpot := []string{"eoszoomposition=1200,2000", "eoszoom=5"}
	atEdge := []string{"eoszoomposition=4800,3200", "eoszoom=5"}
	atCorner := []string{"eoszoomposition=0,0", "eoszoom=5"}
	errCapture := gpError("take a photo", -110)
	errDownload := gpError("download the photo", -7)

	nothing := func(*testCamera) {}
	onCard := func(c *testCamera) { c.values["capturetarget"] = "Memory card" }
	offM := func(c *testCamera) { c.values["autoexposuremode"] = "AV" }
	noFormat := func(c *testCamera) { c.failRead = "imageformat" }
	noPhoto := func(c *testCamera) { c.captureErr = errCapture }
	noPhotoOnAF := func(c *testCamera) {
		c.values["focusmode"] = "One Shot"
		c.captureErr = errCapture
	}
	gone := func(c *testCamera) { c.captureErr = gpError("take a photo", -52) }
	noDownload := func(c *testCamera) { c.downloadErr = errDownload }
	for _, tt := range []struct {
		name    string
		from    view
		setup   func(c *testCamera)
		calls   []string
		want    view
		wantErr error
	}{
		{"at 1x", whole, nothing, photoCalls, whole, nil},
		{"at 5x", spot, nothing, slices.Concat(photoCalls, atSpot), spot, nil},
		{"at 5x at the edge", farSpot, nothing, slices.Concat(photoCalls, atEdge), farSpot, nil},
		{"at 5x in the corner", corner, nothing, slices.Concat(photoCalls, atCorner), corner, nil},
		{"the target is the card", spot, onCard, slices.Concat(toMemory, photoCalls, atSpot), spot, nil},
		{"the dial is off M", spot, offM, nil, spot, camera.ErrNotManual},
		{"the format can't be read", spot, noFormat, nil, spot, errTestRead},
		{"no photo at 5x", spot, noPhoto, slices.Concat(capture, atSpot), spot, errCapture},
		{"no photo at 1x", whole, noPhoto, capture, whole, errCapture},
		{"no photo on AF", spot, noPhotoOnAF, slices.Concat(capture, atSpot), spot, errCapture},
		{"the camera is gone at 5x", spot, gone, slices.Concat(capture, atSpot), spot, camera.ErrDisconnected},
		{"no download at 5x", spot, noDownload, slices.Concat(photoCalls, atSpot), spot, errDownload},
	} {
		c := newTestCamera()
		tt.setup(c)
		d := showing(tt.from)
		photo, err := d.takePhoto(c.read, c.write, c)
		if !errors.Is(err, tt.wantErr) {
			t.Errorf("%s: got %v, want %v", tt.name, err, tt.wantErr)
		}
		if tt.wantErr == nil && (!bytes.Equal(photo.Data, c.photo) || photo.Ext != "cr2" || photo.AF) {
			t.Errorf("%s: got the photo %q %q, AF %v", tt.name, photo.Data, photo.Ext, photo.AF)
		}
		if tt.wantErr != nil && (photo.Data != nil || photo.Ext != "" || photo.AF) {
			t.Errorf("%s: got the photo %q %q, AF %v, and an error", tt.name, photo.Data, photo.Ext, photo.AF)
		}
		if !slices.Equal(c.writes, tt.calls) {
			t.Errorf("%s: made the calls %q, want %q", tt.name, c.writes, tt.calls)
		}
		wantView(t, d, tt.want)
	}

	t.Run("on AF", func(t *testing.T) {
		c := newTestCamera()
		c.values["focusmode"] = "AI Servo"
		photo, err := showing(whole).takePhoto(c.read, c.write, c)
		if err != nil || !photo.AF {
			t.Errorf("got AF %v, %v", photo.AF, err)
		}
	})
	t.Run("busy after the shot", func(t *testing.T) {
		shortBusyWait(t)
		position, zoom := atSpot[0], atSpot[1]
		for _, tt := range []struct {
			busy  string
			times int
			again []string
			want  view
		}{
			{"eoszoomposition", 1, []string{position, position, zoom}, spot},
			{"eoszoom", 1, []string{position, zoom, zoom}, spot},
			{"eoszoom", always, []string{position, zoom, zoom, zoom, zoom, zoom}, whole},
		} {
			c := newTestCamera()
			d := showing(spot)
			photo, err := d.takePhoto(c.read, busyOn(c, tt.busy, tt.times), c)
			// The photo is not lost over it, and not taken again.
			if want := slices.Concat(photoCalls, tt.again); err != nil || !bytes.Equal(photo.Data, c.photo) || !slices.Equal(c.writes, want) {
				t.Errorf("%s busy %d times: got %q, %v, made the calls %q, want %q", tt.busy, tt.times, photo.Data, err, c.writes, want)
			}
			wantView(t, d, tt.want)
		}
	})
	t.Run("5x can't be shown again", func(t *testing.T) {
		for failAt := 1; failAt <= 2; failAt++ {
			c := newTestCamera()
			d := showing(spot)
			var writes int
			photo, err := d.takePhoto(c.read, func(name, value string) error {
				if writes++; writes == failAt {
					return errTestWrite
				}
				return nil
			}, c)
			// The photo is not lost over it.
			if err != nil || !bytes.Equal(photo.Data, c.photo) || writes != failAt {
				t.Errorf("write %d fails: got %q, %v after %d writes", failAt, photo.Data, err, writes)
			}
			wantView(t, d, whole)
		}
	})
}

// There is no camera, so every call that asks it fails, each with its own start.
func TestPhotoWithoutCamera(t *testing.T) {
	d := unopened(t)
	defer d.Close()
	wantStart := func(err error, start string) {
		t.Helper()
		if err == nil {
			t.Fatalf("got no error, want %q", start)
		}
		if !strings.HasPrefix(err.Error(), start) {
			t.Errorf("got %q, want it to start with %q", err, start)
		}
	}

	photo, err := d.TakePhoto()
	wantStart(err, "read autoexposuremode: ")
	if photo.Data != nil {
		t.Error("got a photo and an error")
	}
	folder, name, err := d.capture()
	wantStart(err, "take a photo: ")
	if folder != "" || name != "" {
		t.Errorf("got %q, %q and an error", folder, name)
	}
	data, size, err := d.download("/", "capt0000.cr2")
	wantStart(err, "download the photo: ")
	if data != nil || size != 0 {
		t.Errorf("got %d bytes of %d and an error", len(data), size)
	}
	d.remove("/", "capt0000.cr2") // has nothing to return

	// The shutter may have fired, so this must not say to try again.
	_, err = d.TakePhoto()
	wantError(t, err, camera.ErrNotReady, "read autoexposuremode: "+notReady)
	_, _, err = d.capture()
	wantError(t, err, camera.ErrNotReady, "take a photo: "+notReady)
}

// TestSensorSizeLogged needs a Canon EOS camera on USB, and
// COINBENCH_CAMERA=open. It checks the size that libgphoto2 logs while
// connecting against the one in focusinfo, if that has one.
func TestSensorSizeLogged(t *testing.T) {
	if useUSB(t) != "open" {
		t.Skip("COINBENCH_CAMERA is not open")
	}
	d, err := newDriver()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := d.Close(); err != nil {
			t.Error(err)
		}
	}()
	log := logFocus()
	defer log.stop()
	if err := d.connect(); err != nil {
		t.Fatal(err)
	}
	fromInfo, infoErr := sensorSize(d.config, func() string { return "" })
	noInfo := func(string) (string, []string, error) {
		return "", nil, nil
	}
	fromLog, logErr := sensorSize(noInfo, log.text)
	t.Logf("logged %q, focusinfo gives %v, %v", log.text(), fromInfo, infoErr)
	if logErr != nil || (infoErr == nil && fromLog != fromInfo) {
		t.Errorf("from the log: %v, %v, want %v", fromLog, logErr, fromInfo)
	}
}

// TestMagnification needs a camera on USB with a coin under it, and
// COINBENCH_CAMERA=open. It saves frames to look at and logs where.
func TestMagnification(t *testing.T) {
	if useUSB(t) != "open" {
		t.Skip("COINBENCH_CAMERA is not open")
	}
	cam, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := cam.Close(); err != nil {
			t.Errorf("%v, live view may still be on", err)
		}
	}()
	dir, err := os.MkdirTemp("", "coinbench-magnified")
	if err != nil {
		t.Fatal(err)
	}

	// frame saves the fifth frame from now. Only the first frame after a
	// change can still show the old view.
	frame := func(name string) (width int) {
		t.Helper()
		var data []byte
		for range 5 {
			next, err := cam.LiveViewFrame()
			if err != nil {
				t.Fatal(err)
			}
			data = next
		}
		config, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		zoom, part := cam.Magnification()
		t.Logf("%s: %dx%d, shows %v, %v", name, config.Width, config.Height, zoom, part)
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		return config.Width
	}
	magnify := func(x, y float64) {
		t.Helper()
		if err := cam.SetMagnification(5, x, y); err != nil {
			t.Fatalf("SetMagnification(5, %v, %v): %v", x, y, err)
		}
	}

	if got := cam.MagnificationChoices(); !slices.Equal(got, []float64{1, 5}) {
		t.Fatalf("MagnificationChoices: got %v", got)
	}
	if sensor := cam.(*driver).sensor; sensor.X == 0 || sensor.Y == 0 {
		t.Fatalf("the sensor size is %v", sensor)
	}
	width := frame("1x.jpg")
	magnify(0.5, 0.5)
	frame("5x-middle.jpg")
	magnify(0, 0)
	frame("5x-top-left.jpg")
	magnify(1, 1)
	frame("5x-bottom-right.jpg")
	wantView(t, cam, farSpot)
	if err := cam.SetMagnification(1, 0, 0); err != nil {
		t.Fatal(err)
	}
	if got := frame("1x-again.jpg"); got != width {
		t.Errorf("at 1x again the frame is %d wide, not %d", got, width)
	}

	magnify(0.5, 0.5)
	frame("5x-before-the-stop.jpg")
	if err := cam.StopLiveView(); err != nil {
		t.Fatal(err)
	}
	wantView(t, cam, whole)
	if err := cam.SetMagnification(5, 0, 0); !errors.Is(err, camera.ErrLiveViewOff) {
		t.Errorf("5x with live view off: got %v, want ErrLiveViewOff", err)
	}
	if got := frame("1x-after-the-stop.jpg"); got != width {
		t.Errorf("after the stop the frame is %d wide, not %d", got, width)
	}

	if err := cam.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("live view is off and the camera is closed, the frames are in %s", dir)
}

// TestPhoto needs a Canon EOS camera on USB with the mode dial on M, and
// COINBENCH_CAMERA=open. It takes three photos and saves them with three
// frames. It deletes nothing from the card.
func TestPhoto(t *testing.T) {
	if useUSB(t) != "open" {
		t.Skip("COINBENCH_CAMERA is not open")
	}
	cam, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cam.Close(); err != nil {
			t.Errorf("THE CAMERA MAY STILL HAVE LIVE VIEW ON, look at its mirror: %v", err)
			return
		}
		t.Log("live view is off and the camera is closed")
	})
	dir, err := os.MkdirTemp("", "coinbench-photos-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("the photos and frames are in %s", dir)

	taken := 0
	take := func(name string) []byte {
		t.Helper()
		start := time.Now()
		photo, err := cam.TakePhoto()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		// On a Canon EOS libgphoto2 names the photos in memory from capt0000 on
		// each connect. remove() must have freed its copy.
		left := fmt.Sprintf("capt%04d.cr2", taken)
		taken++
		if _, _, err := cam.(*driver).download("/", left); err == nil {
			t.Errorf("%s: libgphoto2 still has /%s", name, left)
		}
		t.Logf("%s: %d bytes of %s in %v, AF %v", name, len(photo.Data), photo.Ext, time.Since(start).Round(time.Millisecond), photo.AF)
		if err := os.WriteFile(filepath.Join(dir, name+"."+photo.Ext), photo.Data, 0o644); err != nil {
			t.Error(err)
		}
		img, err := raw.Decode(photo.Data)
		if err != nil {
			t.Fatalf("%s is not a RAW file: %v", name, err)
		}
		img.Close()
		return photo.Data
	}
	// frame saves the fifth frame from now and logs how long the first one
	// took. Over a second means that live view was off.
	frame := func(name string) (width int) {
		t.Helper()
		var data []byte
		for i := range 5 {
			start := time.Now()
			next, err := cam.LiveViewFrame()
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			if i == 0 {
				t.Logf("%s: the first frame took %v", name, time.Since(start).Round(time.Millisecond))
			}
			data = next
		}
		config, err := jpeg.DecodeConfig(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Error(err)
		}
		return config.Width
	}

	first := take("live-view-off")
	wide := frame("whole-frame.jpg")
	if err := cam.SetMagnification(5, 0.5, 0.5); err != nil {
		t.Fatal(err)
	}
	narrow := frame("magnified-before.jpg")
	if narrow == wide {
		t.Fatalf("the magnified frame is %d wide, like the whole one, so this can't tell them apart", narrow)
	}
	// The third photo comes right after the second, with no frame between.
	second := take("magnified")
	third := take("right-after")
	middle := view{5, 0.4, 0.4}
	wantView(t, cam, middle)
	if got := frame("magnified-after.jpg"); got != narrow {
		t.Errorf("after the photos the frame is %d wide, not %d as before them", got, narrow)
	}
	wantView(t, cam, middle)
	if bytes.Equal(first, second) || bytes.Equal(second, third) {
		t.Error("got the same photo twice")
	}
}

// photoOverhead is how much longer than its shutter a photo on MF may take.
// During live view a T3i photo took 1.6 to 2.65 s on top of its shutter, from
// 1/40 to 1 s. The shutter read back before each photo is the main guard;
// this only catches a photo far slower than the one asked for.
const photoOverhead = 3 * time.Second

// cameraShooter runs the calibration loop on the camera, with a few live view
// frames before each photo, as the page would show. Before each photo it
// reads the camera's shutter back and refuses one slower than 1 s or other
// than the one it set. After it, a photo that took too long for its shutter
// fails, as the camera may have used a slower one.
type cameraShooter struct {
	t   *testing.T
	cam camera.Camera
	set string // the last name given to SetShutter()
}

func (c *cameraShooter) Shutter(context.Context) (string, []string, error) {
	return c.cam.Setting(camera.Shutter)
}

func (c *cameraShooter) SetShutter(_ context.Context, value string) error {
	c.t.Logf("the shutter to %s", value)
	c.set = value
	return c.cam.SetSetting(camera.Shutter, value)
}

func (c *cameraShooter) Measure(_ context.Context, r profile.Region) (calibrate.Measurement, error) {
	for range 3 {
		if _, err := c.cam.LiveViewFrame(); err != nil {
			return calibrate.Measurement{}, err
		}
	}
	value, _, err := c.cam.Setting(camera.Shutter)
	if err != nil {
		return calibrate.Measurement{}, err
	}
	seconds, err := camera.ShutterSeconds(value)
	if err != nil || seconds > camera.SlowestShutter {
		return calibrate.Measurement{}, fmt.Errorf("no photo: the camera's shutter is %s, slower than 1 s", value)
	}
	if c.set != "" && value != c.set {
		return calibrate.Measurement{}, fmt.Errorf("no photo: the camera's shutter is %s, not %s as set", value, c.set)
	}
	start := time.Now()
	photo, err := c.cam.TakePhoto()
	if err != nil {
		return calibrate.Measurement{}, err
	}
	took := time.Since(start)
	c.t.Logf("a photo at %s took %v", value, took.Round(time.Millisecond))
	if photo.AF {
		return calibrate.Measurement{}, errors.New("the lens is on AF, so the photo's time says nothing about its shutter")
	}
	if limit := time.Duration(seconds*float64(time.Second)) + photoOverhead; took > limit {
		return calibrate.Measurement{}, fmt.Errorf("a photo at %s took %v, over %v, so the camera may have used a slower shutter", value, took, limit)
	}
	img, err := raw.Decode(photo.Data)
	if err != nil {
		return calibrate.Measurement{}, err
	}
	defer img.Close()
	m, err := img.Measure(raw.Region(r))
	return calibrate.Measurement(m), err
}

// lateCamera takes each photo 1 s past what photoOverhead allows.
type lateCamera struct {
	*camera.Fake
}

func (l lateCamera) TakePhoto() (camera.Photo, error) {
	time.Sleep(photoOverhead + time.Second)
	return l.Fake.TakePhoto()
}

// TestCameraShooterChecksTheShutter runs TestCalibrate()'s shooter on the
// fake camera.
func TestCameraShooterChecksTheShutter(t *testing.T) {
	region := profile.Region{X: 0, Y: 0, W: 0.2, H: 0.2}
	synctest.Test(t, func(t *testing.T) {
		for _, tt := range []struct {
			name   string
			camera string // the shutter on the camera
			set    string // what the shooter set
			af     bool
			late   bool
			want   string
		}{
			{"slower than 1 s", "2", "", false, false, "slower than 1 s"},
			{"not as set", "1/4", "1/8", false, false, "not 1/8 as set"},
			{"AF", "1", "", true, false, "on AF"},
			{"too long", "1/4", "1/4", false, true, "may have used a slower shutter"},
			{"as set", "1", "1", false, false, ""},
		} {
			fake := camera.NewFake()
			fake.SetAF(tt.af)
			if err := fake.SetSetting(camera.Shutter, tt.camera); err != nil {
				t.Fatal(err)
			}
			var cam camera.Camera = fake
			if tt.late {
				cam = lateCamera{fake}
			}
			c := &cameraShooter{t: t, cam: cam, set: tt.set}
			start := time.Now()
			_, err := c.Measure(context.Background(), region)
			took := time.Since(start)
			if tt.want == "" {
				if err != nil {
					t.Errorf("%s: %v", tt.name, err)
				}
				continue
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("%s: got %v, want %q", tt.name, err, tt.want)
			}
			// The fake's photo takes as long as its shutter, and frames take 40 ms.
			if photo := took > time.Second/2; photo != (tt.af || tt.late) {
				t.Errorf("%s: took %v, so a photo was taken: %v", tt.name, took, photo)
			}
		}
	})
}

// calibrateFrom sets start through c, so that c knows it, and runs the loop
// from there, logging each step.
func (c *cameraShooter) calibrateFrom(name, start string, p profile.Profile) (string, []calibrate.Step, error) {
	if err := c.SetShutter(context.Background(), start); err != nil {
		return "", nil, err
	}
	c.t.Logf("%s: from %s", name, start)
	var steps []calibrate.Step
	got, err := calibrate.Run(context.Background(), p, c, func(s calibrate.Step) {
		c.t.Logf("%s: photo %d at %s, green %.4f, %.2f stops, clipped %v", name, len(steps)+1, s.Shutter, s.Level, s.Error, s.Clipped)
		steps = append(steps, s)
	})
	return got, steps, err
}

// TestCalibrateTwiceOnTheFake runs TestCalibrate()'s flow on the fake: one
// shooter, runs in a row from other shutters. Each must settle.
func TestCalibrateTwiceOnTheFake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := &cameraShooter{t: t, cam: camera.NewFake()}
		p := profile.Profile{
			Name:           "test",
			SamplingRegion: profile.Region{X: 0, Y: 0, W: 0.2, H: 0.2},
			Target:         0.4,
			JPEGLevel:      0.5,
			Tolerance:      profile.MinTolerance,
		}
		for _, start := range []string{"1/50", "1/8", "1/4", "2"} {
			if got, _, err := c.calibrateFrom("from "+start, start, p); got != "1/13" || err != nil {
				t.Errorf("from %s: got %q, %v, want 1/13", start, got, err)
			}
		}
	})
}

// shutterNear returns the choice within 1/6 stop of seconds.
func shutterNear(choices []string, seconds float64) (string, bool) {
	for _, name := range choices {
		if s, err := camera.ShutterSeconds(name); err == nil && math.Abs(math.Log2(s/seconds)) < 1.0/6 {
			return name, true
		}
	}
	return "", false
}

// TestCalibrate needs a Canon EOS camera on USB with the mode dial on M, the
// lens on MF, a bare background along the left edge of the frame and a
// shutter of 1 s or faster that looks right, and COINBENCH_CAMERA=open. It
// takes a photo for the target, then runs the loop from other shutters. It
// puts the shutter back and deletes nothing from the card.
func TestCalibrate(t *testing.T) {
	if useUSB(t) != "open" {
		t.Skip("COINBENCH_CAMERA is not open")
	}
	cam, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := cam.Close(); err != nil {
			t.Errorf("THE CAMERA MAY STILL HAVE LIVE VIEW ON, look at its mirror: %v", err)
			return
		}
		t.Log("live view is off and the camera is closed")
	})
	first, choices, err := cam.Setting(camera.Shutter)
	if err != nil {
		t.Fatal(err)
	}
	seconds, err := camera.ShutterSeconds(first)
	if err != nil || seconds > camera.SlowestShutter {
		t.Fatalf("the shutter is %s, %v: set one of %v s or faster and start again", first, err, camera.SlowestShutter)
	}
	t.Cleanup(func() {
		if err := cam.SetSetting(camera.Shutter, first); err != nil {
			t.Errorf("putting the shutter back to %s: %v", first, err)
		}
		if now, _, err := cam.Setting(camera.Shutter); now != first || err != nil {
			t.Errorf("the shutter is %s, %v, want %s as before the test", now, err, first)
		}
	})

	shooter := &cameraShooter{t: t, cam: cam}
	region := profile.Region{X: 0.02, Y: 0.1, W: 0.1, H: 0.8}
	m, err := shooter.Measure(context.Background(), region)
	if err != nil {
		t.Fatal(err)
	}
	if m.Clipped > 0 || max(m.R, m.G, m.B) >= 1 {
		t.Fatalf("the background is clipped at %s: %+v", first, m)
	}
	t.Logf("the target is green %.4f at %s", m.G, first)
	p := profile.Profile{
		Name:           "test",
		SamplingRegion: region,
		Target:         m.G,
		JPEGLevel:      0.5,
		Tolerance:      profile.MinTolerance,
	}

	// The fastest choice of 2 s or slower. A photo at it takes long enough
	// for the time check to see, if the move to 1 s has not landed.
	slow := ""
	for _, name := range choices {
		if s, err := camera.ShutterSeconds(name); err == nil && s >= 2 {
			slow = name
		}
	}
	at := slices.Index(choices, first)
	for _, tt := range []struct {
		name  string
		stops float64 // from the first shutter, 0 for start
		start string
	}{
		{name: "2 stops slower", stops: 2},
		{name: "2 stops faster", stops: -2},
		{name: "4 stops slower", stops: 4},
		{name: "from 2 s or slower", start: slow},
	} {
		start := tt.start
		if tt.stops == 0 && start == "" {
			t.Logf("%s: skipped, as the camera offers no shutter of 2 s or slower", tt.name)
			continue
		}
		if tt.stops != 0 {
			var ok bool
			start, ok = shutterNear(choices, seconds*math.Exp2(tt.stops))
			if s, err := camera.ShutterSeconds(start); !ok || err != nil || s > camera.SlowestShutter {
				t.Logf("%s: skipped, as it would start slower than 1 s or past the end of the list", tt.name)
				continue
			}
		}
		got, steps, err := shooter.calibrateFrom(tt.name, start, p)
		if err != nil {
			t.Errorf("%s: %v", tt.name, err)
			continue
		}
		if i := slices.Index(choices, got); len(steps) > 6 || i < at-1 || i > at+1 {
			t.Errorf("%s: settled on %s after %d photos, want %s or a neighbour within 6", tt.name, got, len(steps), first)
		}
		if tt.stops == 4 && (len(steps) == 0 || !steps[0].Clipped) {
			t.Logf("%s: the background is not clipped 4 stops up, so the clipped steps are not shown", tt.name)
		}
	}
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

	// confirmed checks that the camera reported that this stop worked.
	d := cam.(*driver)
	confirmed := func(what string, stop func() error) {
		t.Helper()
		log := logOutput()
		defer log.stop()
		if err := stop(); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		t.Logf("%s: the log says %q", what, log.text())
		if !log.off() || !d.reports || d.live || d.unsure {
			t.Errorf("%s isn't confirmed: reports %v, live %v, unsure %v", what, d.reports, d.live, d.unsure)
		}
	}
	confirmed("StopLiveView()", cam.StopLiveView)
	time.Sleep(3 * time.Second)
	if took := frame(); took < 500*time.Millisecond {
		t.Errorf("the frame after the stop took %v, so live view was still on", took)
	}
	confirmed("the stop that Close() makes", func() error { return d.stopForGood(d.sendStop, d.config) })
	frame()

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

// TestRatioSetAtOpen needs a T3i on USB and COINBENCH_CAMERA=open. It sets the
// aspect ratio to 1:1 and wants the next Open() to set it back to 3:2, read in
// a new connection.
func TestRatioSetAtOpen(t *testing.T) {
	if useUSB(t) != "open" {
		t.Skip("COINBENCH_CAMERA is not open")
	}
	const restore = "the camera may still be at 1:1, put it back with: gphoto2 --set-config aspectratio=3:2"
	cam, err := Open()
	if err != nil {
		t.Fatal(err)
	}
	d := cam.(*driver)
	err = writeWhenReady(d.setConfig, "aspectratio", "1:1")
	ratio, _, readErr := d.config("aspectratio")
	if closeErr := cam.Close(); closeErr != nil {
		t.Errorf("Close: %v", closeErr)
	}
	if err != nil || readErr != nil || ratio != "1:1" {
		t.Fatalf("set 1:1: %v, read %q, %v. %s", err, ratio, readErr, restore)
	}

	start := time.Now()
	cam, err = Open()
	took := time.Since(start).Round(time.Millisecond)
	if err != nil {
		t.Fatalf("%v. %s", err, restore)
	}
	t.Logf("Open() with the set took %v", took)
	if err := cam.Close(); err != nil {
		t.Errorf("Close: %v", err)
	}

	ratio, err = ratioInNewConnection()
	if err != nil || ratio != "3:2" {
		t.Errorf("after Open(): got %q, %v in a new connection, want 3:2. %s", ratio, err, restore)
	}
}

// ratioInNewConnection reads the aspect ratio in a connection that sets
// nothing. Not with Open(), which would set it again if the last set was lost.
func ratioInNewConnection() (string, error) {
	d, err := newDriver()
	if err != nil {
		return "", err
	}
	defer d.Close()
	if err := d.connect(); err != nil {
		return "", err
	}
	ratio, _, err := d.config("aspectratio")
	return ratio, err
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
	// The T3i has the setting and a choice for its sensor. A camera without
	// them needs this relaxed.
	d, ok := cam.(*driver)
	if !ok {
		t.Fatalf("Open() returned a %T", cam)
	}
	ratio, choices, err := d.config("aspectratio")
	want, found := matchingRatio(choices, d.sensor)
	t.Logf("the aspect ratio is %q of %q, the match for %v is %q", ratio, choices, d.sensor, want)
	if err != nil || !found || ratio != want {
		t.Errorf("the aspect ratio: got %q, %v, want %q", ratio, err, want)
	}
	// Without the report, Close() goes by the camera's answer to the stop and
	// says nothing about it. So a libgphoto2 that words its log in another way
	// shows up here.
	if _, _, err := d.config("output"); err == nil && !d.reports {
		t.Error("the camera has the setting output, but nothing was logged about it while connecting")
	}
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
