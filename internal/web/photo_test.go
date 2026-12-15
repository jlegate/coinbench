package web

import (
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
)

// The page's side of taking photos.

// countScript wraps the page's fetch(). It keeps the method and path of each
// request in requests, the body of a capture too, and adds "answered" when
// the answer is there. It leaves out GET /api/sharpness, which goes out at a
// pace of its own. holdNext(what, fake) holds the next request for what,
// such as "GET /api/settings", until letGo(). Without fake the request is
// sent at once and its answer held. With fake it is never sent: fake is
// [status, body] for the answer, or "throw" for a fetch() that throws. The
// page's promises that nobody catches are counted in uncaught.
const countScript = `{
	window.requests = [];
	window.uncaught = 0;
	addEventListener("unhandledrejection", () => uncaught++);
	const send = window.fetch;
	let hold;
	window.holdNext = (what, fake) => {
		hold = { what, fake };
		hold.done = new Promise((letGo) => { window.letGo = letGo; });
	};
	window.fetch = async (url, options) => {
		if (url.startsWith("/api/sharpness")) {
			return send(url, options);
		}
		const what = (options?.method ?? "GET") + " " + new URL(url, location).pathname;
		requests.push(what.startsWith("POST") ? what + " " + options.body : what);
		let answer;
		if (hold?.what === what) {
			const { fake, done } = hold;
			hold = undefined;
			if (!fake) {
				answer = send(url, options);
			}
			await done;
			if (fake === "throw") {
				throw new TypeError("Failed to fetch");
			}
			if (fake) {
				answer = new Response(JSON.stringify(fake[1]), { status: fake[0] });
			}
		}
		answer = await (answer ?? send(url, options));
		requests.push(what + " answered");
		return answer;
	};
}`

// countRequests starts counting the page's requests from now on.
func (p *page) countRequests() {
	p.t.Helper()
	p.js(countScript)
}

// requests returns the requests counted so far, and forgets them.
func (p *page) requests() string {
	p.t.Helper()
	return p.js(`requests.splice(0).join("\n")`)
}

// wantRequests checks the requests since the last call, without "answered".
func (p *page) wantRequests(when string, want ...string) {
	p.t.Helper()
	var sent []string
	for line := range strings.Lines(unquote(p.t, p.requests())) {
		if line = strings.TrimSpace(line); line != "" && !strings.HasSuffix(line, " answered") {
			sent = append(sent, line)
		}
	}
	if got := strings.Join(sent, "\n"); got != strings.Join(want, "\n") {
		p.t.Errorf("%s the page sent\n%s\nwant\n%s", when, got, strings.Join(want, "\n"))
	}
}

func unquote(t *testing.T, s string) string {
	t.Helper()
	var got string
	if _, err := fmt.Sscanf(s, "%q", &got); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return got
}

// startTime lets time pass without waiting for the page's timers, such as
// an update() whose answer is held.
func (p *page) startTime(d time.Duration) {
	p.t.Helper()
	p.js(fmt.Sprintf("passTime(%d), true", d.Milliseconds()))
}

// allDisabled is what disabled() returns during a photo.
const allDisabled = "iso shutter aperture nudge level take"

// disabled returns which of the three dropdowns, a nudge button, a level
// button and the button "Take photo" are disabled.
func (p *page) disabled() string {
	p.t.Helper()
	return unquote(p.t, p.js(`[
		["iso", "#iso"],
		["shutter", "#shutter"],
		["aperture", "#aperture"],
		["nudge", "[aria-label='Shutter darker']"],
		["level", "#levels button"],
		["take", "#take-photo"],
	].filter(([, selector]) => document.querySelector(selector).matches(":disabled")).map(([name]) => name).join(" ")`))
}

func (p *page) wantDisabled(when, want string) {
	p.t.Helper()
	if got := p.disabled(); got != want {
		p.t.Errorf("%s the disabled controls are %q, want %q", when, got, want)
	}
}

// photoNote returns the note under the box, or "hidden: " and its text.
func (p *page) photoNote() string {
	p.t.Helper()
	return unquote(p.t, p.js(`(() => {
		const note = document.getElementById("photo-note");
		return note.checkVisibility() ? note.textContent : "hidden: " + note.textContent;
	})()`))
}

func (p *page) waitPhotoNote(when, want string) {
	p.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := p.photoNote()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("%s the note says %q, want %q", when, got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// focused returns the id of the element with the focus, or its tag.
func (p *page) focused() string {
	p.t.Helper()
	return unquote(p.t, p.js(`document.activeElement.id || document.activeElement.tagName`))
}

func (p *page) wantFocus(when, want string) {
	p.t.Helper()
	if got := p.focused(); got != want {
		p.t.Errorf("%s the focus is on %s, want %s", when, got, want)
	}
}

// typeID types into the field "Coin id" what it then holds.
func (p *page) typeID(id string) {
	p.t.Helper()
	p.js(`document.getElementById("coin-id").focus(); document.getElementById("coin-id").select()`)
	p.call("Input.insertText", map[string]any{"text": id}, nil)
}

// pressEnter presses Enter on what has the focus.
func (p *page) pressEnter() {
	p.t.Helper()
	for _, kind := range []string{"keyDown", "keyUp"} {
		p.input("Input.dispatchKeyEvent", fmt.Sprintf(`{"type": %q, "key": "Enter", "code": "Enter", "windowsVirtualKeyCode": 13, "text": "\r"}`, kind))
	}
}

// click clicks the element with this id the way a screen reader does.
func (p *page) click(id string) {
	p.t.Helper()
	p.js(fmt.Sprintf(`document.getElementById(%q).click()`, id))
}

// captureLater sends a capture as another page would, and gives its status.
func (ts *testServer) captureLater(body string) <-chan int {
	done := make(chan int, 1)
	go func() {
		// Without the timeout of ts.client: the photo is held.
		client := &http.Client{Transport: ts.client.Transport}
		resp, err := client.Post(fmt.Sprintf("http://127.0.0.1:%d/api/captures", ts.port), "", strings.NewReader(body))
		if err != nil {
			done <- 0
			return
		}
		resp.Body.Close()
		done <- resp.StatusCode
	}()
	return done
}

func wantCode(t *testing.T, got <-chan int, want int) {
	t.Helper()
	select {
	case code := <-got:
		if code != want {
			t.Errorf("the capture got %d, want %d", code, want)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the capture got no answer")
	}
}

// hold holds the camera's next photos until the returned function is called,
// or the test ends. A held photo would keep the session from closing.
func hold(t *testing.T, cam *photoCamera) (letGo func()) {
	t.Helper()
	letGo = cam.holdPhotos()
	t.Cleanup(letGo)
	return letGo
}

// photoPage opens the page on a photoCamera and waits for live view.
func photoPage(t *testing.T) (*page, *testServer, *photoCamera) {
	t.Helper()
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	return openWatching(t, ts), ts, cam
}

func (ts *testServer) savedNote(file string) string {
	return fmt.Sprintf("Saved %s in %s", file, ts.dir)
}

func TestTakePhoto(t *testing.T) {
	t.Parallel()
	p, ts, cam := photoPage(t)
	letGo := hold(t, cam)
	p.typeID("123")
	p.js(`document.getElementById("take-photo").focus()`)
	p.pressEnter()
	cam.waitPhotos(t, 1)
	p.waitPhotoNote("during the photo", "Taking the photo")
	if got := p.js(`document.getElementById("take-photo").disabled`); got != "true" {
		t.Errorf("during the photo the button's disabled is %s, want true", got)
	}

	letGo()
	p.waitPhotoNote("after the photo", ts.savedNote("123-obverse.dng"))
	wantFile(t, filepath.Join(ts.dir, "123-obverse.dng"), "photo 1")
	p.wantDisabled("after the photo", "")
	p.wantFocus("after the photo", "take-photo")
	p.passTime(time.Second)
	p.wantShows("after the photo", watching)
	cam.wantPhotos(t, 1)

	// The user goes to the id field during the next photo, and stays there.
	letGo = hold(t, cam)
	p.typeID("124")
	p.js(`document.getElementById("take-photo").focus()`)
	p.pressEnter()
	cam.waitPhotos(t, 2)
	p.js(`document.getElementById("coin-id").focus()`)
	letGo()
	p.waitPhotoNote("after the second photo", ts.savedNote("124-obverse.dng"))
	p.wantFocus("after the second photo", "coin-id")

	// What a screen reader reads with each control.
	names := p.js(`[
		document.getElementById("coin-id").labels[0].textContent,
		document.getElementById("coin-id").autocomplete,
		document.querySelector("#side legend").textContent,
		...Array.from(document.querySelectorAll("[name=side]"), (radio) => radio.labels[0].textContent.trim()),
		document.getElementById("take-photo").textContent,
		document.getElementById("photo-note").role,
		document.getElementById("slow-note").role,
	].join()`)
	if want := `"Coin id,off,Side,Obverse,Reverse,Take photo,status,status"`; names != want {
		t.Errorf("the names are %s, want %s", names, want)
	}
}

func TestEnterTakesThePhoto(t *testing.T) {
	t.Parallel()
	p, ts, cam := photoPage(t)
	p.countRequests()
	p.js(`window.stayed = true`)
	letGo := hold(t, cam)
	p.typeID("123")
	p.pressEnter()
	cam.waitPhotos(t, 1)
	p.waitPhotoNote("during the photo", "Taking the photo")
	p.pressEnter()
	p.wantFocus("during the photo", "coin-id")

	letGo()
	p.waitPhotoNote("after the photo", ts.savedNote("123-obverse.dng"))
	cam.wantPhotos(t, 1)
	p.wantRequests("after two presses of Enter", `POST /api/captures {"id":"123","side":"obverse"}`)
	p.wantFocus("after the photo", "coin-id")
	if got := p.js(`window.stayed`); got != "true" {
		t.Error("the page was loaded again")
	}
}

func TestReverse(t *testing.T) {
	t.Parallel()
	p, ts, _ := photoPage(t)
	p.typeID("123")
	p.js(`document.querySelector("[value=reverse]").click()`)
	p.click("take-photo")
	p.waitPhotoNote("after the photo", ts.savedNote("123-reverse.dng"))
	wantFiles(t, ts.dir, "123-reverse.dng")
}

func TestPhotoWithoutAnID(t *testing.T) {
	t.Parallel()
	p, ts, cam := photoPage(t)
	p.click("take-photo")
	p.waitPhotoNote("without an id", "Not saved: coin id: can't be empty")
	cam.wantPhotos(t, 0)
	wantNoFolder(t, ts.dir)
	p.wantDisabled("after a photo without an id", "")
}

func TestReplaceQuestion(t *testing.T) {
	t.Parallel()
	p, ts, cam := photoPage(t)
	p.js(`window.confirms = 0; window.confirm = () => { confirms++; return true; }`)
	p.typeID("123")
	p.click("take-photo")
	p.waitPhotoNote("after the first photo", ts.savedNote("123-obverse.dng"))

	p.countRequests()
	p.js(`document.getElementById("take-photo").focus()`)
	p.pressEnter()
	waitFor(t, "the question", func() bool {
		return p.js(`document.getElementById("question").checkVisibility()`) == "true"
	})
	p.wantPhotoNote("with the question", "")
	if got := p.js(`document.getElementById("question-text").textContent`); got != `"123-obverse.dng is already there."` {
		t.Errorf("the question says %s", got)
	}
	described := p.js(`["replace", "keep"].map((id) => (document.getElementById(id).ariaDescribedByElements ?? []).map((e) => e.textContent).join()).join("|")`)
	if want := `"123-obverse.dng is already there.|123-obverse.dng is already there."`; described != want {
		t.Errorf("the buttons are described by %s, want %s", described, want)
	}
	p.wantFocus("with the question", "keep")
	p.wantDisabled("with the question", "")
	cam.wantPhotos(t, 1)

	p.pressEnter()
	p.wantFocus("after Keep it", "take-photo")
	if got := p.js(`document.getElementById("question").checkVisibility()`); got != "false" {
		t.Error("the question is still there after Keep it")
	}
	wantFile(t, filepath.Join(ts.dir, "123-obverse.dng"), "photo 1")
	cam.wantPhotos(t, 1)

	p.pressEnter()
	waitFor(t, "the question again", func() bool {
		return p.focused() == "keep"
	})
	p.js(`document.getElementById("replace").focus()`)
	p.pressEnter()
	p.waitPhotoNote("after Replace it", ts.savedNote("123-obverse.dng"))
	wantFile(t, filepath.Join(ts.dir, "123-obverse.dng"), "photo 2")
	cam.wantPhotos(t, 2)
	p.wantFocus("after Replace it", "take-photo")
	if got := p.js(`document.getElementById("question").checkVisibility()`); got != "false" {
		t.Error("the question is still there after Replace it")
	}
	capture := `POST /api/captures {"id":"123","side":"obverse"}`
	p.wantRequests("after the question", capture, capture, `POST /api/captures {"id":"123","side":"obverse","replace":true}`)
	if got := p.js("confirms"); got != "0" {
		t.Errorf("confirm() was called %s times", got)
	}

	// Another page's photo leaves the question open, its buttons disabled.
	p.click("take-photo")
	p.waitQuestion()
	letGo := hold(t, cam)
	answer := ts.captureLater(captureOf("9", "obverse", false))
	cam.waitPhotos(t, 3)
	p.passTime(time.Second)
	const buttons = `["replace", "keep"].map((id) => document.getElementById(id).checkVisibility() + " " + document.getElementById(id).disabled).join()`
	if got := p.js(buttons); got != `"true true,true true"` {
		t.Errorf("during another page's photo the question and its buttons are visible and disabled: %s", got)
	}
	letGo()
	wantCode(t, answer, http.StatusCreated)
	p.passTime(time.Second)
	if got := p.js(buttons); got != `"true false,true false"` {
		t.Errorf("after another page's photo the question and its buttons are visible and disabled: %s", got)
	}
	p.wantFocus("after another page's photo", "keep")
}

func (p *page) wantPhotoNote(when, want string) {
	p.t.Helper()
	if got := p.photoNote(); got != want {
		p.t.Errorf("%s the note says %q, want %q", when, got, want)
	}
}

func (p *page) waitQuestion() {
	p.t.Helper()
	waitFor(p.t, "the question", func() bool {
		return p.js(`document.getElementById("question").checkVisibility()`) == "true"
	})
}

func TestQuestionGoesWithTheID(t *testing.T) {
	t.Parallel()
	p, ts, _ := photoPage(t)
	p.typeID("123")
	p.click("take-photo")
	p.waitPhotoNote("after the first photo", ts.savedNote("123-obverse.dng"))
	p.click("take-photo")
	p.waitQuestion()
	p.typeID("124")
	if got := p.js(`document.getElementById("question").checkVisibility()`); got != "false" {
		t.Error("the question is still there with another id")
	}

	p.typeID("123")
	p.click("take-photo")
	p.waitQuestion()
	p.js(`document.querySelector("[value=reverse]").click()`)
	if got := p.js(`document.getElementById("question").checkVisibility()`); got != "false" {
		t.Error("the question is still there with another side")
	}

	p.js(`document.querySelector("[value=obverse]").click()`)
	p.click("take-photo")
	p.waitQuestion()
	// Without an event.
	p.js(`document.getElementById("coin-id").value = "999"`)
	p.click("replace")
	p.waitPhotoNote("after Replace it", ts.savedNote("123-obverse.dng"))
	wantFile(t, filepath.Join(ts.dir, "123-obverse.dng"), "photo 2")
	wantFiles(t, ts.dir, "123-obverse.dng")
}

func TestAFWarning(t *testing.T) {
	t.Parallel()
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	p := openWatching(t, ts)
	fake.SetAF(true)
	p.typeID("1")
	p.click("take-photo")
	p.waitPhotoNote("on AF", ts.savedNote("1-obverse.dng")+". The lens is on AF, so the camera may have refocused. Set it to MF.")

	fake.SetAF(false)
	p.typeID("2")
	p.click("take-photo")
	p.waitPhotoNote("on MF", ts.savedNote("2-obverse.dng"))
}

func TestControlsDuringAPhoto(t *testing.T) {
	t.Parallel()
	p, _, cam := photoPage(t)
	p.clickAt(0.5, 0.5)
	p.waitMagnified(cam.Fake, 5, 0.4, 0.4, "5x")
	letGo := hold(t, cam)
	p.typeID("1")
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	p.wantDisabled("during the photo", allDisabled)
	p.wantShows("during the photo", watching)
	p.waitExposure("during the photo", "[100] [1/60] [8]", "")
	if got := p.js(`["coin-id", "side", "take-photo"].map((id) => document.getElementById(id).matches(":disabled")).join()`); got != `"false,false,true"` {
		t.Errorf("during the photo the id, the sides and the button are disabled: %s", got)
	}
	if got := p.js(`document.getElementById("frame").className + " " + getComputedStyle(document.getElementById("frame")).cursor`); got != `"magnified busy wait"` {
		t.Errorf("during the photo the picture's classes and cursor are %s", got)
	}
	p.countRequests()
	p.clickAt(0.25, 0.25)
	p.wantRequests("after a click on the picture during the photo")
	p.waitMagnified(cam.Fake, 5, 0.4, 0.4, "5x")

	letGo()
	waitFor(t, "the controls", func() bool {
		return p.disabled() == ""
	})
	if got := p.js(`document.getElementById("frame").className`); got != `"magnified"` {
		t.Errorf("after the photo the picture's classes are %s", got)
	}
	p.clickAt(0.25, 0.25)
	p.waitMagnified(cam.Fake, 5, 0.35, 0.35, "5x")
	p.choose("shutter=1/90")
	p.send()
	cam.waitValue(t, camera.Shutter, "1/90")
}

func TestReadAnsweredDuringAPhoto(t *testing.T) {
	t.Parallel()
	p, _, cam := photoPage(t)
	p.countRequests()
	p.js(`holdNext("GET /api/settings")`)
	p.startTime(time.Second)
	waitFor(t, "the read", func() bool {
		return strings.Contains(p.js("requests.join()"), "GET /api/settings")
	})
	letGo := hold(t, cam)
	p.typeID("1")
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	p.js("letGo()")
	waitFor(t, "the answer to the read", func() bool {
		return strings.Contains(p.js("requests.join()"), "GET /api/settings answered")
	})
	p.wantDisabled("after a read during the photo", allDisabled)

	letGo()
	waitFor(t, "the controls", func() bool {
		return p.disabled() == ""
	})
}

func TestPhotoWithTheDialOffM(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	cam.fail = camera.ErrNotManual
	cam.failWith = camera.ErrNotManual
	ts := startConnected(t, cam)
	p := openWatching(t, ts)
	const offM = "Can't set the exposure: the mode dial is not on M"
	p.waitExposure("with the dial off M", "[] [] []", offM)
	p.typeID("1")
	p.click("take-photo")
	p.waitPhotoNote("with the dial off M", "Not saved: the mode dial is not on M")
	p.wantDisabled("after the photo", "iso shutter aperture nudge")
	p.waitExposure("after the photo", "[] [] []", offM)
	p.passTime(time.Second)
	p.waitExposure("after an update", "[] [] []", offM)
	p.wantDisabled("after an update", "iso shutter aperture nudge")
}

func TestChangeRightBeforeThePhoto(t *testing.T) {
	t.Parallel()
	p, ts, cam := photoPage(t)
	p.countRequests()
	p.typeID("1")
	p.choose("shutter=1/90")
	p.click("take-photo")
	p.waitPhotoNote("after the photo", ts.savedNote("1-obverse.dng"))
	if got := p.requests(); got != `"PUT /api/settings\nPUT /api/settings answered\nPOST /api/captures {\"id\":\"1\",\"side\":\"obverse\"}\nPOST /api/captures answered"` {
		t.Errorf("the page sent %s, want the change answered before the capture", got)
	}
	cam.setPhoto(func() {
		if got := strings.Join(cam.shutters, " "); got != "1/90" {
			t.Errorf("the photo was taken at %s, want 1/90", got)
		}
	})

	// The change's own timer comes due.
	p.send()
	p.wantRequests("after the change's timer", "GET /api/status", "GET /api/settings", "GET /api/magnification")
	p.waitExposure("after the change's timer", "100 1/90 8", "")
	p.choose("shutter=1/125")
	p.send()
	p.wantRequests("after another change", "GET /api/status", "GET /api/settings", "GET /api/magnification", "PUT /api/settings")
	cam.waitValue(t, camera.Shutter, "1/125")

	// A change on its way when the button is pressed.
	p.choose("shutter=1/45")
	p.js(`holdNext("PUT /api/settings")`)
	p.startTime(sendDelay)
	waitFor(t, "the change", func() bool {
		return strings.Contains(p.js("requests.join()"), "PUT")
	})
	p.typeID("2")
	p.click("take-photo")
	p.passTime(0)
	if got := p.js("requests.join()"); strings.Contains(got, "POST") {
		t.Errorf("the capture was sent before the change was answered: %s", got)
	}
	p.js("letGo()")
	p.waitPhotoNote("after the second photo", ts.savedNote("2-obverse.dng"))
	cam.setPhoto(func() {
		if got := strings.Join(cam.shutters, " "); got != "1/90 1/45" {
			t.Errorf("the photos were taken at %s, want 1/90 1/45", got)
		}
	})
}

func TestRefusedChangeBeforeThePhoto(t *testing.T) {
	t.Parallel()
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		p, _, cam := photoPage(t)
		cam.set(func() { cam.refuse = errors.New("the camera said no") })
		p.countRequests()
		p.typeID("1")
		p.choose("shutter=1/90")
		p.click("take-photo")
		p.waitPhotoNote("after a refused change", "Not taken: the exposure could not be changed")
		p.waitExposure("after a refused change", "100 1/60 8", "Not changed: the camera said no")
		p.wantDisabled("after a refused change", "")
		p.wantRequests("after a refused change", "PUT /api/settings")
		cam.wantPhotos(t, 0)
	})

	t.Run("overtaken", func(t *testing.T) {
		t.Parallel()
		p, ts, cam := photoPage(t)
		p.countRequests()
		p.js(`holdNext("PUT /api/settings", [400, { error: "the camera said no" }])`)
		p.choose("shutter=1/90")
		p.startTime(sendDelay)
		waitFor(t, "the first change", func() bool {
			return strings.Contains(p.js("requests.join()"), "PUT")
		})
		p.choose("shutter=1/125")
		p.typeID("1")
		p.click("take-photo")
		cam.waitValue(t, camera.Shutter, "1/125")
		p.js("letGo()")
		p.waitPhotoNote("after an overtaken refusal", ts.savedNote("1-obverse.dng"))
		p.waitExposure("after an overtaken refusal", "100 1/125 8", "")
		cam.setPhoto(func() {
			if got := strings.Join(cam.shutters, " "); got != "1/125" {
				t.Errorf("the photo was taken at %s, want 1/125", got)
			}
		})
	})

	t.Run("thrown", func(t *testing.T) {
		t.Parallel()
		p, _, cam := photoPage(t)
		p.countRequests()
		p.js(`holdNext("PUT /api/settings", "throw")`)
		p.typeID("1")
		p.choose("shutter=1/90")
		p.click("take-photo")
		p.js("letGo()")
		p.waitPhotoNote("after a change that threw", "Not taken: coinbench stopped answering")
		p.wantDisabled("after a change that threw", "")
		p.wantRequests("after a change that threw", "PUT /api/settings")
		cam.wantPhotos(t, 0)
		if got := p.js("uncaught"); got != "0" {
			t.Errorf("%s promises were not caught", got)
		}
	})
}

func TestPageDuringALongPhoto(t *testing.T) {
	t.Parallel()
	p, _, cam := photoPage(t)
	p.countRequests()
	letGo := hold(t, cam)
	p.typeID("1")
	p.js(`document.getElementById("take-photo").focus()`)
	p.pressEnter()
	cam.waitPhotos(t, 1)
	for range 5 {
		p.passTime(time.Second)
	}
	// The statuses name this page's own photo.
	p.wantPhotoNote("during the photo", "Taking the photo")
	p.wantShows("during the photo", watching)
	p.waitExposure("during the photo", "[100] [1/60] [8]", "")
	p.wantRequests("during the photo", `POST /api/captures {"id":"1","side":"obverse"}`,
		"GET /api/status", "GET /api/status", "GET /api/status", "GET /api/status", "GET /api/status")

	letGo()
	waitFor(t, "the controls", func() bool {
		return p.disabled() == ""
	})
	p.wantFocus("after the photo", "take-photo")
	p.passTime(time.Second)
	p.wantRequests("after the photo", "GET /api/status", "GET /api/settings", "GET /api/magnification")
}

func TestPhotoFromAnotherPage(t *testing.T) {
	t.Parallel()
	p, ts, cam := photoPage(t)
	for _, tt := range []struct {
		name  string
		focus string
		want  string
	}{
		{"with the focus on the shutter", `document.getElementById("shutter").focus()`, "shutter"},
		{"with the focus nowhere", `document.activeElement.blur()`, "BODY"},
	} {
		p.js(tt.focus)
		letGo := hold(t, cam)
		answer := ts.captureLater(captureOf(tt.name, "obverse", false))
		cam.waitPhotos(t, cam.photos()+1)
		p.passTime(time.Second)
		p.wantPhotoNote(tt.name, "A photo is being taken")
		p.wantDisabled(tt.name, allDisabled)
		// A screen reader would read the note out again.
		p.countNoteWrites()
		p.passTime(time.Second)
		if got := p.js("noteWrites"); got != "0" {
			t.Errorf("%s, another update wrote the note %s times", tt.name, got)
		}
		p.countRequests()
		p.clickAt(0.5, 0.5)
		p.wantRequests(tt.name + ", after a click on the picture")

		letGo()
		wantCode(t, answer, http.StatusCreated)
		p.passTime(time.Second)
		p.wantPhotoNote(tt.name+", after the photo", "")
		p.wantDisabled(tt.name+", after the photo", "")
		p.wantFocus(tt.name+", after the photo", tt.want)
	}

	// A status that can't be read counts as no photo.
	letGo := hold(t, cam)
	answer := ts.captureLater(captureOf("stop", "obverse", false))
	cam.waitPhotos(t, 3)
	p.passTime(time.Second)
	p.wantPhotoNote("before coinbench stops", "A photo is being taken")
	ts.stop()
	p.passTime(time.Second)
	p.wantPhotoNote("with coinbench stopping", "")
	letGo()
	wantCode(t, answer, http.StatusCreated)
}

// countNoteWrites counts from now on how often the page writes the notes
// beside and below "Take photo". The count is in noteWrites.
func (p *page) countNoteWrites() {
	p.t.Helper()
	p.js(`{
		window.noteWrites = 0;
		const count = (records) => { noteWrites += records.length; };
		for (const id of ["photo-note", "slow-note"]) {
			new MutationObserver(count).observe(document.getElementById(id), { subtree: true, childList: true, characterData: true });
		}
	}`)
}

func TestPressDuringAnotherPagesPhoto(t *testing.T) {
	t.Parallel()
	p, ts, cam := photoPage(t)
	letGo := hold(t, cam)
	answer := ts.captureLater(captureOf("1", "obverse", false))
	cam.waitPhotos(t, 1)
	p.countRequests()
	p.typeID("2")
	p.click("take-photo")
	p.waitPhotoNote("after the press", "Not saved: a photo is being taken")
	p.wantDisabled("after the press", allDisabled)
	p.passTime(time.Second)
	p.wantRequests("after the press and an update", `POST /api/captures {"id":"2","side":"obverse"}`, "GET /api/status")
	p.wantDisabled("after an update", allDisabled)
	p.wantPhotoNote("after an update", "Not saved: a photo is being taken")

	letGo()
	wantCode(t, answer, http.StatusCreated)
	p.passTime(time.Second)
	p.wantDisabled("after the photo", "")
	p.wantPhotoNote("after the photo", "Not saved: a photo is being taken")

	cam.setPhoto(func() { cam.failWith = camera.ErrNotManual })
	p.click("take-photo")
	p.waitPhotoNote("with the dial off M", "Not saved: the mode dial is not on M")
	p.wantDisabled("with the dial off M", "")

	// A press whose change is refused sends no capture, and so learns
	// nothing of another page's photo.
	cam.setPhoto(func() { cam.failWith = nil })
	letGo = hold(t, cam)
	answer = ts.captureLater(captureOf("3", "obverse", false))
	cam.waitPhotos(t, 3)
	p.js(`holdNext("PUT /api/settings", [503, { error: "the camera is busy" }])`)
	p.choose("shutter=1/90")
	p.click("take-photo")
	p.passTime(time.Second)
	p.js("letGo()")
	const notTaken = "Not taken: the exposure could not be changed"
	p.waitPhotoNote("after a refused change", notTaken)
	p.wantDisabled("after a refused change", allDisabled)
	p.passTime(time.Second)
	p.wantPhotoNote("after a refused change and an update", notTaken)
	p.wantDisabled("after a refused change and an update", allDisabled)
	letGo()
	wantCode(t, answer, http.StatusCreated)
	p.passTime(time.Second)
	p.wantDisabled("after the other photo", "")
	cam.wantPhotos(t, 3)
}

func TestSlowShutterNote(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	cam.settings[camera.Shutter] = offers("1/13", "2 1.3 1 1/13")
	ts := startConnected(t, cam)
	p := openWatching(t, ts)
	slowNote := func(when, want string) {
		t.Helper()
		got := unquote(t, p.js(`(() => {
			const note = document.getElementById("slow-note");
			return note.checkVisibility() ? note.textContent : "hidden: " + note.textContent;
		})()`))
		if got != want {
			t.Errorf("%s the slow shutter note says %q, want %q", when, got, want)
		}
	}
	slow := func(shutter string) string {
		return "Slow shutter (" + shutter + "). A photo should not need one this slow: check the light. It is taken anyway."
	}
	slowNote("at 1/13", "")
	p.choose("shutter=2")
	slowNote("at 2", slow("2"))
	p.wantDisabled("at 2", "")
	if got := p.js(`(document.getElementById("take-photo").ariaDescribedByElements ?? []).map((e) => e.id).join()`); got != `"slow-note"` {
		t.Errorf("the button is described by %s", got)
	}
	p.choose("shutter=1")
	slowNote("at 1", "")
	p.choose("shutter=1.3")
	slowNote("at 1.3", slow("1.3"))

	letGo := hold(t, cam)
	p.typeID("1")
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	slowNote("during the photo", slow("1.3"))
	letGo()
	p.waitPhotoNote("after the photo", ts.savedNote("1-obverse.dng"))
	slowNote("after the photo", slow("1.3"))
	cam.setPhoto(func() {
		if got := strings.Join(cam.shutters, " "); got != "1.3" {
			t.Errorf("the photo was taken at %s, want 1.3", got)
		}
	})

	p.choose("shutter=1/13")
	p.send()
	cam.waitValue(t, camera.Shutter, "1/13")
	cam.set(func() { cam.refuse = errors.New("the camera said no") })
	p.choose("shutter=2")
	slowNote("at 2 before it is sent", slow("2"))
	p.send()
	p.waitExposure("after a refused change", "100 1/13 8", "Not changed: the camera said no")
	slowNote("after a refused change", "")
}

func TestSlowShutterFromTheCamera(t *testing.T) {
	t.Parallel()
	ts := startConnected(t, camera.NewFake())
	p := openWatching(t, ts)
	slowNote := func(when, want string) {
		t.Helper()
		if got := unquote(t, p.js(`document.getElementById("slow-note").textContent`)); got != want {
			t.Errorf("%s the slow shutter note says %q, want %q", when, got, want)
		}
	}
	ts.wantAnswer(t, "PUT", change(camera.Shutter, "30"), http.StatusNoContent, "")
	p.passTime(time.Second)
	slowNote("at 30", "Slow shutter (30). A photo should not need one this slow: check the light. It is taken anyway.")
	p.countNoteWrites()
	p.passTime(time.Second)
	p.passTime(time.Second)
	if got := p.js("noteWrites"); got != "0" {
		t.Errorf("two updates at 30 wrote the notes %s times", got)
	}
	ts.wantAnswer(t, "PUT", change(camera.Shutter, "1/13"), http.StatusNoContent, "")
	p.passTime(time.Second)
	slowNote("at 1/13", "")

	// The page has no list of its own.
	p.js(`{
		const send = window.fetch;
		window.fetch = async (...request) => {
			const answer = await send(...request);
			if (request[0] !== "/api/settings" || request[1]) {
				return answer;
			}
			const body = await answer.json();
			body.shutter.slow = window.slow;
			return new Response(JSON.stringify(body), { status: answer.status });
		};
		window.slow = ["1/13"];
	}`)
	p.passTime(time.Second)
	slowNote("at 1/13 called slow", "Slow shutter (1/13). A photo should not need one this slow: check the light. It is taken anyway.")
	ts.wantAnswer(t, "PUT", change(camera.Shutter, "30"), http.StatusNoContent, "")
	p.passTime(time.Second)
	slowNote("at 30 not called slow", "")
	p.js(`window.slow = undefined`)
	p.passTime(time.Second)
	slowNote("at 30 without slow", "")
}

func TestPageOpenedDuringAPhoto(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	letGo := hold(t, cam)
	answer := ts.captureLater(captureOf("1", "obverse", false))
	cam.waitPhotos(t, 1)
	p := openPageWith(t, ts, countScript)
	// The stream is open, but no frame comes during the photo.
	p.wantShows("during the photo", `{"camera":"Fake camera","live":"no frame","paused":false,"exposure":false,"magnify":false,"photo":true}`)
	p.wantPhotoNote("during the photo", "A photo is being taken")
	if got := p.js(`document.getElementById("take-photo").disabled`); got != "true" {
		t.Errorf("during the photo the button's disabled is %s, want true", got)
	}
	p.wantRequests("during the photo", "GET /api/status")

	letGo()
	wantCode(t, answer, http.StatusCreated)
	p.passTime(time.Second)
	p.waitShows(watching)
	p.wantDisabled("after the photo", "")
	p.wantPhotoNote("after the photo", "")
}

func TestStatusFromBeforeTheAnswer(t *testing.T) {
	t.Parallel()
	p, ts, cam := photoPage(t)
	letGo := hold(t, cam)
	p.typeID("1")
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	p.countRequests()
	p.js(`holdNext("GET /api/status")`)
	p.startTime(time.Second)
	waitFor(t, "the status", func() bool {
		return strings.Contains(p.js("requests.join()"), "GET /api/status")
	})
	letGo()
	p.waitPhotoNote("after the photo", ts.savedNote("1-obverse.dng"))
	p.js("letGo()")
	// The update has ended when it has set its timer, beside measure()'s.
	waitFor(t, "the update", func() bool {
		return p.js("timers.size") == "2"
	})
	if got := p.requests(); !strings.Contains(got, `GET /api/status answered`) {
		t.Errorf("the held status was not answered: %s", got)
	}
	p.wantDisabled("after a status from before the answer", "")
}

func TestPhotoSavedWhileCoinbenchStops(t *testing.T) {
	t.Parallel()
	p, ts, cam := photoPage(t)
	letGo := hold(t, cam)
	p.typeID("1")
	p.js(`document.getElementById("take-photo").focus()`)
	p.pressEnter()
	cam.waitPhotos(t, 1)
	ts.stop()
	p.passTime(time.Second)
	p.wantShows("with coinbench stopping", `{"camera":"coinbench is not running","live":false,"paused":false,"exposure":false,"magnify":false,"photo":false}`)
	p.wantPhotoNote("with coinbench stopping", "Taking the photo")

	letGo()
	p.waitPhotoNote("after the photo", ts.savedNote("1-obverse.dng"))
	wantFile(t, filepath.Join(ts.dir, "1-obverse.dng"), "photo 1")
	p.wantFocus("after the photo", "BODY")
	select {
	case <-ts.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve didn't return")
	}

	restarted := startServerOn(t, ts.port, cameras(camera.NewFake()))
	restarted.waitStatus(t, "", connected)
	p.passTime(time.Second)
	p.waitShows(watching)
	p.wantDisabled("with coinbench back", "")
}

func TestPhotoWhenCoinbenchIsGone(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	ts := startServerGrace(t, 0, filepath.Join(t.TempDir(), "photos"), cameras(cam), time.Second)
	ts.waitStatus(t, "", connected)
	p := openWatching(t, ts)
	letGo := hold(t, cam)
	p.typeID("1")
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	ts.stop()
	p.passTime(time.Second)
	p.wantShows("with coinbench stopping", `{"camera":"coinbench is not running","live":false,"paused":false,"exposure":false,"magnify":false,"photo":false}`)
	p.waitPhotoNote("after the limit", "coinbench stopped answering. The photo may still have been saved.")
	select {
	case <-ts.done:
	case <-time.After(5 * time.Second):
		t.Fatal("Serve didn't return")
	}
	letGo()

	restarted := startServerOn(t, ts.port, cameras(camera.NewFake()))
	restarted.waitStatus(t, "", connected)
	p.passTime(time.Second)
	p.waitShows(watching)
	p.wantDisabled("with coinbench back", "")
}

func TestPhotoWhenTheCameraGoesAway(t *testing.T) {
	t.Parallel()
	p, _, cam := photoPage(t)
	letGo := hold(t, cam)
	// The session drops the camera for this error.
	cam.setPhoto(func() { cam.failWith = fmt.Errorf("the photo: %w", camera.ErrDisconnected) })
	p.typeID("1")
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	letGo()
	p.waitPhotoNote("after the photo", "Not saved: the photo: camera disconnected")
	p.passTime(time.Second)
	if got := p.js(`document.getElementById("photo").checkVisibility()`); got != "false" {
		t.Error("the box still shows without the camera")
	}
	p.wantPhotoNote("without the camera", "Not saved: the photo: camera disconnected")
}
