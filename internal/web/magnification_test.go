package web

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
)

const wholeFrame = `{"zoom":1,"part":{"x":0,"y":0,"w":1,"h":1},"choices":[1,5]}`

// zoomCamera is the fake with a list of the views it was asked for, and
// with its own choices if it has any.
type zoomCamera struct {
	*camera.Fake
	mu      sync.Mutex
	choices []float64
	refuse  error    // what SetMagnification() returns
	asked   []string // calls of SetMagnification(), such as "5 at 0.5,0.5"
}

func (c *zoomCamera) MagnificationChoices() []float64 {
	if c.choices != nil {
		return c.choices
	}
	return c.Fake.MagnificationChoices()
}

func (c *zoomCamera) SetMagnification(zoom, x, y float64) error {
	c.mu.Lock()
	c.asked = append(c.asked, fmt.Sprintf("%v at %v,%v", zoom, x, y))
	refuse := c.refuse
	c.mu.Unlock()
	if refuse != nil {
		return refuse
	}
	if _, err := camera.MagnifiedPart(c.MagnificationChoices(), zoom, x, y); err != nil {
		return err
	}
	return c.Fake.SetMagnification(zoom, x, y)
}

func (c *zoomCamera) wantAsked(t *testing.T, want string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if got := strings.Join(c.asked, ", "); got != want {
		t.Errorf("the camera was asked for %q, want %q", got, want)
	}
}

// watch turns live view on and waits for the first frame.
func (ts *testServer) watch(t *testing.T) {
	t.Helper()
	readFrame(t, partReader(t, openStream(t, t.Context(), ts)))
}

// wantView sends a request to /api/magnification and checks the status and
// the whole body.
func (ts *testServer) wantView(t *testing.T, method, body string, wantCode int, want string) {
	t.Helper()
	resp, got := ts.send(t, method, "/api/magnification", body, nil)
	if resp.StatusCode != wantCode || strings.TrimSpace(got) != want {
		t.Errorf("%s %s: got %d %s, want %d %s", method, body, resp.StatusCode, got, wantCode, want)
	}
}

func TestMagnification(t *testing.T) {
	ts := startConnected(t, camera.NewFake())
	ts.watch(t)
	ts.wantView(t, "GET", "", http.StatusOK, wholeFrame)
	for _, tt := range []struct {
		body string
		want string
	}{
		{`{"zoom":5,"x":0.5,"y":0.5}`, `{"zoom":5,"part":{"x":0.4,"y":0.4,"w":0.2,"h":0.2},"choices":[1,5]}`},
		{`{"zoom":5,"x":0.25,"y":0.75}`, `{"zoom":5,"part":{"x":0.15,"y":0.65,"w":0.2,"h":0.2},"choices":[1,5]}`},
		// Near an edge the camera moves the part.
		{`{"zoom":5,"x":0,"y":0}`, `{"zoom":5,"part":{"x":0,"y":0,"w":0.2,"h":0.2},"choices":[1,5]}`},
		{`{"zoom":5,"x":1,"y":1}`, `{"zoom":5,"part":{"x":0.8,"y":0.8,"w":0.2,"h":0.2},"choices":[1,5]}`},
		{`{"zoom":5,"x":0.05,"y":0.5}`, `{"zoom":5,"part":{"x":0,"y":0.4,"w":0.2,"h":0.2},"choices":[1,5]}`},
		{`{"zoom":5,"x":0.5,"y":0.95}`, `{"zoom":5,"part":{"x":0.4,"y":0.8,"w":0.2,"h":0.2},"choices":[1,5]}`},
		// The place is not used at 1x.
		{`{"zoom":1,"x":7,"y":-7}`, wholeFrame},
	} {
		ts.wantView(t, "PUT", tt.body, http.StatusOK, tt.want)
		ts.wantView(t, "GET", "", http.StatusOK, tt.want)
	}
}

func TestBadMagnification(t *testing.T) {
	cam := &zoomCamera{Fake: camera.NewFake()}
	ts := startConnected(t, cam)
	ts.watch(t)
	const there = `{"zoom":5,"part":{"x":0.4,"y":0.4,"w":0.2,"h":0.2},"choices":[1,5]}`
	ts.wantView(t, "PUT", `{"zoom":5,"x":0.5,"y":0.5}`, http.StatusOK, there)
	const notOffered = `{"error":"the camera does not offer that value: `
	for _, tt := range []struct {
		body string
		want string // how the answer starts
	}{
		{`{"zoom":10,"x":0.5,"y":0.5}`, notOffered + `magnification 10"}`},
		{`{"zoom":2,"x":0.5,"y":0.5}`, notOffered + `magnification 2"}`},
		{`{"zoom":0,"x":0.5,"y":0.5}`, notOffered + `magnification 0"}`},
		{`{"zoom":-5,"x":0.5,"y":0.5}`, notOffered + `magnification -5"}`},
		{`{"zoom":5.5,"x":0.5,"y":0.5}`, notOffered + `magnification 5.5"}`},
		{`{"zoom":5,"x":-0.01,"y":0.5}`, notOffered + `position -0.01,0.5"}`},
		{`{"zoom":5,"x":0.5,"y":1.01}`, notOffered + `position 0.5,1.01"}`},
		{`{"zoom":5,"x":2,"y":2}`, notOffered + `position 2,2"}`},
		// A field that is left out is not 0, which would be the corner.
		{`{"x":0.5,"y":0.5}`, `{"error":"bad request: zoom, x and y are all needed"}`},
		{`{"zoom":5,"y":0.5}`, `{"error":"bad request: zoom, x and y are all needed"}`},
		{`{"zoom":5,"x":0.5}`, `{"error":"bad request: zoom, x and y are all needed"}`},
		{`{"zoom":5,"x":0.5,"y":null}`, `{"error":"bad request: zoom, x and y are all needed"}`},
		{`{}`, `{"error":"bad request: zoom, x and y are all needed"}`},
		{`null`, `{"error":"bad request: zoom, x and y are all needed"}`},
		// Not JSON, a text for a number, a number that is too large. The rest is in Go's words.
		{`zoom=5&x=0.5&y=0.5`, `{"error":"bad request: `},
		{``, `{"error":"bad request: `},
		{`{"zoom":"5","x":0.5,"y":0.5}`, `{"error":"bad request: `},
		{`{"zoom":5,"x":1e999,"y":0.5}`, `{"error":"bad request: `},
		{`{"zoom":5,"x":NaN,"y":0.5}`, `{"error":"bad request: `},
	} {
		resp, got := ts.send(t, "PUT", "/api/magnification", tt.body, nil)
		if resp.StatusCode != http.StatusBadRequest || !strings.HasPrefix(got, tt.want) {
			t.Errorf("PUT %s: got %d %s, want 400 %s", tt.body, resp.StatusCode, got, tt.want)
		}
	}
	// Nothing has moved, and the camera only saw what was well formed.
	ts.wantView(t, "GET", "", http.StatusOK, there)
	cam.wantAsked(t, "5 at 0.5,0.5, 10 at 0.5,0.5, 2 at 0.5,0.5, 0 at 0.5,0.5, -5 at 0.5,0.5, 5.5 at 0.5,0.5, "+
		"5 at -0.01,0.5, 5 at 0.5,1.01, 5 at 2,2")
}

func TestMagnifyWithLiveViewOff(t *testing.T) {
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	ts.wantView(t, "PUT", `{"zoom":5,"x":0.5,"y":0.5}`, http.StatusConflict, `{"error":"live view is off"}`)
	ts.wantView(t, "PUT", `{"zoom":1,"x":0.5,"y":0.5}`, http.StatusOK, wholeFrame)
	if fake.LiveView() {
		t.Error("a request has turned live view on")
	}
}

func TestMagnificationWhenTheCameraFails(t *testing.T) {
	for _, tt := range []struct {
		fail error
		want int
	}{
		{errors.New("the camera said no"), http.StatusInternalServerError},
		{fmt.Errorf("the cable: %w", camera.ErrDisconnected), http.StatusServiceUnavailable},
		{fmt.Errorf("%w, try again (libgphoto2 error -110)", camera.ErrNotReady), http.StatusServiceUnavailable},
	} {
		fake := camera.NewFake()
		ts := startConnected(t, fake)
		fake.Fail(tt.fail)
		ts.wantView(t, "PUT", `{"zoom":5,"x":0.5,"y":0.5}`, tt.want, fmt.Sprintf(`{"error":"%v"}`, tt.fail))
	}
}

func TestMagnificationWithoutCamera(t *testing.T) {
	release := make(chan struct{})
	ts := startServer(t, func() (camera.Camera, error) {
		<-release
		return openFails()
	})
	t.Cleanup(func() { close(release) })
	const notConnected = `{"error":"camera is not connected"}`
	ts.wantView(t, "GET", "", http.StatusServiceUnavailable, notConnected)
	ts.wantView(t, "PUT", `{"zoom":5,"x":0.5,"y":0.5}`, http.StatusServiceUnavailable, notConnected)
	ts.wantView(t, "PUT", `{"zoom":5}`, http.StatusBadRequest, `{"error":"bad request: zoom, x and y are all needed"}`)
}

func TestCameraThatCantMagnify(t *testing.T) {
	ts := startConnected(t, &zoomCamera{Fake: camera.NewFake(), choices: []float64{1}})
	ts.watch(t)
	const whole = `{"zoom":1,"part":{"x":0,"y":0,"w":1,"h":1},"choices":[1]}`
	ts.wantView(t, "GET", "", http.StatusOK, whole)
	// The fake checks its own choices.
	ts.wantView(t, "PUT", `{"zoom":5,"x":0.5,"y":0.5}`, http.StatusBadRequest, `{"error":"the camera does not offer that value: magnification 5"}`)
	ts.wantView(t, "PUT", `{"zoom":1,"x":0.5,"y":0.5}`, http.StatusOK, whole)
}

// A driver that refuses with a reason of its own, as the gphoto driver does
// without a sensor size, gets a 400 with the reason.
func TestCameraThatCantMagnifyGivesTheReason(t *testing.T) {
	refuse := fmt.Errorf("%w: can't magnify on this camera: no size", camera.ErrNotOffered)
	ts := startConnected(t, &zoomCamera{Fake: camera.NewFake(), choices: []float64{1}, refuse: refuse})
	ts.watch(t)
	ts.wantView(t, "PUT", `{"zoom":5,"x":0.5,"y":0.5}`, http.StatusBadRequest, `{"error":"the camera does not offer that value: can't magnify on this camera: no size"}`)
}

// The page's side.

// box is where an element is in the window.
type box struct {
	X, Y, Width, Height float64
}

func (p *page) box(id string) box {
	p.t.Helper()
	var b box
	p.jsInto(&b, fmt.Sprintf(`(() => {
		const { x, y, width, height } = document.getElementById(%q).getBoundingClientRect();
		return { x, y, width, height };
	})()`, id))
	return b
}

// clickAt clicks with the mouse on a place in the picture's box, in fractions
// of the box. It stays 3 pixels inside: the box changes its height by 2 pixels
// when the frames change their size, and a click outside it would be lost.
func (p *page) clickAt(x, y float64) {
	p.t.Helper()
	p.clicksAt(x, y, 1)
}

// clicksAt clicks as often as given at one place, as a double click does with 2.
func (p *page) clicksAt(x, y float64, clicks int) {
	p.t.Helper()
	p.js(`document.getElementById("frame").scrollIntoView()`)
	b := p.box("frame")
	at := fmt.Sprintf(`"x": %v, "y": %v, "button": "left"`,
		b.X+min(max(x*b.Width, 3), b.Width-3), b.Y+min(max(y*b.Height, 3), b.Height-3))
	for count := 1; count <= clicks; count++ {
		for _, kind := range []string{"mousePressed", "mouseReleased"} {
			p.input("Input.dispatchMouseEvent", fmt.Sprintf(`{"type": %q, %s, "clickCount": %d}`, kind, at, count))
		}
	}
}

// pressLevel presses a magnification button the way a screen reader does.
func (p *page) pressLevel(label string) {
	p.t.Helper()
	p.js(fmt.Sprintf(`Array.from(document.querySelectorAll("#levels button")).find((button) => button.textContent === %q).click()`, label))
}

// waitMagnified waits until the camera shows the part with this corner at
// zoom, and the page has marked the button with this label.
func (p *page) waitMagnified(fake *camera.Fake, zoom, x, y float64, label string) {
	p.t.Helper()
	// Two pixels of the box. Chrome places a click on a whole pixel, and the
	// box changes its height by two pixels when the frames change their size.
	const near = 0.005
	deadline := time.Now().Add(5 * time.Second)
	for {
		gotZoom, got := fake.Magnification()
		pressed := p.js(`Array.from(document.querySelectorAll("#levels [aria-pressed=true]"), (button) => button.textContent).join()`)
		if gotZoom == zoom && math.Abs(got.X-x) < near && math.Abs(got.Y-y) < near && pressed == fmt.Sprintf("%q", label) {
			return
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("the camera shows %v at %v and the page has marked %s, want %v at %v,%v and %q", gotZoom, got, pressed, zoom, x, y, label)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// window returns which part of the camera's picture the box shows, in
// fractions of that picture, and whether that is the part given.
func (p *page) window(x, y, w, h float64) ([4]float64, bool) {
	p.t.Helper()
	// Both boxes at once, as the next frame can have another size.
	var got [4]float64
	p.jsInto(&got, `(() => {
		const frame = document.getElementById("frame").getBoundingClientRect();
		const live = document.getElementById("live").getBoundingClientRect();
		return [(frame.x - live.x) / live.width, (frame.y - live.y) / live.height, frame.width / live.width, frame.height / live.height];
	})()`)
	for i, want := range [4]float64{x, y, w, h} {
		if math.Abs(got[i]-want) > 0.003 {
			return got, false
		}
	}
	return got, true
}

func (p *page) wantWindow(when string, x, y, w, h float64) {
	p.t.Helper()
	if got, ok := p.window(x, y, w, h); !ok {
		p.t.Errorf("%s the box shows %.3f of the camera's picture, want %v", when, got, [4]float64{x, y, w, h})
	}
}

func (p *page) waitWindow(when string, x, y, w, h float64) {
	p.t.Helper()
	waitFor(p.t, fmt.Sprintf("%s the box to show %v of the camera's picture", when, [4]float64{x, y, w, h}), func() bool {
		_, ok := p.window(x, y, w, h)
		return ok
	})
}

func TestMagnifyControls(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.waitMagnified(fake, 1, 0, 0, "1x")
	if got := p.js(`Array.from(document.querySelectorAll("#levels button"), (button) => button.textContent + button.ariaPressed).join()`); got != `"1xtrue,5xfalse,10xfalse"` {
		t.Errorf("the buttons are %s", got)
	}
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
	p.wantWindow("at 5x", 0, 0, 1, 1)
	// A button keeps the focus through a read, or the keyboard would lose it every second.
	p.js(`document.querySelector("#levels button:nth-child(2)").focus()`)
	p.passTime(time.Second)
	if got := p.js(`document.activeElement.textContent`); got != `"5x"` {
		t.Errorf("after a read the focus is on %s, want the button 5x", got)
	}
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "10x")
	p.wantWindow("at 10x", 0.25, 0.25, 0.5, 0.5)
	// The enlarged picture is cut to its box.
	if got := p.js(`(() => {
		const box = document.getElementById("frame").getBoundingClientRect();
		return document.elementFromPoint(box.right + 10, box.top + 10).id;
	})()`); got != `""` {
		t.Errorf("beside the box at 10x is the element %s, want the page", got)
	}
	p.pressLevel("1x")
	p.waitMagnified(fake, 1, 0, 0, "1x")
	p.wantWindow("back at 1x", 0, 0, 1, 1)
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "10x")
	p.wantWindow("at 10x from 1x", 0.25, 0.25, 0.5, 0.5)
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
	p.wantWindow("at 5x from 10x", 0, 0, 1, 1)
}

func TestClickMagnifies(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.waitMagnified(fake, 1, 0, 0, "1x")
	for _, tt := range []struct {
		x, y         float64 // the click
		partX, partY float64
	}{
		{0.5, 0.5, 0.4, 0.4},
		{0.31, 0.62, 0.21, 0.52},
		{0.1, 0.9, 0, 0.8},
		// The corners and the edges.
		{0, 0, 0, 0},
		{1, 0, 0.8, 0},
		{0, 1, 0, 0.8},
		{1, 1, 0.8, 0.8},
		{0.5, 0, 0.4, 0},
		{1, 0.5, 0.8, 0.4},
	} {
		p.clickAt(tt.x, tt.y)
		p.waitMagnified(fake, 5, tt.partX, tt.partY, "5x")
		p.pressLevel("1x")
		p.waitMagnified(fake, 1, 0, 0, "1x")
	}
	// A box can start between two pixels, so a click on it can be a little
	// outside. That is the frame's corner, not a place that the camera refuses.
	p.js(`(() => {
		const box = frame.getBoundingClientRect();
		frame.dispatchEvent(new MouseEvent("click", { clientX: box.left - 1, clientY: box.bottom + 1, bubbles: true }));
	})()`)
	p.waitMagnified(fake, 5, 0, 0.8, "5x")
	p.wantLevels("after a click a pixel outside", "1x [5x] 10x / ")
}

// The second click of a double click is not a move of its own.
func TestDoubleClick(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.waitMagnified(fake, 1, 0, 0, "1x")
	p.js(`{
		const send = window.fetch;
		window.moved = 0;
		window.fetch = (...request) => {
			if (request[1]?.method === "PUT") {
				moved++;
			}
			return send(...request);
		};
	}`)
	p.clicksAt(0.31, 0.62, 2)
	p.waitMagnified(fake, 5, 0.21, 0.52, "5x")
	if got := p.js("moved"); got != "1" {
		t.Errorf("a double click moved the view %s times, want once", got)
	}
}

func TestMoveAround(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.waitMagnified(fake, 1, 0, 0, "1x")
	p.clickAt(0.5, 0.5)
	p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
	// The middle of the picture stays where it is.
	p.clickAt(0.5, 0.5)
	p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
	p.clickAt(0.75, 0.25)
	p.waitMagnified(fake, 5, 0.45, 0.35, "5x")
	// A click on the corner moves by half a picture, up to the frame's corner.
	for _, want := range [][2]float64{{0.55, 0.25}, {0.65, 0.15}, {0.75, 0.05}, {0.8, 0}, {0.8, 0}} {
		p.clickAt(1, 0)
		p.waitMagnified(fake, 5, want[0], want[1], "5x")
	}
	// Back at 1x and 5x again shows the same place, also after a read at 1x.
	p.pressLevel("1x")
	p.waitMagnified(fake, 1, 0, 0, "1x")
	p.passTime(time.Second)
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.8, 0, "5x")
}

func TestEnlarged(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.waitMagnified(fake, 1, 0, 0, "1x")
	p.clickAt(0.5, 0.5)
	p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "10x")
	// The box shows 0.45 to 0.55 of the frame. A click a quarter in is 0.475.
	p.clickAt(0.25, 0.5)
	p.waitMagnified(fake, 5, 0.375, 0.4, "10x")
	p.wantWindow("after a move at 10x", 0.25, 0.25, 0.5, 0.5)
	// Near the frame's corner the camera's part stops, and the box goes on
	// to the corner of that part.
	p.pressLevel("1x")
	p.waitMagnified(fake, 1, 0, 0, "1x")
	p.clickAt(0.12, 0.88)
	p.waitMagnified(fake, 5, 0.02, 0.78, "5x")
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.02, 0.78, "10x")
	p.wantWindow("near the corner at 10x", 0.25, 0.25, 0.5, 0.5)
	// One click at a time: a click counts from the view that the page knows.
	for range 2 {
		p.clickAt(0, 1)
		p.waitMagnified(fake, 5, 0, 0.8, "10x")
		p.waitInStep(fake)
	}
	// The second click's answer moves the box only.
	p.waitWindow("in the corner at 10x", 0, 0.5, 0.5, 0.5)
	// A read of the same view leaves the place alone.
	p.passTime(time.Second)
	p.wantWindow("after a read in the corner at 10x", 0, 0.5, 0.5, 0.5)
	// Half a box back from the corner: the camera's part stays, and the
	// place is in the middle of the box.
	p.clickAt(1, 0)
	p.waitWindow("half a box from the corner at 10x", 0.25, 0.25, 0.5, 0.5)
	p.waitMagnified(fake, 5, 0, 0.8, "10x")

	// A click at 1x near the frame's edge, then 10x: the box shows the place
	// of the click, which is at the edge of the camera's part.
	p.pressLevel("1x")
	p.waitMagnified(fake, 1, 0, 0, "1x")
	p.clickAt(0.03, 0.5)
	p.waitMagnified(fake, 5, 0, 0.4, "5x")
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0, 0.4, "10x")
	p.wantWindow("at 10x after a click near the edge", 0, 0.25, 0.5, 0.5)
}

// waitInStep waits until the page knows the part that the camera shows.
func (p *page) waitInStep(fake *camera.Fake) {
	p.t.Helper()
	waitFor(p.t, "the page to know the camera's view", func() bool {
		_, want := fake.Magnification()
		var got camera.Part
		p.jsInto(&got, "view.part")
		return got == want
	})
}

// wantLevels checks the buttons. The one in brackets is marked.
func (p *page) wantLevels(when, want string) {
	p.t.Helper()
	got := p.js(`Array.from(document.querySelectorAll("#levels button"),
		(button) => button.ariaPressed === "true" ? "[" + button.textContent + "]" : button.textContent).join(" ") +
		" / " + document.getElementById("magnify-note").textContent`)
	if got != fmt.Sprintf("%q", want) {
		p.t.Errorf("%s the magnification shows %s, want %q", when, got, want)
	}
}

func TestViewFollowsTheCamera(t *testing.T) {
	t.Parallel()
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	p := openWatching(t, ts)
	p.wantLevels("at the start", "[1x] 5x 10x / ")

	// Another page magnifies.
	ts.wantView(t, "PUT", `{"zoom":5,"x":0.25,"y":0.75}`, http.StatusOK, `{"zoom":5,"part":{"x":0.15,"y":0.65,"w":0.2,"h":0.2},"choices":[1,5]}`)
	p.passTime(time.Second)
	p.wantLevels("after another page magnified", "1x [5x] 10x / ")
	// A click counts from the part that the camera shows now.
	p.clickAt(1, 0.5)
	p.waitMagnified(fake, 5, 0.25, 0.65, "5x")
	// 10x is around the middle of what the other page chose.
	ts.wantView(t, "PUT", `{"zoom":5,"x":0.75,"y":0.25}`, http.StatusOK, `{"zoom":5,"part":{"x":0.65,"y":0.15,"w":0.2,"h":0.2},"choices":[1,5]}`)
	p.passTime(time.Second)
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.65, 0.15, "10x")
	p.wantWindow("at 10x", 0.25, 0.25, 0.5, 0.5)

	// Another page goes back to the whole frame.
	ts.wantView(t, "PUT", `{"zoom":1,"x":0,"y":0}`, http.StatusOK, wholeFrame)
	p.passTime(time.Second)
	p.wantLevels("after another page went back", "[1x] 5x 10x / ")
	p.wantWindow("after another page went back", 0, 0, 1, 1)
}

// Another page moves the view so little that this page's place is still in
// the part. The buttons then enlarge what the camera shows. They don't move it.
func TestAnotherPageMovesALittle(t *testing.T) {
	t.Parallel()
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	p := openWatching(t, ts)
	// other moves the view as another page does, and lets this page read it.
	other := func(x, y float64) {
		t.Helper()
		body := fmt.Sprintf(`{"zoom":5,"x":%v,"y":%v}`, x, y)
		if resp, got := ts.send(t, "PUT", "/api/magnification", body, nil); resp.StatusCode != http.StatusOK {
			t.Fatalf("PUT %s: got %d %s", body, resp.StatusCode, got)
		}
		p.passTime(time.Second)
	}

	// This page's place is the middle of the frame, 0.5,0.5.
	other(0.55, 0.55)
	p.wantLevels("after another page magnified", "1x [5x] 10x / ")
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.45, 0.45, "10x")
	p.wantWindow("at 10x", 0.25, 0.25, 0.5, 0.5)

	// The part in the frame's corner starts where the whole frame does.
	p.pressLevel("1x")
	p.waitMagnified(fake, 1, 0, 0, "1x")
	other(0, 0)
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0, 0, "10x")
	p.wantWindow("at 10x in the corner", 0.25, 0.25, 0.5, 0.5)

	// The other page moves to the side only, and then down only.
	other(0.15, 0.1)
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.05, 0, "5x")
	other(0.15, 0.15)
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.05, 0.05, "10x")

	// The other page moves away and back to the part that this page had.
	other(0.3, 0.3)
	other(0.15, 0.15)
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.05, 0.05, "5x")
}

// busyReads answers the page's reads of the view with 503, as a busy camera
// does, until the page calls readsWork().
func (p *page) busyReads() {
	p.t.Helper()
	p.js(`{
		const send = window.fetch;
		window.readsWork = () => {
			window.fetch = send;
		};
		window.fetch = async (...request) => {
			if (request[0] === "/api/magnification" && !request[1]) {
				return new Response('{"error":"the camera is busy"}', { status: 503 });
			}
			return send(...request);
		};
	}`)
}

// A busy camera answers a read with 503. The page stays as it is.
func TestBusyViewRead(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.4, 0.4, "10x")
	p.busyReads()
	p.passTime(time.Second)
	p.wantLevels("with a busy camera", "1x 5x [10x] / ")
	p.wantWindow("with a busy camera", 0.25, 0.25, 0.5, 0.5)
	p.wantShows("with a busy camera", watching)
}

func TestMagnifiedPagePauses(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.clickAt(0.25, 0.75)
	p.waitMagnified(fake, 5, 0.15, 0.65, "5x")
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.15, 0.65, "10x")
	p.passTime(idleLimit)
	p.wantPaused(fake, "at the limit")

	// Live view comes back with the whole frame, also before a read of the view.
	p.busyReads()
	p.js(`document.getElementById("start").click()`)
	p.passTime(time.Second)
	waitFor(t, "live view", func() bool {
		return p.js(`document.getElementById("live").naturalWidth > 0`) == "true"
	})
	p.wantWindow("before a read of the view", 0, 0, 1, 1)
	p.js("readsWork()")
	p.passTime(time.Second)
	p.waitShows(watching)
	p.wantLevels("after the pause", "[1x] 5x 10x / ")
	p.wantWindow("after the pause", 0, 0, 1, 1)
	// The place is still known.
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.15, 0.65, "5x")
}

func TestPageWithACameraThatCantMagnify(t *testing.T) {
	t.Parallel()
	cam := &zoomCamera{Fake: camera.NewFake(), choices: []float64{1}}
	p := openWatching(t, startConnected(t, cam))
	if got := p.js(`[document.querySelectorAll("#levels button").length, document.getElementById("cant-magnify").checkVisibility(), document.getElementById("cant-magnify").textContent].join()`); got != `"0,true,coinbench can't magnify live view on this camera."` {
		t.Errorf("the magnification shows %s", got)
	}
	if got := p.js(`document.getElementById("magnify-hint").checkVisibility()`); got != "false" {
		t.Error("the page says to click on the picture")
	}
	p.clickAt(0.5, 0.5)
	p.passTime(time.Second)
	cam.wantAsked(t, "")
	p.wantLevels("after a click", " / ")
	p.wantShows("after a click", watching)
}

func TestRefusedMagnification(t *testing.T) {
	t.Parallel()
	cam := &zoomCamera{Fake: camera.NewFake()}
	p := openWatching(t, startConnected(t, cam))
	cam.mu.Lock()
	cam.refuse = errors.New("the camera said no")
	cam.mu.Unlock()
	p.pressLevel("10x")
	waitFor(t, "the note", func() bool {
		return p.js(`document.getElementById("magnify-note").textContent`) != `""`
	})
	p.wantLevels("after a refused 10x", "[1x] 5x 10x / Not changed: the camera said no")
	p.wantWindow("after a refused 10x", 0, 0, 1, 1)
	// Without the old note, the new one shows that the click was sent.
	p.js(`document.getElementById("magnify-note").textContent = ""`)
	p.clickAt(0.2, 0.2)
	waitFor(t, "the note", func() bool {
		return p.js(`document.getElementById("magnify-note").textContent`) != `""`
	})
	p.passTime(time.Second)
	p.wantLevels("after a refused click", "[1x] 5x 10x / Not changed: the camera said no")

	cam.mu.Lock()
	cam.refuse = nil
	cam.mu.Unlock()
	p.clickAt(0.5, 0.5)
	p.waitMagnified(cam.Fake, 5, 0.4, 0.4, "5x")
	p.wantLevels("after a click that worked", "1x [5x] 10x / ")

	// The picture is only enlarged once the camera has said yes.
	cam.mu.Lock()
	cam.refuse = errors.New("the camera said no")
	cam.mu.Unlock()
	p.pressLevel("10x")
	waitFor(t, "the note", func() bool {
		return p.js(`document.getElementById("magnify-note").textContent`) != `""`
	})
	p.wantLevels("after a refused 10x at 5x", "1x [5x] 10x / Not changed: the camera said no")
	p.wantWindow("after a refused 10x at 5x", 0, 0, 1, 1)
}

func TestPictureKeepsItsWidth(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name          string
		window, width int
	}{
		{"below the controls", 1119, 1056}, // 66rem, with room for more
		{"beside the controls", 1200, 768}, // what the controls leave
	} {
		t.Run(tt.name, func(t *testing.T) {
			p, fake := watchingPage(t)
			p.resize(tt.window, 1200)
			want := float64(tt.width)
			if got := p.box("frame").Width; got != want {
				t.Errorf("the box is %v wide in a window of %d, want %v", got, tt.window, want)
			}
			if got := p.js(`document.getElementById("live").naturalWidth`); got != "1056" {
				t.Fatalf("the frames are %s wide at 1x, want 1056", got)
			}
			p.clickAt(0.5, 0.5)
			p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
			waitFor(t, "a magnified frame", func() bool {
				return p.js(`document.getElementById("live").naturalWidth`) == "1024"
			})
			if frame, live := p.box("frame"), p.box("live"); frame.Width != want || live.Width != want {
				t.Errorf("the box is %v wide and the picture %v, want %v for both as at 1x", frame.Width, live.Width, want)
			}
		})
	}
}

// A read that the camera answered before a move, and that arrives after it.
func TestViewReadBeforeAMove(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.js(`{
		const send = window.fetch;
		window.fetch = async (...request) => {
			if (request[0] !== "/api/magnification" || request[1]) {
				return send(...request);
			}
			window.fetch = send;
			const answer = await send(...request);
			await magnifyAt(5, { x: 0.5, y: 0.5 }, false);
			return answer;
		};
	}`)
	p.passTime(time.Second)
	p.waitMagnified(fake, 5, 0.4, 0.4, "5x")
	p.wantLevels("after a read from before the move", "1x [5x] 10x / ")
}

// An answer to a move that arrives after the answer to a newer move.
func TestAnswerAfterANewerMove(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.js(`{
		const send = window.fetch;
		window.fetch = async (...request) => {
			if (request[1]?.method !== "PUT") {
				return send(...request);
			}
			window.fetch = send;
			const answer = await send(...request);
			await magnifyAt(5, { x: 0.75, y: 0.75 }, false);
			return answer;
		};
	}`)
	p.pressLevel("5x")
	p.waitMagnified(fake, 5, 0.65, 0.65, "5x")
	// The page's time stands still, so no read brings the view.
	p.js("new Promise((seen) => requestAnimationFrame(() => requestAnimationFrame(seen)))")
	var got camera.Part
	p.jsInto(&got, "view.part")
	if _, want := fake.Magnification(); got != want {
		t.Errorf("the page takes the camera's part to be %v, it is %v", got, want)
	}
}

// A refusal that arrives after the answer to a newer move, which worked.
func TestRefusalAfterANewerMove(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	p.js(`{
		const send = window.fetch;
		window.fetch = async (...request) => {
			if (request[1]?.method !== "PUT") {
				return send(...request);
			}
			window.fetch = send;
			await magnifyAt(5, { x: 0.75, y: 0.75 }, false);
			return new Response('{"error":"the camera said no"}', { status: 500 });
		};
	}`)
	p.pressLevel("10x")
	p.waitMagnified(fake, 5, 0.65, 0.65, "5x")
	p.js("new Promise((seen) => requestAnimationFrame(() => requestAnimationFrame(seen)))")
	p.wantLevels("after an older refusal", "1x [5x] 10x / ")
}
