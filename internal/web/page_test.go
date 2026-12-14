package web

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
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
// still and its timer doesn't run. passTime() moves the time and runs the
// update() that the page asked for.
const clock = `{
	let now = Date.now();
	Date.now = () => now;
	window.setTimeout = (run) => { window.nextUpdate = run; };
	window.passTime = (ms) => {
		now += ms;
		return nextUpdate();
	};
}`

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
	p.call("Page.addScriptToEvaluateOnNewDocument", map[string]any{"source": clock}, nil)

	url := fmt.Sprintf("http://127.0.0.1:%d/", ts.port)
	var opened struct {
		Error string `json:"errorText"`
	}
	p.call("Page.navigate", map[string]any{"url": url}, &opened)
	if opened.Error != "" {
		t.Fatalf("Chrome can't open %s: %s", url, opened.Error)
	}
	waitFor(t, "the page to load", func() bool {
		return p.js(`document.readyState == "complete" && typeof nextUpdate == "function"`) == "true"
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

// shows returns what a person sees on the page, as JSON.
func (p *page) shows() string {
	p.t.Helper()
	return p.js(`({
		camera: document.getElementById("camera").textContent,
		live: document.getElementById("live").checkVisibility() && (document.getElementById("live").naturalWidth > 0 || "no frame"),
		paused: document.getElementById("paused").checkVisibility(),
	})`)
}

const (
	watching = `{"camera":"Fake camera","live":true,"paused":false}`
	paused   = `{"camera":"Fake camera","live":false,"paused":true}`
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
	first, second := camera.NewFake(), camera.NewFake()
	ts := startServer(t, cameras(first, second))
	ts.waitStatus(t, "", connected)
	p := openPage(t, ts)
	p.waitShows(watching)

	stream := strings.Trim(p.js("stream"), `"`)
	first.Disconnect()
	// Connected again, but the page's stream is gone.
	ts.waitStatus(t, "?stream="+stream, connected)
	p.passTime(time.Second)
	waitFor(t, "the page to start live view again", second.LiveView)
}

func TestPageAfterARestart(t *testing.T) {
	t.Parallel()
	ts := startConnected(t, camera.NewFake())
	p := openPage(t, ts)
	p.waitShows(watching)

	ts.shutDown(t)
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

// watchingPage opens the page on a fake camera and waits for live view.
func watchingPage(t *testing.T) (*page, *camera.Fake) {
	t.Helper()
	fake := camera.NewFake()
	p := openPage(t, startConnected(t, fake))
	p.waitShows(watching)
	return p, fake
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
	p, fake := watchingPage(t)
	p.passTime(idleLimit - time.Millisecond)
	p.wantShows("1 ms before the limit", watching)
	p.passTime(time.Millisecond)
	p.wantPaused(fake, "at the limit")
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
	p.wantShows("without a camera", `{"camera":"`+noCamera+`","live":false,"paused":false}`)
	p.passTime(time.Millisecond)
	p.wantShows("at the limit without a camera", `{"camera":"`+noCamera+`","live":false,"paused":true}`)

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
