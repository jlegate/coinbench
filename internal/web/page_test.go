package web

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
)

const (
	// How long Chrome gets to answer a command. On a slow disk, such as GitHub's
	// can be, its first start takes more than 10 seconds.
	answerTimeout = time.Minute

	// How long Chrome gets to end.
	endTimeout = 10 * time.Second
)

// clock runs before the page's script. From then on the page's time stands
// still and its timers don't run. passTime() moves the time and runs the
// timers that are waiting, one after the other and oldest first, however long
// each was set for.
const clock = `{
	let now = Date.now();
	let lastID = 0;
	window.timers = new Map();
	Date.now = () => now;
	window.setTimeout = (run) => {
		timers.set(++lastID, run);
		return lastID;
	};
	window.passTime = async (ms) => {
		now += ms;
		for (const [id, run] of [...timers]) {
			// A timer may have run already, from a passTime() in a timer.
			if (timers.delete(id)) {
				await run();
			}
		}
	};
}`

// sendDelay is how long the page waits before it sends a change.
const sendDelay = 250 * time.Millisecond

// page is the coinbench page in a headless Chrome. The test sends Chrome
// commands over one pipe and reads the answers from another. Each is a JSON
// object that ends in a zero byte.
type page struct {
	t        *testing.T
	ctx      context.Context // ends when Chrome has to
	commands *os.File
	answers  *os.File
	reader   *bufio.Reader
	tab      string // names the page's tab in a command
	lastID   int
	noAnswer bool // the last command got none
}

// startChrome starts a Chrome for this test alone. It shares nothing with a
// Chrome that is already running: it gets no environment, and one new folder
// as its home, profile and temporary folder. When the test ends, this Chrome
// is killed and the folder removed.
func startChrome(t *testing.T) *page {
	t.Helper()
	chrome, err := exec.LookPath("google-chrome-stable")
	if err != nil {
		t.Skip("google-chrome-stable is not installed")
	}
	commandsIn, commands, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	answers, answersOut, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	// Not t.TempDir(): that has the test's name in it, and Chrome doesn't
	// start in a folder with a long path.
	dir, err := os.MkdirTemp("", "coinbench-page-")
	if err != nil {
		t.Fatal(err)
	}
	// go test's timeout ends the test program at once, and the folder would
	// stay. So Chrome ends a little earlier.
	ctx := t.Context()
	if deadline, ok := t.Deadline(); ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithDeadlineCause(ctx, deadline.Add(-endTimeout), errors.New("go test's timeout is near"))
		t.Cleanup(cancel)
	}

	cmd := exec.CommandContext(ctx, chrome,
		"--headless",
		"--remote-debugging-pipe",
		"--user-data-dir="+dir,
		"--log-level=3", // print only what ends Chrome
		// Room for the whole picture, so a click on any part of it arrives. This
		// wide, the picture has the 1056 pixels of the camera's frames. In a
		// smaller one a click's rounding to a pixel is more than waitMagnified() allows.
		"--window-size=1488,1000",
		// Keep it from talking to Google.
		"--host-resolver-rules=MAP * ~NOTFOUND , EXCLUDE 127.0.0.1",
		"about:blank")
	cmd.Env = []string{"HOME=" + dir, "TMPDIR=" + dir}
	// Chrome reads commands from file 3 and writes answers to file 4.
	cmd.ExtraFiles = []*os.File{commandsIn, answersOut}
	var printed bytes.Buffer
	cmd.Stderr = &printed
	// Chrome is many processes. In a group of their own those that write into
	// the folder are all killed at once.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
	cmd.WaitDelay = endTimeout
	if err := cmd.Start(); err != nil {
		os.RemoveAll(dir)
		t.Fatalf("Chrome didn't start: %v", cmp.Or(context.Cause(ctx), err))
	}
	commandsIn.Close()
	answersOut.Close()

	// The folder goes when Chrome does, also while the test is stuck.
	removed := make(chan error, 1)
	go func() {
		cmd.Wait()
		removed <- os.RemoveAll(dir)
	}()
	p := &page{
		t:        t,
		ctx:      ctx,
		commands: commands,
		answers:  answers,
		reader:   bufio.NewReader(answers),
	}
	// The test's context has ended by now, and Chrome with it.
	t.Cleanup(func() {
		if err := <-removed; err != nil {
			t.Errorf("Chrome's folder is still there: %v", err)
		}
		if p.noAnswer {
			t.Logf("Chrome ended with %v and printed:\n%s", cmd.ProcessState, &printed)
		}
		commands.Close()
		answers.Close()
	})
	return p
}

// openPage opens the server's page in a Chrome of its own.
func openPage(t *testing.T, ts *testServer) *page {
	t.Helper()
	return openPageWith(t, ts, "")
}

// openPageWith also runs script before the page's own.
func openPageWith(t *testing.T, ts *testServer, script string) *page {
	t.Helper()
	p := startChrome(t)
	var tab struct {
		ID string `json:"targetId"`
	}
	p.call("Target.createTarget", map[string]any{"url": "about:blank"}, &tab)
	var attached struct {
		ID string `json:"sessionId"`
	}
	p.call("Target.attachToTarget", map[string]any{"targetId": tab.ID, "flatten": true}, &attached)
	p.tab = attached.ID
	// Without Page.enable Chrome doesn't run the script.
	p.call("Page.enable", nil, nil)
	p.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": clock + script}, nil)

	url := fmt.Sprintf("http://127.0.0.1:%d/", ts.port)
	var opened struct {
		Error string `json:"errorText"`
	}
	p.call("Page.navigate", map[string]any{"url": url}, &opened)
	if opened.Error != "" {
		t.Fatalf("Chrome can't open %s: %s", url, opened.Error)
	}
	// update() and measure() have each set their timer.
	waitFor(t, "the page to load", func() bool {
		return p.js(`document.readyState == "complete" && timers.size == 2`) == "true"
	})
	return p
}

// call sends Chrome a command and waits for the answer. It stores the answer
// in result, unless that is nil.
func (p *page) call(method string, params, result any) {
	p.t.Helper()
	p.lastID++
	command, err := json.Marshal(map[string]any{
		"id":        p.lastID,
		"method":    method,
		"params":    params,
		"sessionId": p.tab,
	})
	if err != nil {
		p.t.Fatal(err)
	}
	// A failed write shows as no answer.
	p.commands.Write(append(command, 0))
	p.answers.SetReadDeadline(time.Now().Add(answerTimeout))
	for {
		message, err := p.reader.ReadBytes(0)
		if err != nil {
			p.noAnswer = true
			// The context has the reason if the test ended Chrome.
			p.t.Fatalf("no answer from Chrome to %s: %v", method, cmp.Or(context.Cause(p.ctx), err))
		}
		var answer struct {
			ID     int             `json:"id"`
			Result json.RawMessage `json:"result"`
			Error  json.RawMessage `json:"error"`
		}
		if err := json.Unmarshal(bytes.TrimSuffix(message, []byte{0}), &answer); err != nil {
			p.t.Fatalf("Chrome sent %q: %v", message, err)
		}
		if answer.ID != p.lastID {
			continue // news from Chrome that nobody asked for
		}
		if answer.Error != nil {
			p.t.Fatalf("Chrome refused %s: %s", method, answer.Error)
		}
		if result != nil {
			if err := json.Unmarshal(answer.Result, result); err != nil {
				p.t.Fatalf("Chrome answered %s with %s: %v", method, answer.Result, err)
			}
		}
		return
	}
}

// js runs JavaScript in the page and returns its value as JSON. For a promise
// it waits and returns what the promise gives. Characters beyond ASCII come as
// escapes, such as \u0192.
func (p *page) js(script string) string {
	p.t.Helper()
	var answer struct {
		Result struct {
			Value       json.RawMessage `json:"value"`
			Description string          `json:"description"`
		} `json:"result"`
		// Set when the script threw. The result is what it threw then.
		Exception json.RawMessage `json:"exceptionDetails"`
	}
	p.call("Runtime.evaluate", map[string]any{"expression": script, "returnByValue": true, "awaitPromise": true}, &answer)
	if answer.Exception != nil {
		p.t.Fatalf("%s\nthrew %s", script, cmp.Or(answer.Result.Description, string(answer.Result.Value)))
	}
	return string(answer.Result.Value)
}

// jsInto runs JavaScript in the page and stores its value in result.
func (p *page) jsInto(result any, script string) {
	p.t.Helper()
	if err := json.Unmarshal([]byte(p.js(script)), result); err != nil {
		p.t.Fatalf("%s: %v", script, err)
	}
}

// shows returns what a person sees on the page, as JSON.
func (p *page) shows() string {
	p.t.Helper()
	return p.js(`({
		camera: document.getElementById("camera").textContent,
		live: document.getElementById("live").checkVisibility() && (document.getElementById("live").naturalWidth > 0 || "no frame"),
		paused: document.getElementById("paused").checkVisibility(),
		exposure: document.getElementById("exposure").checkVisibility(),
		magnify: document.getElementById("magnify").checkVisibility(),
		photo: document.getElementById("photo").checkVisibility(),
	})`)
}

const (
	watching = `{"camera":"Fake camera","live":true,"paused":false,"exposure":true,"magnify":true,"photo":true}`
	paused   = `{"camera":"Fake camera","live":false,"paused":true,"exposure":false,"magnify":false,"photo":false}`
)

func (p *page) waitShows(want string) {
	p.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := p.shows()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("the page shows %s, want %s", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// wantShows fails unless the page shows want now.
func (p *page) wantShows(when, want string) {
	p.t.Helper()
	if got := p.shows(); got != want {
		p.t.Fatalf("%s the page shows %s, want %s", when, got, want)
	}
}

func (p *page) passTime(d time.Duration) {
	p.t.Helper()
	p.js(fmt.Sprintf("passTime(%d)", d.Milliseconds()))
}

func TestPageAfterTheCameraWasAway(t *testing.T) {
	t.Parallel()
	first, second := newTestCamera(), camera.NewFake()
	ts := startServer(t, cameras(first, second))
	ts.waitStatus(t, "", connected)
	p := openWatching(t, ts)

	stream := strings.Trim(p.js("stream"), `"`)
	first.Disconnect()
	// Connected again, but the page's stream is gone.
	ts.waitStatus(t, "?stream="+stream, connected)
	p.passTime(time.Second)
	waitFor(t, "the page to start live view again", second.LiveView)
	p.waitExposure("on the second camera", "100 1/13 8", "")
}

func TestPageAfterARestart(t *testing.T) {
	t.Parallel()
	ts := startConnected(t, camera.NewFake())
	p := openPage(t, ts)
	p.waitShows(watching)

	ts.shutDown(t)
	p.passTime(time.Second)
	p.wantShows("with coinbench stopped", `{"camera":"coinbench is not running","live":false,"paused":false,"exposure":false,"magnify":false,"photo":false}`)

	second := camera.NewFake()
	restarted := startServerOn(t, ts.port, cameras(second))
	restarted.waitStatus(t, "", connected)
	p.passTime(time.Second)
	waitFor(t, "the page to start live view again", second.LiveView)
}

const idleLimit = 10 * time.Minute

// What a mouse, a keyboard and a touch screen send, as Chrome names it.
var inputs = []struct {
	name   string
	method string
	params string
}{
	{"mouse move", "Input.dispatchMouseEvent", `{"type": "mouseMoved", "x": 300, "y": 300}`},
	{"mouse button", "Input.dispatchMouseEvent", `{"type": "mousePressed", "x": 300, "y": 300, "button": "left"}`},
	{"mouse wheel", "Input.dispatchMouseEvent", `{"type": "mouseWheel", "x": 300, "y": 300, "deltaX": 0, "deltaY": 20}`},
	{"key", "Input.dispatchKeyEvent", `{"type": "keyDown", "key": "a"}`},
	{"touch", "Input.dispatchTouchEvent", `{"type": "touchStart", "touchPoints": [{"x": 300, "y": 300}]}`},
}

// input gives the page real input and waits until the page has seen it.
// Chrome holds a wheel event back until it draws the next frame.
func (p *page) input(method, params string) {
	p.t.Helper()
	p.call(method, json.RawMessage(params), nil)
	p.js("new Promise((seen) => requestAnimationFrame(() => requestAnimationFrame(seen)))")
}

// openWatching opens the page and waits for live view.
func openWatching(t *testing.T, ts *testServer) *page {
	t.Helper()
	p := openPage(t, ts)
	p.waitShows(watching)
	return p
}

// watchingPage does the same on a fake camera.
func watchingPage(t *testing.T) (*page, *camera.Fake) {
	t.Helper()
	fake := camera.NewFake()
	return openWatching(t, startConnected(t, fake)), fake
}

// wantPaused also waits until the page's stream is closed.
func (p *page) wantPaused(fake *camera.Fake, when string) {
	p.t.Helper()
	p.wantShows(when, paused)
	waitFor(p.t, "the paused page to close its stream", func() bool {
		return !fake.LiveView()
	})
}

func TestPagePauses(t *testing.T) {
	t.Parallel()
	p, ts, cam := photoPage(t)
	p.typeID("1")
	p.click("take-photo")
	saved := ts.savedNote("1-obverse.dng")
	p.waitPhotoNote("after a photo", saved)
	p.passTime(idleLimit - time.Millisecond)
	p.wantShows("1 ms before the limit", watching)
	p.passTime(time.Millisecond)
	p.wantPaused(cam.Fake, "at the limit")
	p.wantPhotoNote("at the limit", saved)

	// Another page's photo leaves the note of a paused page as it is.
	letGo := hold(t, cam)
	answer := ts.captureLater(captureOf("2", "obverse", false))
	cam.waitPhotos(t, 2)
	p.passTime(time.Second)
	p.wantPhotoNote("paused, during another page's photo", saved)
	letGo()
	wantCode(t, answer, http.StatusCreated)
}

func TestInputStartsTheTimeOver(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.passTime(idleLimit - time.Millisecond)
	for _, input := range inputs {
		p.input(input.method, input.params)
		p.passTime(idleLimit - time.Millisecond)
		p.wantShows("1 ms before the limit after "+input.name, watching)
	}
	// A screen reader can send a click or a change with no pointer or key.
	p.nudge("Shutter darker")
	p.passTime(idleLimit - time.Millisecond)
	p.wantShows("1 ms before the limit after a click", watching)
	p.choose("shutter=1/60")
	p.passTime(idleLimit - time.Millisecond)
	p.wantShows("1 ms before the limit after a change", watching)
	p.passTime(time.Millisecond)
	p.wantPaused(fake, "at the limit after the last input")
}

func TestStartButton(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.passTime(idleLimit)
	p.wantPaused(fake, "at the limit")

	for _, input := range inputs {
		p.input(input.method, input.params)
		p.passTime(time.Second)
		p.wantShows("after "+input.name, paused)
	}

	// Long after the last input, and without any: that is how a screen
	// reader presses a button.
	p.passTime(idleLimit)
	p.js(`document.getElementById("start").click()`)
	p.passTime(time.Second)
	p.waitShows(watching)
	p.passTime(idleLimit - time.Second - time.Millisecond)
	p.wantShows("1 ms before the limit after the button", watching)
	p.passTime(time.Millisecond)
	p.wantPaused(fake, "at the limit after the button")
}

func TestPausedPageWhenTheCameraComesBack(t *testing.T) {
	t.Parallel()
	first, second := camera.NewFake(), camera.NewFake()
	// open() waits until the test plugs a camera in.
	plugIn := make(chan camera.Camera, 1)
	plugIn <- first
	ts := startServer(t, func() (camera.Camera, error) {
		if cam, ok := <-plugIn; ok {
			return cam, nil
		}
		return openFails()
	})
	// Close() waits for open().
	t.Cleanup(func() { close(plugIn) })
	ts.waitStatus(t, "", connected)
	p := openPage(t, ts)
	p.waitShows(watching)

	const noCamera = "No camera: camera disconnected. Still looking for it."
	first.Disconnect()
	ts.waitStatus(t, "", `{"camera":{"connected":false,"error":"camera disconnected"}}`)
	p.passTime(idleLimit - time.Millisecond)
	p.wantShows("without a camera", `{"camera":"`+noCamera+`","live":false,"paused":false,"exposure":false,"magnify":false,"photo":false}`)
	p.passTime(time.Millisecond)
	p.wantShows("at the limit without a camera", `{"camera":"`+noCamera+`","live":false,"paused":true,"exposure":false,"magnify":false,"photo":false}`)

	plugIn <- second
	ts.waitStatus(t, "", connected)
	p.passTime(time.Second)
	p.passTime(time.Second)
	p.wantShows("with the camera back", paused)

	p.js(`document.getElementById("start").click()`)
	p.passTime(time.Second)
	p.waitShows(watching)
	waitFor(t, "live view on the second camera", second.LiveView)
}

// waitExposure waits until the exposure controls show these values and this
// note. Until passTime() the page only moves on with the answer to a change.
// A value in brackets can't be changed.
func (p *page) waitExposure(when, values, note string) {
	p.t.Helper()
	want := fmt.Sprintf("%q", values+" / "+note)
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := p.js(`Array.from(document.querySelectorAll("#exposure select"),
			(select) => select.matches(":disabled") ? "[" + select.value + "]" : select.value).join(" ") +
			" / " + document.getElementById("exposure-note").textContent`)
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("%s the exposure controls show %s, want %s", when, got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// wantChoices checks a dropdown's list. A choice in brackets can't be chosen.
func (p *page) wantChoices(s camera.Setting, want ...string) {
	p.t.Helper()
	got := p.js(fmt.Sprintf(`Array.from(document.getElementById(%q).options,
		(option) => option.disabled ? "[" + option.text + "]" : option.text).join(" ")`, s))
	if got != fmt.Sprintf("%q", strings.Join(want, " ")) {
		p.t.Errorf("the choices for %s are %s, want %q", s, got, want)
	}
}

// wantButtons checks which of the buttons can be pressed.
func (p *page) wantButtons(when, want string) {
	p.t.Helper()
	got := p.js(`Array.from(document.querySelectorAll("#exposure button:enabled"), (button) => button.ariaLabel).join()`)
	if got != fmt.Sprintf("%q", want) {
		p.t.Errorf("%s the buttons that can be pressed are %s, want %q", when, got, want)
	}
}

// nudge presses a button the way a screen reader does, with a click alone.
func (p *page) nudge(label string) {
	p.t.Helper()
	p.js(fmt.Sprintf(`document.querySelector('[aria-label=%q]').click()`, label))
}

// send lets the time pass that the page waits before it sends changes. The
// update() that is due runs first.
func (p *page) send() {
	p.t.Helper()
	p.passTime(sendDelay)
}

// choose picks values in the same instant, such as "iso=200". The page sees
// what it sees when a screen reader does that.
func (p *page) choose(changes ...string) {
	p.t.Helper()
	var script strings.Builder
	for _, change := range changes {
		id, value, _ := strings.Cut(change, "=")
		fmt.Fprintf(&script, `
			document.getElementById(%[1]q).value = %[2]q;
			document.getElementById(%[1]q).dispatchEvent(new Event("change", { bubbles: true }));`, id, value)
	}
	p.js(script.String())
}

// press presses and releases a key, as Chrome names and numbers it.
func (p *page) press(key string, code int) {
	p.t.Helper()
	for _, kind := range []string{"keyDown", "keyUp"} {
		p.input("Input.dispatchKeyEvent", fmt.Sprintf(`{"type": %q, "key": %q, "code": %q, "windowsVirtualKeyCode": %d}`, kind, key, key, code))
	}
}

// countWrites counts from now on how often the page puts new content into
// the exposure controls. The count is in "writes".
func (p *page) countWrites() {
	p.t.Helper()
	p.js(`{
		window.writes = 0;
		const count = (records) => { writes += records.length; };
		new MutationObserver(count).observe(document.getElementById("exposure"), { subtree: true, childList: true });
	}`)
}

func TestExposureControls(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.waitExposure("on the fake camera", "100 1/13 8", "")
	for _, s := range []camera.Setting{camera.ISO, camera.Shutter, camera.Aperture} {
		_, choices, err := fake.Setting(s)
		if err != nil {
			t.Fatal(err)
		}
		p.wantChoices(s, choices...)
	}
	// What a screen reader says: each dropdown's label, each button with the
	// word that it shows, and the note when it changes.
	names := p.js(`[
		...Array.from(document.querySelectorAll("#exposure select"), (select) => select.labels[0].textContent),
		...Array.from(document.querySelectorAll("#exposure button"), (button) => button.ariaLabel.endsWith(button.textContent.toLowerCase())),
		document.getElementById("exposure-note").role,
	].join()`)
	if want := `"ISO,Shutter,Aperture,true,true,true,true,true,true,status"`; names != want {
		t.Errorf("the names are %s, want %s", names, want)
	}
}

func TestNudge(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	p := openWatching(t, startConnected(t, cam))
	stream := p.js("stream")
	p.wantButtons("at the lowest ISO", "ISO brighter,Shutter darker,Shutter brighter,Aperture darker,Aperture brighter")
	p.nudge("ISO brighter")
	p.wantButtons("at the highest ISO", "ISO darker,Shutter darker,Shutter brighter,Aperture darker,Aperture brighter")
	p.send()
	cam.waitValue(t, camera.ISO, "400")

	for _, tt := range []struct {
		button  string
		setting camera.Setting
		want    string
	}{
		{"ISO darker", camera.ISO, "100"},
		{"Shutter darker", camera.Shutter, "1/90"},
		{"Shutter darker", camera.Shutter, "1/125"},
		{"Shutter brighter", camera.Shutter, "1/90"},
		{"Aperture brighter", camera.Aperture, "6.7"},
		{"Aperture brighter", camera.Aperture, "5.6"},
		{"Aperture darker", camera.Aperture, "6.7"},
	} {
		p.nudge(tt.button)
		p.send()
		cam.waitValue(t, tt.setting, tt.want)
	}
	p.passTime(time.Second)
	p.waitExposure("after the steps", "100 1/90 6.7", "")
	cam.wantCalls(t, 30, "iso=400 iso=100 shutter=1/90 shutter=1/125 shutter=1/90 aperture=6.7 aperture=5.6 aperture=6.7")
	p.wantShows("after the steps", watching)
	if got := p.js("stream"); got != stream {
		t.Errorf("the page has started live view again: stream %s, was %s", got, stream)
	}
}

func TestPageFollowsTheCamera(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	ts := startConnected(t, cam)
	p := openWatching(t, ts)

	// Another page changes a setting.
	ts.wantAnswer(t, "PUT", change(camera.Shutter, "1/125"), http.StatusNoContent, "")
	p.passTime(time.Second)
	p.waitExposure("after another page's change", "100 1/125 8", "")

	// Another lens, with as many apertures as the last one had.
	cam.set(func() { cam.settings[camera.Aperture] = offers("8", "2.8 4 5.6 8 11") })
	p.passTime(time.Second)
	p.wantChoices(camera.Aperture, "2.8", "4", "5.6", "8", "11")
	p.nudge("Aperture brighter")
	p.send()
	cam.waitValue(t, camera.Aperture, "5.6")

	// The camera's names are used as they are, spaces included.
	cam.set(func() {
		cam.settings[camera.Aperture] = setting{
			Value:   " 8",
			Choices: []string{"5.6", " 8", "11  mm"},
		}
	})
	p.passTime(time.Second)
	p.nudge("Aperture darker")
	p.send()
	cam.waitValue(t, camera.Aperture, "11  mm")
}

func TestRefusedChange(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	p := openWatching(t, startConnected(t, cam))
	// Back to what the last read brought, here another page's change.
	cam.set(func() {
		cam.settings[camera.Shutter] = offers("1/45", "1/30 1/45 1/60 1/90 1/125")
		cam.refuse = errors.New("the camera said no")
	})
	p.passTime(time.Second)
	p.choose("shutter=1/30")
	p.send()
	p.waitExposure("after a refused change", "100 1/45 8", "Not changed: the camera said no")

	cam.set(func() { cam.refuse = nil })
	p.choose("shutter=1/90")
	p.send()
	waitFor(t, "the answer to the change", func() bool {
		return p.js("settings.shutter.value") == `"1/90"`
	})

	// Back to the last change that worked, which no read has brought yet.
	cam.set(func() { cam.refuse = errors.New("the camera said no") })
	p.choose("shutter=1/125")
	p.send()
	p.waitExposure("after a refused change", "100 1/90 8", "Not changed: the camera said no")
	p.wantButtons("after a refused change", "ISO brighter,Shutter darker,Shutter brighter,Aperture darker,Aperture brighter")
	p.passTime(time.Second)
	p.waitExposure("an update after a refused change", "100 1/90 8", "Not changed: the camera said no")

	cam.set(func() { cam.refuse = nil })
	p.choose("iso=400")
	p.send()
	cam.waitValue(t, camera.ISO, "400")
	p.waitExposure("after a change that worked", "400 1/90 8", "")
}

// In one dropdown only the last change is sent.
func TestRefusedChangeBeforeAnother(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		second string
		sent   string
		values string
		note   string
	}{
		{"in the same dropdown", "shutter=1/30", "shutter=1/30", "100 1/30 8", ""},
		{"in another dropdown", "iso=400", "iso=400 shutter=1/125", "400 1/60 8", `Not changed: the camera does not offer that value: shutter "1/125"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cam := newTestCamera()
			p := openWatching(t, startConnected(t, cam))
			// The page doesn't know yet that 1/125 is gone.
			cam.set(func() { cam.settings[camera.Shutter] = offers("1/60", "1/30 1/60") })
			p.choose("shutter=1/125", tt.second)
			p.send()
			cam.mu.Lock()
			sent := slices.Sorted(slices.Values(cam.changes))
			cam.mu.Unlock()
			if got := strings.Join(sent, " "); got != tt.sent {
				t.Errorf("the camera was set %q, want %q", got, tt.sent)
			}
			p.passTime(time.Second)
			p.waitExposure("after the answers", tt.values, tt.note)
		})
	}
}

// A refusal that comes after a newer choice in the same dropdown is left out,
// so the newer choice is still sent.
func TestRefusedChangeAfterANewerOne(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	p := openWatching(t, startConnected(t, cam))
	cam.set(func() { cam.settings[camera.Shutter] = offers("1/60", "1/30 1/60") })
	p.js(`{
		const send = window.fetch;
		window.fetch = async (...request) => {
			if (request[1]?.method !== "PUT") {
				return send(...request);
			}
			window.fetch = send;
			const answer = send(...request);
			const shutter = document.getElementById("shutter");
			shutter.value = "1/30";
			shutter.dispatchEvent(new Event("change", { bubbles: true }));
			return answer;
		};
	}`)
	p.choose("shutter=1/125")
	p.send()
	p.waitExposure("after the refusal", "100 1/30 8", "")
	p.send()
	cam.waitValue(t, camera.Shutter, "1/30")
}

// A held key or fast clicks show each step at once and send only the last.
func TestStepsSentOnce(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	p := openWatching(t, startConnected(t, cam))
	p.nudge("Shutter darker")
	p.passTime(sendDelay - time.Millisecond)
	p.nudge("Shutter darker")
	p.passTime(sendDelay - time.Millisecond)
	p.waitExposure("before the steps are sent", "100 1/125 8", "")
	cam.wantCalls(t, 9, "")
	p.send()
	cam.wantCalls(t, 12, "shutter=1/125")
	p.waitExposure("after the steps are sent", "100 1/125 8", "")
}

func TestReadFromBeforeAChange(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	p := openWatching(t, startConnected(t, cam))
	// Presses the button when the next read has been answered, before the
	// page sees that answer.
	p.js(`{
		const send = window.fetch;
		window.fetch = async (...request) => {
			const answer = await send(...request);
			if (request[0] === "/api/settings") {
				window.fetch = send;
				document.querySelector("[aria-label='Shutter darker']").click();
			}
			return answer;
		};
	}`)
	p.passTime(time.Second)
	p.waitExposure("after an answer from before the change", "100 1/90 8", "")
	// The next step starts from what was chosen.
	p.nudge("Shutter darker")
	p.send()
	cam.waitValue(t, camera.Shutter, "1/125")
}

// A read that the camera answered before a change was sent.
func TestReadDuringAChange(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	p := openWatching(t, startConnected(t, cam))
	p.js(`{
		const send = window.fetch;
		window.fetch = async (...request) => {
			if (request[0] !== "/api/settings" || request[1]) {
				return send(...request);
			}
			window.fetch = send;
			const answer = await send(...request);
			await passTime(0);
			return answer;
		};
	}`)
	p.nudge("Shutter darker")
	p.passTime(time.Second)
	cam.waitValue(t, camera.Shutter, "1/90")
	p.waitExposure("after a read from before the change", "100 1/90 8", "")
}

func TestDialOffM(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	cam.fail = camera.ErrNotManual
	p := openWatching(t, startConnected(t, cam))
	const offM = "Can't set the exposure: the mode dial is not on M"
	p.waitExposure("with the dial off M from the start", "[] [] []", offM)
	p.wantButtons("with the dial off M", "")
	// A screen reader would read the note out again.
	p.countWrites()
	p.passTime(time.Second)
	if got := p.js("writes"); got != "0" {
		t.Errorf("an update with the dial still off M wrote into the controls %s times", got)
	}

	// Any other failed read shows the same way.
	cam.set(func() { cam.fail = errors.New("the camera said no") })
	p.passTime(time.Second)
	p.waitExposure("with a read that failed", "[] [] []", "Can't set the exposure: the camera said no")

	cam.set(func() { cam.fail = nil })
	p.passTime(time.Second)
	p.waitExposure("with the dial turned to M", "100 1/60 8", "")

	// The page only notices with its next read.
	cam.set(func() { cam.fail = camera.ErrNotManual })
	p.choose("iso=400")
	p.send()
	p.waitExposure("after a change with the dial off M", "100 1/60 8", "Not changed: the mode dial is not on M")
	p.passTime(time.Second)
	p.waitExposure("with the dial turned off M", "[] [] []", offM)
	p.wantShows("with the dial turned off M", watching)
}

func TestBusyCamera(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	cam.fail = errBusy
	p := openPage(t, startConnected(t, cam))
	// The controls stay away until a read has been answered.
	p.waitShows(`{"camera":"Fake camera","live":true,"paused":false,"exposure":false,"magnify":true,"photo":true}`)
	cam.set(func() { cam.fail = nil })
	p.passTime(time.Second)
	p.waitExposure("with the camera free", "100 1/60 8", "")

	cam.set(func() { cam.fail = errBusy })
	p.choose("shutter=1/90")
	p.send()
	p.waitExposure("after a change that the camera was too busy for", "100 1/60 8", "Not changed: the camera is busy")
	p.passTime(time.Second)
	p.waitExposure("with the camera still busy", "100 1/60 8", "Not changed: the camera is busy")
	p.wantShows("with the camera still busy", watching)

	cam.set(func() { cam.fail = fmt.Errorf("%w, try again (libgphoto2 error -110)", camera.ErrNotReady) })
	const notReady = "Not changed: the camera is not ready, try again (libgphoto2 error -110)"
	p.choose("iso=400")
	p.send()
	p.waitExposure("after a change that the camera was not ready for", "100 1/60 8", notReady)
	p.passTime(time.Second)
	p.waitExposure("with the camera still not ready", "100 1/60 8", notReady)
	p.wantShows("with the camera still not ready", watching)
}

func TestValueOutsideTheChoices(t *testing.T) {
	t.Parallel()
	cam := newBulbCamera()
	p := openWatching(t, startConnected(t, cam))
	p.waitExposure("on bulb, with a lens without contacts", "100 bulb [implicit auto]", "")
	p.wantChoices(camera.Shutter, "[bulb]", "0.5", "1/13")
	p.wantChoices(camera.Aperture, "[implicit auto]")
	p.wantButtons("on bulb, with a lens without contacts", "ISO brighter")

	p.choose("shutter=0.5")
	p.wantButtons("after leaving bulb", "ISO brighter,Shutter darker")
	p.send()
	cam.waitValue(t, camera.Shutter, "0.5")
	p.passTime(time.Second)
	p.waitExposure("an update after leaving bulb", "100 0.5 [implicit auto]", "")
	p.wantChoices(camera.Shutter, "0.5", "1/13")

	cam.set(func() { cam.settings[camera.Aperture] = offers("8", "5.6 8 11") })
	p.passTime(time.Second)
	p.waitExposure("with a lens that has contacts", "100 0.5 8", "")
}

func TestPausedPageLeavesTheCameraAlone(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	p := openWatching(t, startConnected(t, cam))
	p.passTime(time.Second)
	cam.wantCalls(t, 6, "")
	p.passTime(idleLimit)
	p.wantShows("at the limit", paused)
	p.passTime(time.Second)
	cam.wantCalls(t, 6, "")
}

func TestOpenDropdown(t *testing.T) {
	t.Parallel()
	cam := newTestCamera()
	p := openWatching(t, startConnected(t, cam))
	at := p.js(`(() => {
		const box = document.getElementById("shutter").getBoundingClientRect();
		return { x: box.x + box.width / 2, y: box.y + box.height / 2, button: "left", clickCount: 1 };
	})()`)
	for _, kind := range []string{"mousePressed", "mouseReleased"} {
		p.input("Input.dispatchMouseEvent", fmt.Sprintf(`{"type": %q, %s`, kind, at[1:]))
	}
	// In the open list the arrow moves on by two, and only Enter chooses.
	p.press("ArrowDown", 40)
	p.press("ArrowDown", 40)
	p.countWrites()
	p.passTime(time.Second)
	if got := p.js(`[document.getElementById("shutter").matches(":open"), writes].join()`); got != `"true,0"` {
		t.Errorf("after an update that brought nothing new, open and the writes into the controls are %s, want true and 0", got)
	}
	cam.wantCalls(t, 6, "")
	p.press("Enter", 13)
	p.send()
	cam.waitValue(t, camera.Shutter, "1/125")
}
