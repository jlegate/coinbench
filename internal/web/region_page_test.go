package web

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
)

// The outline of the chosen profile's sampling region on live view, and the
// line in the box that says the same.

// outlined is where the outline is, in fractions of the picture's box, and
// whether any of it is in the box.
type outlined struct {
	X, Y, W, H float64
	Shows      bool
	// The box's size in pixels.
	Width, Height float64
}

func (p *page) outline() outlined {
	p.t.Helper()
	var got outlined
	p.jsInto(&got, `(() => {
		const outline = document.getElementById("region");
		const frame = document.getElementById("frame").getBoundingClientRect();
		const { left, top, right, bottom } = outline.getBoundingClientRect();
		const inBox = right > frame.left && left < frame.right && bottom > frame.top && top < frame.bottom;
		return {
			x: (left - frame.left) / frame.width,
			y: (top - frame.top) / frame.height,
			w: (right - left) / frame.width,
			h: (bottom - top) / frame.height,
			shows: outline.checkVisibility() && inBox,
			width: frame.width,
			height: frame.height,
		};
	})()`)
	return got
}

// wantOutline checks that the outline is on r, to within a pixel, when the
// box shows the part shown of the frame.
func (p *page) wantOutline(when string, r profile.Region, shown camera.Part) {
	p.t.Helper()
	got := p.outline()
	want := [4]float64{(r.X - shown.X) / shown.W, (r.Y - shown.Y) / shown.H, r.W / shown.W, r.H / shown.H}
	near := [4]float64{1 / got.Width, 1 / got.Height, 1 / got.Width, 1 / got.Height}
	for i, at := range [4]float64{got.X, got.Y, got.W, got.H} {
		if !got.Shows || math.Abs(at-want[i]) > near[i] {
			p.t.Errorf("%s the outline is at %.4f, shows %t, want %.4f", when, [4]float64{got.X, got.Y, got.W, got.H}, got.Shows, want)
			return
		}
	}
}

func (p *page) wantNoOutline(when string) {
	p.t.Helper()
	if got := p.outline(); got.Shows {
		p.t.Errorf("%s the outline shows at %.4f, want none", when, [4]float64{got.X, got.Y, got.W, got.H})
	}
}

// wantRegionText checks the line about the sampling region, "hidden" while it is.
func (p *page) wantRegionText(when, want string) {
	p.t.Helper()
	got := unquote(p.t, p.js(`(() => {
		const line = document.getElementById("region-text");
		return line.checkVisibility() ? line.textContent : "hidden";
	})()`))
	if got != want {
		p.t.Errorf("%s the line says %q, want %q", when, got, want)
	}
}

// writeProfileFile writes text as the file of the profile name, as an edit by hand does.
func (ts *testServer) writeProfileFile(t *testing.T, name, text string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(ts.profiles.Dir, name+".json"), []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

// withRegion returns testProfile() with another name and region.
func withRegion(name string, r profile.Region) profile.Profile {
	p := testProfile()
	p.Name = name
	p.SamplingRegion = r
	return p
}

const (
	backgroundText = "Sampling region: left 3%, top 30%, width 10%, height 40% of the frame."
	brokenText     = "This profile can't be used: broken.json: jsontext: unexpected EOF after offset 1"
	goneText       = "This profile can't be used: its file is gone"
)

func TestRegionOutline(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	bare := testProfile()
	bare.Name = "bare"
	bare.SamplingRegion = profile.Region{}
	ts := startConnected(t, cam)
	for _, saved := range []profile.Profile{sideProfile(), bare} {
		ts.saveProfile(t, saved)
	}
	ts.writeProfileFile(t, "broken", "{")
	p := openWatching(t, ts)
	p.waitOptions("None, plain JPEG\nbare\nbroken\nside")
	p.wantNoOutline("with None")
	p.wantRegionText("with None", "hidden")

	p.chooseProfile("side")
	p.wantOutline("with side", background, camera.WholeFrame)
	p.wantRegionText("with side", backgroundText)
	for _, size := range []struct{ width, height int }{
		{1826, 965},
		{1120, 700},
		{800, 900},
	} {
		p.resize(size.width, size.height)
		p.wantOutline(fmt.Sprintf("at %v", size), background, camera.WholeFrame)
	}
	// A screen reader skips the outline, and reads the line as plain text.
	if got := p.js(`[document.getElementById("region").ariaHidden, document.getElementById("region-text").role].join()`); got != `"true,"` {
		t.Errorf("the outline's aria-hidden and the line's role are %s, want true and none", got)
	}

	for _, tt := range []struct{ name, text string }{
		{"bare", "No sampling region yet."},
		{"broken", brokenText},
		{"", "hidden"},
	} {
		p.chooseProfile(tt.name)
		p.wantNoOutline(fmt.Sprintf("with %q", tt.name))
		p.wantRegionText(fmt.Sprintf("with %q", tt.name), tt.text)
	}

	// Deleted elsewhere, it stays chosen until it is chosen no more.
	p.chooseProfile("side")
	if err := ts.profiles.Delete("side"); err != nil {
		t.Fatal(err)
	}
	p.passTime(time.Second)
	p.wantNoOutline("with side deleted elsewhere")
	p.wantRegionText("with side deleted elsewhere", goneText)
}

func TestRegionFollowsTheFile(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, sideProfile())
	p.chooseProfile("side")
	p.send()
	p.wantOutline("at first", background, camera.WholeFrame)

	moved := sideProfile()
	moved.SamplingRegion = profile.Region{
		X: 0.5,
		Y: 0.07,
		W: 0.125,
		H: 0.2,
	}
	moved.Shutter = "1/90"
	ts.saveProfile(t, moved)
	p.passTime(time.Second)
	p.wantOutline("after an edit", moved.SamplingRegion, camera.WholeFrame)
	p.wantRegionText("after an edit", "Sampling region: left 50%, top 7%, width 12.5%, height 20% of the frame.")
	// The note about settings that differ follows the file too.
	p.wantFlag("after an edit", "Shutter is 1/30, but side uses 1/90. [button]")

	ts.writeProfileFile(t, "side", "{")
	p.passTime(time.Second)
	p.wantNoOutline("with the file broken")
	p.wantRegionText("with the file broken", strings.Replace(brokenText, "broken.json", "side.json", 1))
	p.wantFlag("with the file broken", "")

	ts.saveProfile(t, sideProfile())
	p.passTime(time.Second)
	p.wantOutline("with the file mended", background, camera.WholeFrame)
	p.wantRegionText("with the file mended", backgroundText)

	if err := ts.profiles.Delete("side"); err != nil {
		t.Fatal(err)
	}
	p.passTime(time.Second)
	p.wantNoOutline("with the file deleted")
	p.wantRegionText("with the file deleted", goneText)

	// The dropdown keeps the names of the first list.
	ts.saveProfile(t, withRegion("later", background))
	p.passTime(time.Second)
	if got, want := p.options(), "None, plain JPEG\nside"; got != want {
		t.Errorf("after lists with other names the dropdown has %q, want %q", got, want)
	}
	p.wantNothingUncaught()
}

// The list asks the camera nothing, so it is read during a photo too.
func TestRegionDuringAPhoto(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, sideProfile())
	p.chooseProfile("side")
	p.send()
	letGo := hold(t, cam)
	p.typeID("1")
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	p.passTime(time.Second)
	p.wantOutline("during the photo", background, camera.WholeFrame)

	moved := sideProfile()
	moved.SamplingRegion = profile.Region{
		X: 0.5,
		Y: 0.5,
		W: 0.25,
		H: 0.25,
	}
	moved.Shutter = "1/90"
	ts.saveProfile(t, moved)
	p.passTime(time.Second)
	p.wantOutline("after an edit during the photo", moved.SamplingRegion, camera.WholeFrame)
	p.wantFlag("after an edit during the photo", "Shutter is 1/30, but side uses 1/90. [disabled]")
	letGo()
	p.waitPhotoNote("after the photo", ts.savedNote("1-obverse.dng"))
}

func TestRegionWhenTheListFails(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, sideProfile())
	p.chooseProfile("side")
	p.send()
	p.nudge("Shutter darker")
	p.send()
	p.wantOutline("at first", background, camera.WholeFrame)
	p.js(`{
		window.noteWrites = 0;
		new MutationObserver((records) => { noteWrites += records.length; })
			.observe(profileNote, { subtree: true, childList: true, characterData: true });
	}`)

	// A file where the folder was.
	dir := ts.profiles.Dir
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cantRead := fmt.Sprintf("The profiles can't be read: open %s: not a directory", dir)
	for i := range 3 {
		p.passTime(time.Second)
		when := fmt.Sprintf("after %d failed reads", i+1)
		p.wantNoOutline(when)
		p.wantRegionText(when, cantRead)
		if got := p.profileNote(); got != cantRead {
			t.Errorf("%s the note says %q, want %q", when, got, cantRead)
		}
	}
	if got := p.js("noteWrites"); got != "1" {
		t.Errorf("three failed reads wrote the note %s times, want once", got)
	}
	p.wantProfile("with the list failing", "side")
	p.wantFlag("with the list failing", "Shutter is 1/45, but side uses 1/30. [button]")
	// Another choice leaves the note, since the line in the box goes with "None".
	p.chooseProfile("")
	p.passTime(time.Second)
	if got := p.profileNote(); got != cantRead {
		t.Errorf("with None chosen the note says %q, want %q", got, cantRead)
	}
	p.chooseProfile("side")

	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(dir+".away", dir); err != nil {
		t.Fatal(err)
	}
	p.passTime(time.Second)
	p.wantOutline("with the list back", background, camera.WholeFrame)
	p.wantRegionText("with the list back", backgroundText)
	if got := p.profileNote(); got != "" {
		t.Errorf("with the list back the note says %q, want nothing", got)
	}
	p.wantNothingUncaught()
}

func TestRegionMagnified(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	small := profile.Region{
		X: 0.45,
		Y: 0.45,
		W: 0.05,
		H: 0.05,
	}
	p, _ := profilesPage(t, cam, withRegion("small", small), withRegion("corner", background))
	p.chooseProfile("small")
	p.wantOutline("at 1x", small, camera.WholeFrame)

	p.pressLevel("5x")
	p.waitMagnified(cam.Fake, 5, 0.4, 0.4, "5x")
	_, part := cam.Magnification()
	p.wantOutline("at 5x", small, part)

	// The page's doubled level shows the middle half of the camera's part.
	p.pressLevel("10x")
	p.waitMagnified(cam.Fake, 5, 0.4, 0.4, "10x")
	p.wantOutline("at 10x", small, camera.Part{X: 0.45, Y: 0.45, W: 0.1, H: 0.1})

	p.chooseProfile("corner")
	p.wantNoOutline("at 10x with a region outside the view")
	p.wantRegionText("at 10x with a region outside the view", backgroundText)

	p.pressLevel("1x")
	p.waitMagnified(cam.Fake, 1, 0, 0, "1x")
	p.wantOutline("back at 1x", background, camera.WholeFrame)
}

func TestRegionHiddenWithThePicture(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	ts.saveProfile(t, sideProfile())
	// The camera says nothing about the view until it may.
	p := openPageWith(t, ts, `{
		const send = window.fetch;
		window.fetch = (url, options) => url === "/api/magnification" && !window.viewAllowed ?
			Promise.resolve(new Response('{"error": "the camera is busy"}', { status: 503 })) : send(url, options);
	}`)
	p.waitOptions("None, plain JPEG\nside")
	p.chooseProfile("side")
	p.passTime(time.Second)
	if got := p.js(`live.checkVisibility()`); got != "true" {
		t.Fatal("the picture doesn't show")
	}
	p.wantNoOutline("before the camera has said what the view is")
	p.wantRegionText("before the camera has said what the view is", backgroundText)
	// A drag then does nothing, and throws nothing.
	p.js(`window.errors = 0; addEventListener("error", () => errors++)`)
	p.click("set-region")
	p.drag(0.1, 0.2, 0.3, 0.5)
	if got := p.js("errors"); got != "0" {
		t.Errorf("a drag before the camera has said what the view is threw %s errors", got)
	}
	p.wantFields("after a drag before the camera has said what the view is", "3 30 10 40")
	p.click("cancel-region")
	p.js(`window.viewAllowed = true`)
	p.passTime(time.Second)
	p.waitShows(watching)
	p.wantOutline("after the camera has said what the view is", background, camera.WholeFrame)

	p.passTime(idleLimit)
	p.wantShows("at the limit", paused)
	p.wantNoOutline("on a paused page")
	p.click("start")
	p.passTime(time.Second)
	p.waitShows(watching)
	p.wantOutline("after Start live view", background, camera.WholeFrame)

	cam.Disconnect()
	waitFor(t, "the camera to go", func() bool { return !ts.session.Status().Connected })
	p.passTime(time.Second)
	if got := p.js(`live.checkVisibility()`); got != "false" {
		t.Fatal("the picture shows without a camera")
	}
	p.wantNoOutline("without a camera")
}

func TestClickThroughTheOutline(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	middle := profile.Region{
		X: 0.3,
		Y: 0.3,
		W: 0.4,
		H: 0.4,
	}
	p, _ := profilesPage(t, cam, withRegion("middle", middle))
	p.chooseProfile("middle")
	p.wantOutline("at 1x", middle, camera.WholeFrame)
	// On the outline's left line, at its middle.
	if got := p.js(`(() => {
		const { left, top, height } = document.getElementById("region").getBoundingClientRect();
		return document.elementFromPoint(left + 1, top + height / 2).id;
	})()`); got != `"live"` {
		t.Errorf("on the outline's line is the element %s, want the picture", got)
	}
	p.clickAt(0.3, 0.5)
	p.waitMagnified(cam.Fake, 5, 0.2, 0.4, "5x")
}

// The dropdown's options and the copies of the profiles can hold different
// names, and Create adds an option only where the dropdown has none.
func TestCreateBetweenLists(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, withRegion("new", background))

	// Deleted elsewhere, and a list without it has come.
	if err := ts.profiles.Delete("new"); err != nil {
		t.Fatal(err)
	}
	p.passTime(time.Second)
	p.typeName("new")
	p.pressEnter()
	p.waitProfileNote("after making it again", madeNote("new"))
	// The next list leaves the note.
	p.passTime(time.Second)
	if got := p.profileNote(); got != madeNote("new") {
		t.Errorf("a second after making it again the note says %q, want %q", got, madeNote("new"))
	}
	if got, want := p.options(), "None, plain JPEG\nnew"; got != want {
		t.Errorf("after making it again the dropdown has %q, want %q", got, want)
	}

	// A list that has the new profile comes before the answer.
	p.js(`holdNext("POST /api/profiles")`)
	p.typeName("newer")
	p.pressEnter()
	waitFor(t, "the file", func() bool {
		_, err := os.Stat(filepath.Join(ts.profiles.Dir, "newer.json"))
		return err == nil
	})
	p.passTime(time.Second)
	p.js("letGo()")
	p.waitProfileNote("after a list before the answer", madeNote("newer"))
	if got, want := p.options(), "None, plain JPEG\nnew\nnewer"; got != want {
		t.Errorf("after a list before the answer the dropdown has %q, want %q", got, want)
	}
	p.chooseProfile("newer")
	p.wantRegionText("with the new profile", "No sampling region yet.")
	p.wantNothingUncaught()
}

// Selecting a sampling region on the page: the drag, the fields, Measure and Save.

const (
	measuredNote = "Measured. Nothing is saved yet. Check the numbers, then press Save."
	changedNote  = "The rectangle has changed. Measure again."
	emptyNote    = "Not measured: drag a rectangle on the picture, or fill in all four numbers."
	// The last line of a measurement's result.
	saveWrites = "Save writes the sampling region, the two numbers and the background's color."
	ownNumbers = "The target and the JPEG brightness are the profile's."
	// What Measure and Save say when sideProfile() moves from background to
	// rightOfBackground under stepRight(0.5).
	halfMeasured = "Measured: red 0.150, green 0.200, blue 0.175, even within 0.00 stop.\n" +
		"The new place is 1.00 stop darker than the old one. Carried over: the target from 0.4 to 0.2 " +
		"and the JPEG brightness from 0.8 to 0.4, so photos stay as bright as before.\n" + saveWrites
	halfResult = halfMeasured + "\nTarget 0.2, JPEG 0.4\n[Save]"
	halfSaved  = "Saved the sampling region of side, with target 0.2 and JPEG brightness 0.4."
)

// selectPage opens the page on a camera whose photos are regionPhoto(light),
// with these profiles and sideProfile() saved, side chosen and its settings sent.
func selectPage(t *testing.T, light func(x, y float64) float64, others ...profile.Profile) (*page, *testServer, *photoCamera) {
	t.Helper()
	cam := newPhotoCamera()
	cam.data = regionPhoto(light).DNG()
	p, ts := profilesPage(t, cam, append(others, sideProfile())...)
	p.chooseProfile("side")
	p.send()
	cam.waitValue(t, camera.Aperture, "11")
	p.requests()
	return p, ts, cam
}

// drag drags with the mouse on the picture's box from one place to another,
// in fractions of the box, in a few moves. A place can be outside the box.
func (p *page) drag(fromX, fromY, toX, toY float64) {
	p.t.Helper()
	p.mouse("mousePressed", fromX, fromY)
	const moves = 4
	for i := 1; i <= moves; i++ {
		f := float64(i) / moves
		p.mouse("mouseMoved", fromX+f*(toX-fromX), fromY+f*(toY-fromY))
	}
	p.mouse("mouseReleased", toX, toY)
}

// mouse sends one event of the mouse with the left button down, at a place in
// fractions of the picture's box.
func (p *page) mouse(kind string, x, y float64) {
	p.t.Helper()
	p.js(`document.getElementById("frame").scrollIntoView()`)
	b := p.box("frame")
	p.input("Input.dispatchMouseEvent", fmt.Sprintf(`{"type": %q, "x": %v, "y": %v, "button": "left", "buttons": 1, "clickCount": 1}`,
		kind, b.X+x*b.Width, b.Y+y*b.Height))
}

// fields returns what the four fields hold, or "hidden" while the group is.
func (p *page) fields() string {
	p.t.Helper()
	return unquote(p.t, p.js(`regionGroup.checkVisibility() ? Object.values(regionFields).map((field) => field.value).join(" ") : "hidden"`))
}

func (p *page) wantFields(when, want string) {
	p.t.Helper()
	if got := p.fields(); got != want {
		p.t.Errorf("%s the fields hold %q, want %q", when, got, want)
	}
}

// wantDragged checks that the fields hold about these numbers, in percent. A
// mouse event is placed on a whole pixel, which is about 0.1% of the box.
func (p *page) wantDragged(when string, want [4]float64) {
	p.t.Helper()
	var got [4]float64
	if _, err := fmt.Sscan(p.fields(), &got[0], &got[1], &got[2], &got[3]); err != nil {
		p.t.Fatalf("%s the fields hold %q: %v", when, p.fields(), err)
	}
	for i := range got {
		if math.Abs(got[i]-want[i]) > 0.25 {
			p.t.Errorf("%s the fields hold %v, want about %v", when, got, want)
			return
		}
	}
}

// typeField types text into a field, in place of what it holds.
func (p *page) typeField(id, text string) {
	p.t.Helper()
	p.js(fmt.Sprintf(`document.getElementById(%q).focus(); document.getElementById(%q).select()`, id, id))
	if text == "" {
		p.press("Delete", 46)
		return
	}
	p.call("Input.insertText", map[string]any{"text": text}, nil)
}

// result returns the lines of the measurement's result and what the two
// fields hold, or "hidden" without it. "[x] settings" or "[ ] settings" follows
// while the checkbox shows, and "[Save]" while Save does.
func (p *page) result() string {
	p.t.Helper()
	return unquote(p.t, p.js(`(() => {
		if (!regionResult.checkVisibility()) {
			return "hidden";
		}
		const lines = Array.from(regionValues.children, (line) => line.textContent);
		lines.push("Target " + targetField.value + ", JPEG " + jpegLevelField.value);
		if (saveSettingsLabel.checkVisibility()) {
			lines.push(saveSettings.checked ? "[x] settings" : "[ ] settings");
		}
		if (saveButton.checkVisibility()) {
			lines.push("[Save]");
		}
		return lines.join("\n");
	})()`))
}

func (p *page) wantResult(when, want string) {
	p.t.Helper()
	if got := p.result(); got != want {
		p.t.Errorf("%s the result is %q, want %q", when, got, want)
	}
}

// wantDraft checks that the outline shows r with a dashed line.
func (p *page) wantDraft(when string, r profile.Region) {
	p.t.Helper()
	p.wantOutline(when, r, camera.WholeFrame)
	if got := p.js(`getComputedStyle(regionOutline).borderTopStyle`); got != `"dashed"` {
		p.t.Errorf("%s the outline's line is %s, want dashed", when, got)
	}
}

// wantSaved checks that the outline shows r with a solid line, which is the profile's.
func (p *page) wantSaved(when string, r profile.Region) {
	p.t.Helper()
	p.wantOutline(when, r, camera.WholeFrame)
	if got := p.js(`getComputedStyle(regionOutline).borderTopStyle`); got != `"solid"` {
		p.t.Errorf("%s the outline's line is %s, want solid", when, got)
	}
}

func measureOf(r string) string {
	return "POST /api/profiles/side/measurements " + r
}

func TestDragSelectsARegion(t *testing.T) {
	t.Parallel()
	p, _, cam := selectPage(t, nil)
	// Without selecting a drag draws nothing, and its click magnifies.
	p.drag(0.6, 0.6, 0.7, 0.7)
	p.waitMagnified(cam.Fake, 5, 0.6, 0.6, "5x")
	p.pressLevel("1x")
	p.waitMagnified(cam.Fake, 1, 0, 0, "1x")
	p.wantFields("without selecting", "hidden")
	p.wantSaved("without selecting", background)
	if got := p.js(`[getComputedStyle(frame).cursor, magnifyHint.checkVisibility()].join()`); got != `"zoom-in,true"` {
		t.Errorf("without selecting the cursor and the hint are %s, want zoom-in and shown", got)
	}
	p.requests()

	p.focusOn("set-region")
	p.pressEnter()
	p.wantFields("at the start", "3 30 10 40")
	p.wantFocus("at the start", "region-x")
	p.wantDraft("at the start", background)
	// A click with no press before it, as a screen reader can send.
	p.js("live.click()")
	if got := p.js(`[getComputedStyle(frame).cursor, magnifyHint.checkVisibility()].join()`); got != `"crosshair,false"` {
		t.Errorf("while selecting the cursor and the hint are %s, want crosshair and hidden", got)
	}
	for _, tt := range []struct {
		name                   string
		fromX, fromY, toX, toY float64
	}{
		{"to the bottom right", 0.1, 0.2, 0.3, 0.5},
		{"to the top left", 0.3, 0.5, 0.1, 0.2},
		{"to the top right", 0.1, 0.5, 0.3, 0.2},
		{"to the bottom left", 0.3, 0.2, 0.1, 0.5},
	} {
		p.drag(tt.fromX, tt.fromY, tt.toX, tt.toY)
		p.wantDragged("after a drag "+tt.name, [4]float64{10, 20, 20, 30})
	}
	p.wantDraft("after the drags", profile.Region{X: 0.1, Y: 0.2, W: 0.2, H: 0.3})
	// Onto the controls beside the picture, it selects none of their text.
	wantNoSelection := func(when string) {
		t.Helper()
		if got := p.js(`getSelection().isCollapsed`); got != "true" {
			t.Errorf("%s the page has a selection: %s", when, p.js(`getSelection().type`))
		}
	}
	p.mouse("mousePressed", 0.3, 0.5)
	p.mouse("mouseMoved", 0.05, 0.5)
	p.mouse("mouseMoved", -0.2, 0.5)
	wantNoSelection("during a drag onto the controls")
	p.mouse("mouseReleased", -0.2, 0.5)
	wantNoSelection("after a drag onto the controls")
	p.wantDragged("after a drag onto the controls", [4]float64{0, 50, 30, 0})
	p.drag(0.1, 0.2, 0.3, 0.5)
	// The other buttons of the mouse don't drag.
	b := p.box("frame")
	for _, kind := range []string{"mousePressed", "mouseMoved", "mouseReleased"} {
		p.input("Input.dispatchMouseEvent", fmt.Sprintf(`{"type": %q, "x": %v, "y": %v, "button": "right", "buttons": 2, "clickCount": 1}`,
			kind, b.X+0.6*b.Width, b.Y+0.6*b.Height))
	}
	p.wantDragged("after a drag with the right button", [4]float64{10, 20, 20, 30})
	// The press took the focus from the fields.
	p.wantFocus("after the drags", "BODY")
	// A click alone changes nothing, and neither does the mouse with its button up.
	p.clickAt(0.5, 0.5)
	p.input("Input.dispatchMouseEvent", fmt.Sprintf(`{"type": "mouseMoved", "x": %v, "y": %v}`, b.X+0.7*b.Width, b.Y+0.7*b.Height))
	p.wantDragged("after a click and a move", [4]float64{10, 20, 20, 30})
	// A drag whose capture is lost without a release, as when the window loses
	// the mouse, draws no more.
	p.mouse("mousePressed", 0.1, 0.2)
	p.mouse("mouseMoved", 0.2, 0.3)
	p.js(`frame.releasePointerCapture(1)`)
	p.input("Input.dispatchMouseEvent", fmt.Sprintf(`{"type": "mouseMoved", "x": %v, "y": %v}`, b.X+0.7*b.Width, b.Y+0.7*b.Height))
	p.wantDragged("after a lost capture", [4]float64{10, 20, 10, 10})
	p.mouse("mouseReleased", 0.7, 0.7)
	p.wantRequests("after drags and a click")
	// Both edges are rounded, and the width is what lies between them.
	p.js(`fill({ x: 0.10049, y: 0.10049 }, { x: 0.20051, y: 0.20051 })`)
	p.wantFields("between two roundings", "10 10 10.1 10.1")

	// Past the right and bottom edges the region stops at them.
	p.drag(0.8, 0.85, 1.03, 1.05)
	p.wantDragged("after a drag past the edges", [4]float64{80, 85, 20, 15})
	if got := p.js(`[regionFields.x.valueAsNumber + regionFields.w.valueAsNumber, regionFields.y.valueAsNumber + regionFields.h.valueAsNumber].join()`); got != `"100,100"` {
		t.Errorf("after a drag past the edges the region ends at %s, want 100,100", got)
	}
	p.click("measure")
	p.waitProfileNote("after a measurement at the edges", measuredNote)

	// Magnified, a drag gives fractions of the whole frame. The middle is where
	// the first click was.
	p.pressLevel("5x")
	p.waitMagnified(cam.Fake, 5, 0.6, 0.6, "5x")
	p.drag(0.25, 0.25, 0.75, 0.75)
	p.wantDragged("after a drag at 5x", [4]float64{65, 65, 10, 10})
	p.requests()

	// After Cancel a click magnifies again.
	p.click("cancel-region")
	p.clickAt(0.25, 0.25)
	p.waitMagnified(cam.Fake, 5, 0.55, 0.55, "5x")
	p.pressLevel("1x")
	p.waitMagnified(cam.Fake, 1, 0, 0, "1x")
	// So does a click with no press, as a screen reader sends, after a click made while selecting.
	p.click("set-region")
	p.clickAt(0.5, 0.5)
	p.click("cancel-region")
	p.js("live.click()")
	p.waitMagnified(cam.Fake, 5, 0, 0, "5x")

	// A touch drags too. In a narrow window the page can scroll, but not then.
	p.pressLevel("1x")
	p.waitMagnified(cam.Fake, 1, 0, 0, "1x")
	p.click("set-region")
	p.resize(360, 800)
	p.js(`document.getElementById("frame").scrollIntoView()`)
	b = p.box("frame")
	touch := func(kind string, x, y float64) {
		p.input("Input.dispatchTouchEvent", fmt.Sprintf(`{"type": %q, "touchPoints": [{"x": %v, "y": %v}]}`, kind, b.X+x*b.Width, b.Y+y*b.Height))
	}
	touch("touchStart", 0.1, 0.2)
	for i := 1; i <= 4; i++ {
		f := float64(i) / 4
		touch("touchMove", 0.1+f*0.4, 0.2+f*0.4)
	}
	p.input("Input.dispatchTouchEvent", `{"type": "touchEnd", "touchPoints": []}`)
	p.wantDragged("after a touch", [4]float64{10, 20, 40, 40})
	p.wantNothingUncaught()
}

// wantQuestion checks whether the question about a small drag shows.
func (p *page) wantQuestion(when string, want bool) {
	p.t.Helper()
	if got := p.js(`regionQuestion.checkVisibility()`); got != fmt.Sprint(want) {
		p.t.Errorf("%s the question shows: %s, want %t", when, got, want)
	}
}

func TestSmallDrags(t *testing.T) {
	t.Parallel()
	p, _, _ := selectPage(t, nil)
	p.click("set-region")
	p.js(`document.getElementById("frame").scrollIntoView()`)
	b := p.box("frame")
	// at sends one event of the mouse with the left button down, this many
	// pixels from a whole pixel near the middle of the picture.
	midX, midY := math.Round(b.X+b.Width/2), math.Round(b.Y+b.Height/2)
	at := func(kind string, dx, dy float64) {
		p.input("Input.dispatchMouseEvent", fmt.Sprintf(`{"type": %q, "x": %v, "y": %v, "button": "left", "buttons": 1, "clickCount": 1}`,
			kind, midX+dx, midY+dy))
	}
	smallDrag := func(dx, dy float64) {
		at("mousePressed", 0, 0)
		at("mouseMoved", dx, dy)
		at("mouseReleased", dx, dy)
	}

	// Without a measurement a move of less than 5 pixels from the press is a click.
	smallDrag(3, 3)
	smallDrag(0, -4)
	p.wantFields("after moves of less than 5 pixels", "3 30 10 40")
	p.wantQuestion("after moves of less than 5 pixels", false)
	p.wantProfileNote("after moves of less than 5 pixels", "")
	// A move of 5 draws.
	smallDrag(5, 0)
	p.wantDragged("after a move of 5 pixels", [4]float64{(midX - b.X) / b.Width * 100, (midY - b.Y) / b.Height * 100, 5 / b.Width * 100, 0})
	p.wantQuestion("after a move of 5 pixels", false)
	// So does one of 4 each way, as the distance is straight from the press.
	smallDrag(4, 4)
	p.wantDragged("after a move of 4 each way", [4]float64{(midX - b.X) / b.Width * 100, (midY - b.Y) / b.Height * 100, 4 / b.Width * 100, 4 / b.Height * 100})
	// Once it draws it goes on, also back near the press.
	at("mousePressed", 0, 0)
	at("mouseMoved", 8, 0)
	at("mouseMoved", 2, 0)
	at("mouseReleased", 2, 0)
	p.wantDragged("after a drag back near the press", [4]float64{(midX - b.X) / b.Width * 100, (midY - b.Y) / b.Height * 100, 2 / b.Width * 100, 0})
	p.wantRequests("after the small moves")

	// With a measurement that passed a drag of less than 2% either way asks,
	// unless it is a click, and changes nothing yet.
	measure := func() {
		t.Helper()
		p.drag(0.1, 0.2, 0.3, 0.5)
		p.click("measure")
		p.waitProfileNote("after Measure", measuredNote)
	}
	measure()
	result := p.result()
	wantAsked := func(when string) {
		t.Helper()
		p.wantQuestion(when, true)
		p.wantFocus(when, "keep-region")
		p.wantDragged(when, [4]float64{10, 20, 20, 30})
		p.wantResult(when, result)
		p.wantProfileNote(when, measuredNote)
	}
	wantKept := func(when string) {
		t.Helper()
		p.wantQuestion(when, false)
		p.wantDragged(when, [4]float64{10, 20, 20, 30})
		p.wantResult(when, result)
		p.wantProfileNote(when, measuredNote)
	}
	smallDrag(3, 3)
	smallDrag(0, -4)
	wantKept("after moves of less than 5 pixels")
	smallDrag(5, 0)
	wantAsked("after a drag of 5 pixels")
	// Keep leaves the draft and its measurement.
	p.pressEnter()
	wantKept("after Keep")
	p.wantFocus("after Keep", "save-region")
	// So does Escape, and selecting goes on.
	smallDrag(6, 0)
	wantAsked("after a second small drag")
	p.press("Escape", 27)
	wantKept("after Escape")
	p.wantFocus("after Escape", "save-region")
	// A press that doesn't move closes the question and asks nothing.
	smallDrag(6, 0)
	wantAsked("before a press")
	smallDrag(0, 0)
	wantKept("after a press")
	// A drag that went further and came back near the press is no click.
	at("mousePressed", 0, 0)
	at("mouseMoved", 60, 0)
	at("mouseMoved", 3, 0)
	at("mouseReleased", 3, 0)
	wantAsked("after a drag out and back")
	p.press("Escape", 27)
	wantKept("after Escape on the drag out and back")

	// Replace draws what was dragged, here 10% wide and less than 2% high.
	p.drag(0.5, 0.5, 0.6, 0.51)
	wantAsked("after a drag under 2% high")
	p.click("replace-region")
	p.wantQuestion("after Replace", false)
	p.wantDragged("after Replace", [4]float64{50, 50, 10, 1})
	p.wantResult("after Replace", "hidden")
	p.wantProfileNote("after Replace", changedNote)
	p.wantFocus("after Replace", "measure")
	// While Measure is disabled, Replace puts the focus on the first field.
	measure()
	p.drag(0.5, 0.5, 0.6, 0.51)
	wantAsked("before a Replace while Measure is disabled")
	p.js(`measureButton.disabled = true`)
	p.click("replace-region")
	p.wantFocus("after a Replace while Measure is disabled", "region-x")
	p.js(`measureButton.disabled = false`)

	// The question goes with the measurement: on Measure and when selecting ends.
	measure()
	smallDrag(6, 0)
	wantAsked("before Measure")
	p.click("measure")
	p.wantQuestion("after Measure", false)
	p.waitProfileNote("after Measure", measuredNote)
	smallDrag(6, 0)
	wantAsked("before Cancel")
	p.click("cancel-region")
	p.click("set-region")
	p.wantQuestion("after Cancel", false)

	// The smallest drag that draws, in whole pixels by the page's own rounding,
	// and one pixel less either way, which asks.
	var least struct{ X, Y float64 }
	p.jsInto(&least, fmt.Sprintf(`(() => {
		const box = frame.getBoundingClientRect();
		const at = (dx, dy) => ({ x: (%v + dx - box.left) / box.width, y: (%v + dy - box.top) / box.height });
		let x = 1;
		let y = 1;
		while (inTenths(at(0, 0), at(x, 0)).w < 2) x++;
		while (inTenths(at(0, 0), at(0, y)).h < 2) y++;
		return { x, y };
	})()`, midX, midY))
	measure()
	smallDrag(least.X-1, least.Y)
	wantAsked("after a drag 1 pixel less than 2% wide")
	p.pressEnter()
	smallDrag(least.X, least.Y-1)
	wantAsked("after a drag 1 pixel less than 2% high")
	p.pressEnter()
	smallDrag(least.X, least.Y)
	p.wantQuestion("after a drag of 2%", false)
	p.wantDragged("after a drag of 2%", [4]float64{(midX - b.X) / b.Width * 100, (midY - b.Y) / b.Height * 100, 2, 2})
	p.wantResult("after a drag of 2%", "hidden")

	// A larger drag draws at once too, and asks nothing.
	measure()
	p.drag(0.5, 0.5, 0.53, 0.53)
	p.wantQuestion("after a drag of 3%", false)
	p.wantDragged("after a drag of 3%", [4]float64{50, 50, 3, 3})
	p.wantResult("after a drag of 3%", "hidden")
	p.wantProfileNote("after a drag of 3%", changedNote)
	p.wantNothingUncaught()
}

func TestEndSelecting(t *testing.T) {
	t.Parallel()
	p, ts, cam := selectPage(t, nil, withRegion("other", clean))
	saved := readText(t, ts.profileFile("side"))
	wantEnded := func(when string) {
		t.Helper()
		p.wantFields(when, "hidden")
		p.wantResult(when, "hidden")
		p.wantSaved(when, background)
		if got := p.js(`regionButton.checkVisibility()`); got != "true" {
			t.Errorf("%s the start button doesn't show", when)
		}
	}

	p.click("set-region")
	p.drag(0.1, 0.2, 0.3, 0.5)
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	p.wantFocus("after the drag", "BODY")
	p.press("Escape", 27)
	wantEnded("after Escape")
	p.wantFocus("after Escape", "set-region")

	// An Escape for something else ends nothing: on a dropdown, which it may
	// close, one that the page has used, and one during a composition.
	p.click("set-region")
	p.focusOn("iso")
	p.press("Escape", 27)
	p.focusOn("region-x")
	p.js(`regionFields.x.addEventListener("keydown", (event) => event.preventDefault(), { once: true })`)
	p.press("Escape", 27)
	p.js(`regionFields.x.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", bubbles: true, isComposing: true }))`)
	p.wantFields("after an Escape for something else", "3 30 10 40")
	// Keys sent to the window, as some tools do, throw nothing, and Escape ends selecting.
	p.js(`window.errors = 0; addEventListener("error", () => errors++)`)
	p.js(`dispatchEvent(new KeyboardEvent("keydown", { key: "a" }))`)
	p.js(`dispatchEvent(new KeyboardEvent("keydown", { key: "Escape" }))`)
	if got := p.js("errors"); got != "0" {
		t.Errorf("keys sent to the window threw %s errors", got)
	}
	wantEnded("after an Escape sent to the window")

	// Escape with the button down: the release doesn't magnify.
	p.click("set-region")
	p.mouse("mousePressed", 0.1, 0.2)
	p.mouse("mouseMoved", 0.2, 0.3)
	p.press("Escape", 27)
	p.mouse("mouseMoved", 0.4, 0.6)
	p.mouse("mouseReleased", 0.4, 0.6)
	wantEnded("after Escape with the button down")
	// Started again with the button still down, the old drag doesn't go on.
	p.click("set-region")
	p.mouse("mousePressed", 0.1, 0.2)
	p.press("Escape", 27)
	p.click("set-region")
	p.mouse("mouseMoved", 0.4, 0.6)
	p.mouse("mouseReleased", 0.4, 0.6)
	p.wantFields("after a start with the button down", "3 30 10 40")
	p.click("cancel-region")
	if zoom, _ := cam.Magnification(); zoom != 1 {
		t.Errorf("after Escape with the button down the camera magnifies %v times", zoom)
	}

	p.click("set-region")
	p.typeField("region-x", "50")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	p.focusOn("cancel-region")
	p.pressEnter()
	wantEnded("after Cancel")
	p.wantFocus("after Cancel", "set-region")
	// Starting again shows the profile's region and no result.
	p.click("set-region")
	p.wantFields("when started again", "3 30 10 40")
	p.wantResult("when started again", "hidden")

	p.drag(0.1, 0.2, 0.3, 0.5)
	p.chooseProfile("other")
	p.wantFields("after another profile", "hidden")
	p.wantOutline("after another profile", clean, camera.WholeFrame)
	p.chooseProfile("side")
	wantEnded("with side again")
	wantFile(t, ts.profileFile("side"), saved)

	p.click("set-region")
	p.click("delete-profile")
	p.click("delete")
	p.waitProfileNote("after Delete it", "Deleted the profile side")
	p.wantFields("after Delete it", "hidden")
	p.wantRequests("in the end",
		measureOf(`{"x":0.1,"y":0.2,"w":0.2,"h":0.3}`),
		measureOf(`{"x":0.5,"y":0.3,"w":0.1,"h":0.4}`),
		"DELETE /api/profiles/side")
	cam.wantPhotos(t, 2)

	// A delete on its way when Measure is pressed ends selecting, and the
	// measurement's answer shows nothing.
	p.chooseProfile("other")
	p.click("set-region")
	p.click("delete-profile")
	p.js(`holdNext("DELETE /api/profiles/other", [200, {}])`)
	p.click("delete")
	letGo := hold(t, cam)
	p.click("measure")
	cam.waitPhotos(t, 3)
	p.js("letGo()")
	p.waitProfileNote("after a delete during the measurement", "Deleted the profile other")
	letGo()
	waitFor(t, "the measurement", func() bool {
		return p.js(`requests.includes("POST /api/profiles/other/measurements answered")`) == "true"
	})
	p.wantProfileNote("after the measurement", "Deleted the profile other")
	if got := p.js(`[regionGroup.hidden, regionResult.hidden].join()`); got != `"true,true"` {
		t.Errorf("after the measurement the group and the result are hidden: %s, want true,true", got)
	}
	p.wantNothingUncaught()
}

func TestRegionFields(t *testing.T) {
	t.Parallel()
	byHand := withRegion("hand", profile.Region{X: 0.0125, Y: 0.07, W: 0.125, H: 0.2})
	atTheEdge := withRegion("edge", profile.Region{X: 0.8875, Y: 0.6875, W: 0.1125, H: 0.3125})
	p, ts, _ := selectPage(t, nil, byHand, atTheEdge)
	// The fields have one decimal.
	p.chooseProfile("hand")
	p.click("set-region")
	p.wantFields("with a region written by hand", "1.3 7 12.5 20")
	// Both edges are rounded, so a region at the frame's edge stays inside.
	p.chooseProfile("edge")
	p.click("set-region")
	p.wantFields("with a region at the edge", "88.8 68.8 11.2 31.2")
	// The line in the box says the same.
	p.wantRegionText("with a region at the edge", "Sampling region: left 88.8%, top 68.8%, width 11.2%, height 31.2% of the frame.")
	p.click("measure")
	p.waitProfileNote("with a region at the edge", measuredNote)
	p.chooseProfile("side")
	p.requests()
	p.click("set-region")
	p.typeField("region-x", "50")
	p.typeField("region-w", "12.5")
	p.wantDraft("after typing", profile.Region{X: 0.5, Y: 0.3, W: 0.125, H: 0.4})
	p.wantRegionText("after typing", backgroundText)

	p.typeField("region-h", "")
	p.wantNoOutline("with a field empty")
	p.click("measure")
	p.waitProfileNote("with a field empty", emptyNote)
	p.typeField("region-h", "0")
	p.wantNoOutline("with a height of 0")
	p.wantRequests("with a field empty")

	// A wheel turn over the focused field changes nothing.
	p.typeField("region-y", "30")
	b := p.box("region-y")
	p.input("Input.dispatchMouseEvent", fmt.Sprintf(`{"type": "mouseWheel", "x": %v, "y": %v, "deltaX": 0, "deltaY": -100}`, b.X+b.Width/2, b.Y+b.Height/2))
	p.wantFields("after a wheel turn", "50 30 12.5 0")

	// A file that breaks leaves the mode and the draft. The server refuses.
	p.typeField("region-h", "40")
	ts.writeProfileFile(t, "side", "{")
	p.passTime(time.Second)
	broken := "side.json: jsontext: unexpected EOF after offset 1"
	p.wantRegionText("with the file broken", "This profile can't be used: "+broken)
	p.wantFields("with the file broken", "50 30 12.5 40")
	p.wantDraft("with the file broken", profile.Region{X: 0.5, Y: 0.3, W: 0.125, H: 0.4})
	p.click("measure")
	p.waitProfileNote("with the file broken", "Not measured: "+broken)
	p.wantResult("with the file broken", "hidden")

	// The button starts nothing for a broken profile, and keeps the focus.
	p.click("cancel-region")
	p.focusOn("set-region")
	p.pressEnter()
	p.waitProfileNote("on a broken profile", "Not started: this profile can't be used: "+broken)
	p.wantFields("on a broken profile", "hidden")
	p.wantFocus("on a broken profile", "set-region")
	if err := os.Remove(ts.profileFile("side")); err != nil {
		t.Fatal(err)
	}
	p.passTime(time.Second)
	p.click("set-region")
	p.waitProfileNote("on a profile without its file", "Not started: this profile can't be used: its file is gone")
	p.wantFields("on a profile without its file", "hidden")

	p.chooseProfile("")
	if got := p.js(`regionButton.disabled`); got != "true" {
		t.Error("with None the start button is enabled")
	}
	p.wantNothingUncaught()
}

func TestMeasureAndSaveWithTheKeyboard(t *testing.T) {
	t.Parallel()
	p, ts, cam := selectPage(t, stepRight(0.5))
	before := readText(t, ts.profileFile("side"))
	p.focusOn("set-region")
	p.pressEnter()
	p.typeField("region-x", "15")
	p.press("Tab", 9)
	p.wantFocus("after a Tab in Left", "region-y")
	p.press("Tab", 9)
	p.press("Tab", 9)
	p.press("Tab", 9)
	p.wantFocus("after the fields", "measure")

	p.js(`holdNext("POST /api/profiles/side/measurements")`)
	p.pressEnter()
	p.waitProfileNote("during the measurement", "Measuring the background")
	cam.waitPhotos(t, 1)
	p.js("letGo()")
	p.waitProfileNote("after the measurement", measuredNote)
	p.wantFocus("after the measurement", "measure")
	p.wantResult("after the measurement", halfResult)
	// The values, the green's note, the warning and the line about the target,
	// which are empty.
	described := p.js(`saveButton.ariaDescribedByElements.map((e) => e.innerText).join()`)
	if want := fmt.Sprintf("%q", halfMeasured+",This photo's green is 0.2.,,"); described != want {
		t.Errorf("Save is described by %s, want %s", described, want)
	}
	wantFile(t, ts.profileFile("side"), before)

	// Enter in a field saves nothing.
	for _, id := range []string{"region-target", "use-green", "region-jpeg-level", "save-region"} {
		p.press("Tab", 9)
		p.wantFocus("after a Tab from Measure", id)
		if id != "save-region" && id != "use-green" {
			p.pressEnter()
		}
	}
	p.wantProfileNote("after Enter in the fields", measuredNote)
	wantFile(t, ts.profileFile("side"), before)
	p.pressEnter()
	p.waitProfileNote("after Save", halfSaved)
	p.wantFocus("after Save", "set-region")
	p.wantFields("after Save", "hidden")
	moved := rightOfBackground
	p.wantSaved("after Save", moved)
	p.wantRegionText("after Save", "Sampling region: left 15%, top 30%, width 10%, height 40% of the frame.")
	saved, err := ts.profiles.Load("side")
	if err != nil {
		t.Fatal(err)
	}
	want := sideProfile()
	want.SamplingRegion = moved
	want.Target = 0.2
	want.JPEGLevel = 0.4
	want.Reference = referenceOf(t, regionPhoto(stepRight(0.5)), moved)
	if saved != want {
		t.Errorf("the file has %+v, want %+v", saved, want)
	}
	p.wantRequests("in the end", measureOf(`{"x":0.15,"y":0.3,"w":0.1,"h":0.4}`), "PUT /api/profiles/side/region")
	p.wantNothingUncaught()
}

// A profile made on the page has no target. One Measure and one Save give it
// one, and it can take photos.
func TestSaveAProfileWithoutATarget(t *testing.T) {
	t.Parallel()
	bare := sideProfile()
	bare.Name = "bare"
	bare.SamplingRegion = profile.Region{}
	bare.Target = 0
	bare.JPEGLevel = 0
	p, ts, _ := selectPage(t, nil, bare)
	// The fields of side's region are left from before.
	p.click("set-region")
	p.click("cancel-region")
	p.chooseProfile("bare")
	p.wantTargetText("at the start", "No target yet. Measure a sampling region to set one.")
	p.click("set-region")
	p.wantFields("at the start", "   ")
	p.wantNoOutline("at the start")
	p.typeField("region-x", "2.5")
	p.typeField("region-y", "75")
	p.typeField("region-w", "10")
	p.typeField("region-h", "20")
	p.wantDraft("after typing", clean)
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	green := greenOf(t, regionPhoto(nil), clean).G
	target, jpegLevel := round4(green), round4(green*plainGain)
	p.wantResult("after Measure", "Measured: red 0.300, green 0.400, blue 0.350, even within 0.00 stop.\n"+
		"The target and the JPEG brightness are from this photo.\n"+saveWrites+
		fmt.Sprintf("\nTarget %v, JPEG %v\n[Save]", target, jpegLevel))
	p.click("save-region")
	p.waitProfileNote("after Save", fmt.Sprintf("Saved the sampling region of bare, with target %v and JPEG brightness %v.", target, jpegLevel))
	p.wantSaved("after Save", clean)
	p.wantTargetText("after Save", fmt.Sprintf("Target %v, JPEG brightness %v.", target, jpegLevel))
	saved, err := ts.profiles.Load("bare")
	if err != nil {
		t.Fatal(err)
	}
	if saved.SamplingRegion != clean || saved.Target != target || saved.JPEGLevel != jpegLevel || saved.Reference == (profile.RB{}) {
		t.Errorf("the file has %+v, want the region %+v, the target %v, the JPEG level %v and a reference", saved, clean, target, jpegLevel)
	}
	p.typeID("1")
	p.click("take-photo")
	p.waitPhotoNote("after a photo", ts.savedBoth("1-obverse")+"\nWith the profile bare the background was on target")
}

func TestMeasurementResult(t *testing.T) {
	t.Parallel()
	p, ts, _ := selectPage(t, stepRight(0.5))
	before := readText(t, ts.profileFile("side"))
	p.click("set-region")
	p.wantResult("before a measurement", "hidden")
	p.typeField("region-x", "15")
	measure := func(when string) {
		t.Helper()
		p.click("measure")
		p.waitProfileNote(when, measuredNote)
		p.wantResult(when, halfResult)
	}

	measure("after Measure")
	p.typeField("region-x", "15.1")
	p.waitProfileNote("after a change in a field", changedNote)
	p.wantResult("after a change in a field", "hidden")
	p.typeField("region-x", "15")
	measure("after Measure again")
	p.drag(0.15, 0.3, 0.25, 0.7)
	p.waitProfileNote("after a drag", changedNote)
	p.wantResult("after a drag", "hidden")

	// A press hides the result at once, also when the answer is a refusal.
	p.typeField("region-x", "15")
	p.typeField("region-y", "30")
	p.typeField("region-w", "10")
	p.typeField("region-h", "40")
	measure("before a refusal")
	p.js(`holdNext("POST /api/profiles/side/measurements", [200, { refused: "the region is clipped", region: { x: 0.15, y: 0.3, w: 0.1, h: 0.4 } }])`)
	p.click("measure")
	p.wantResult("while a measurement of the same draft runs", "hidden")
	p.js("letGo()")
	p.waitProfileNote("after a refusal of the same draft", "Not measured: the region is clipped")
	p.wantResult("after a refusal of the same draft", "hidden")
	p.typeField("region-x", "24")
	p.typeField("region-y", "40")
	p.typeField("region-h", "20")
	p.js(`holdNext("POST /api/profiles/side/measurements")`)
	p.click("measure")
	p.wantResult("while a measurement that is refused runs", "hidden")
	p.js("letGo()")
	waitFor(t, "the refusal", func() bool { return strings.HasPrefix(p.profileNote(), "Not measured: the region is not even") })
	p.wantResult("after a refusal", "hidden")
	p.wantFields("after a refusal", "24 40 10 20")
	for _, tt := range []struct{ fake, want string }{
		{`[500, { error: "the photo failed" }]`, "Not measured: the photo failed"},
		{`"throw"`, "coinbench stopped answering. Nothing was saved."},
	} {
		p.js(fmt.Sprintf(`holdNext("POST /api/profiles/side/measurements", %s)`, tt.fake))
		p.click("measure")
		p.js("letGo()")
		p.waitProfileNote("after a failure", tt.want)
		p.wantResult("after a failure", "hidden")
	}

	// A photo leaves the result, and Save then saves.
	p.typeField("region-x", "15")
	p.typeField("region-y", "30")
	p.typeField("region-h", "40")
	measure("before a photo")
	p.typeID("1")
	p.click("take-photo")
	waitFor(t, "the photo", func() bool { return strings.HasPrefix(p.photoNote(), "Saved") })
	p.wantResult("after a photo", halfResult)
	wantFile(t, ts.profileFile("side"), before)
	p.click("save-region")
	p.waitProfileNote("after Save", halfSaved)

	// The settings that differ and AF, each only when the answer has them.
	p.click("set-region")
	p.nudge("Shutter darker")
	p.click("measure")
	p.waitProfileNote("with another shutter", measuredNote)
	// The profile has a target, so the box starts unticked.
	p.wantResult("with another shutter", measuredLine(0.15, 0.2, 0.175)+"\n"+ownNumbers+"\n"+
		saveWrites+"\nTarget 0.2, JPEG 0.4\n[ ] settings\n[Save]")
	p.wantGreenNote("with another shutter", "This photo's green is 0.2. Taken with shutter 1/45, but side uses 1/30.")
	p.js(`holdNext("POST /api/profiles/side/measurements", [200, {
		measurement: "M", region: { x: 0.15, y: 0.3, w: 0.1, h: 0.4 }, red: 0.1, green: 0.2, blue: 0.3, uneven: 0.05, af: true,
		target: 0.2, jpegLevel: 0.4,
	}])`)
	p.click("measure")
	p.js("letGo()")
	p.waitProfileNote("on AF", measuredNote)
	p.wantResult("on AF", "Measured: red 0.100, green 0.200, blue 0.300, even within 0.05 stop.\n"+ownNumbers+"\n"+
		"Warning: the lens is on AF, so the camera may have refocused. Set it to MF.\n"+saveWrites+"\nTarget 0.2, JPEG 0.4\n[Save]")
	p.wantGreenNote("on AF", "This photo's green is 0.2.")
	if got := p.js(`regionValues.querySelector(".warning").textContent`); !strings.Contains(got, "AF") {
		t.Errorf("the line in bold is %s, want the one about AF", got)
	}

	// A profile with a JPEG level and no target: only the JPEG level is
	// carried over, and the target is the photo's.
	p.js(`holdNext("POST /api/profiles/side/measurements", [200, {
		measurement: "M", region: { x: 0.15, y: 0.3, w: 0.1, h: 0.4 }, red: 0.1, green: 0.2, blue: 0.3, uneven: 0.05,
		carryOver: { stops: 1.5, oldTarget: 0, target: 0, oldJPEGLevel: 0.2, jpegLevel: 0.5657 },
		target: 0.2, jpegLevel: 0.5657, fromPhoto: ["target"],
	}])`)
	p.click("measure")
	p.js("letGo()")
	p.waitProfileNote("with one number carried over", measuredNote)
	p.wantResult("with one number carried over", "Measured: red 0.100, green 0.200, blue 0.300, even within 0.05 stop.\n"+
		"The new place is 1.50 stops brighter than the old one. Carried over: the JPEG brightness from 0.2 to 0.5657, "+
		"so photos stay as bright as before.\nThe target is from this photo.\n"+saveWrites+"\nTarget 0.2, JPEG 0.5657\n[Save]")
	// The other one alone.
	p.js(`holdNext("POST /api/profiles/side/measurements", [200, {
		measurement: "M", region: { x: 0.15, y: 0.3, w: 0.1, h: 0.4 }, red: 0.1, green: 0.2, blue: 0.3, uneven: 0.05,
		target: 0.2, jpegLevel: 0.324, fromPhoto: ["jpegLevel"],
		differs: [{ setting: "shutter", camera: "1/45", profile: "1/30" }], canSaveSettings: true,
	}])`)
	p.click("measure")
	p.js("letGo()")
	p.waitProfileNote("with the JPEG level from the photo", measuredNote)
	// The profile has a target, so the box starts unticked.
	p.wantResult("with the JPEG level from the photo", "Measured: red 0.100, green 0.200, blue 0.300, even within 0.05 stop.\n"+
		"The JPEG brightness is from this photo.\n"+saveWrites+"\nTarget 0.2, JPEG 0.324\n[ ] settings\n[Save]")
	p.wantNothingUncaught()
}

func TestCancelSavesNothing(t *testing.T) {
	t.Parallel()
	p, ts, _ := selectPage(t, stepRight(0.5))
	before := readText(t, ts.profileFile("side"))
	for _, end := range []func(){
		func() { p.click("cancel-region") },
		func() { p.press("Escape", 27) },
	} {
		p.click("set-region")
		p.typeField("region-x", "15")
		p.click("measure")
		p.waitProfileNote("after Measure", measuredNote)
		end()
		p.wantFields("after the end", "hidden")
		p.click("set-region")
		p.wantResult("when started again", "hidden")
		p.click("cancel-region")
	}
	p.wantRequests("in the end", measureOf(`{"x":0.15,"y":0.3,"w":0.1,"h":0.4}`), measureOf(`{"x":0.15,"y":0.3,"w":0.1,"h":0.4}`))
	wantFile(t, ts.profileFile("side"), before)
}

func TestSaveRefused(t *testing.T) {
	t.Parallel()
	p, ts, _ := selectPage(t, stepRight(0.5))
	p.click("set-region")
	p.typeField("region-x", "15")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)

	// An edit by hand after the measurement.
	edited := sideProfile()
	edited.Tolerance = 0.3
	ts.saveProfile(t, edited)
	after := readText(t, ts.profileFile("side"))
	p.typeField("region-target", "0.3")
	p.focusOn("save-region")
	p.pressEnter()
	p.waitProfileNote("after an edit", "Not saved: the profile's file has changed since the measurement. Measure again")
	p.wantTargetText("after an edit", "Target 0.4, JPEG brightness 0.8.")
	p.wantResult("after an edit", "hidden")
	p.wantFocus("after an edit", "measure")
	p.wantFields("after an edit", "15 30 10 40")
	wantFile(t, ts.profileFile("side"), after)

	// Another page measures after this one.
	p.click("measure")
	p.waitProfileNote("after Measure again", measuredNote)
	other := ts.measure(t, "side", rightOfBackground).mustPass(t)
	p.click("save-region")
	p.waitProfileNote("after another page's measurement", "Not saved: this measurement is not the newest one any more, or coinbench was started again. Measure again")
	p.wantResult("after another page's measurement", "hidden")
	wantFile(t, ts.profileFile("side"), after)
	if saved := ts.wantRegionSaved(t, "side", other); saved.SamplingRegion != rightOfBackground {
		t.Errorf("the other page's save has the region %+v, want %+v", saved.SamplingRegion, rightOfBackground)
	}

	// No answer: the line in the box says what the profile has.
	p.click("measure")
	p.waitProfileNote("after Measure on the saved region", measuredNote)
	p.js(`holdNext("PUT /api/profiles/side/region", "throw")`)
	p.click("save-region")
	p.js("letGo()")
	p.waitProfileNote("with no answer", "coinbench stopped answering. The line in the box says what the profile has.")
	p.wantNothingUncaught()
}

func TestSaveOnceAndInOrder(t *testing.T) {
	t.Parallel()
	p, ts, cam := selectPage(t, stepRight(0.5), withRegion("other", clean))
	before := readText(t, ts.profileFile("side"))
	p.click("set-region")
	p.typeField("region-x", "15")
	p.focusOn("measure")
	letGo := hold(t, cam)
	p.enterKey("keyDown", false)
	cam.waitPhotos(t, 1)
	p.enterKey("keyDown", true)
	letGo()
	p.waitProfileNote("after the measurement", measuredNote)
	p.wantFocus("after the measurement", "measure")
	p.enterKey("keyDown", true)
	p.enterKey("keyUp", false)
	cam.wantPhotos(t, 1)
	p.wantProfileNote("after a held Enter on Measure", measuredNote)
	wantFile(t, ts.profileFile("side"), before)

	p.focusOn("save-region")
	p.enterKey("keyDown", false)
	p.waitProfileNote("after Save", halfSaved)
	p.wantFocus("after Save", "set-region")
	p.enterKey("keyDown", true)
	p.enterKey("keyUp", false)
	p.wantFields("after a held Enter on Save", "hidden")
	p.wantRequests("after held keys", measureOf(`{"x":0.15,"y":0.3,"w":0.1,"h":0.4}`), "PUT /api/profiles/side/region")

	// Two fast presses, with the answer held.
	p.click("set-region")
	p.typeField("region-x", "3")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	p.js(`holdNext("PUT /api/profiles/side/region")`)
	p.click("save-region")
	p.click("save-region")
	p.js("letGo()")
	waitFor(t, "the save", func() bool { return strings.HasPrefix(p.profileNote(), "Saved") })
	p.wantRequests("after two presses", measureOf(`{"x":0.03,"y":0.3,"w":0.1,"h":0.4}`), "PUT /api/profiles/side/region")

	// Another profile chosen while the answer is held.
	p.click("set-region")
	p.typeField("region-x", "15")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	p.js(`holdNext("PUT /api/profiles/side/region")`)
	p.click("save-region")
	p.focusOn("profile")
	p.chooseProfile("other")
	p.js("letGo()")
	p.waitProfileNote("after a save with another profile chosen", halfSaved)
	p.wantProfile("after a save with another profile chosen", "other")
	p.wantFocus("after a save with another profile chosen", "profile")
	p.wantSaved("with other chosen", clean)
	p.chooseProfile("side")
	p.wantSaved("with side chosen again", rightOfBackground)

	// A list asked for before the answer to Save comes after it. It has the old region.
	p.click("set-region")
	p.typeField("region-x", "3")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	p.js(`holdNext("GET /api/profiles")`)
	p.startTime(time.Second)
	waitFor(t, "the list", func() bool { return p.js(`requests.includes("GET /api/profiles")`) == "true" })
	p.click("save-region")
	p.waitProfileNote("after Save", "Saved the sampling region of side, with target 0.4 and JPEG brightness 0.8.")
	p.js("letGo()")
	waitFor(t, "the list's answer", func() bool { return p.js(`requests.includes("GET /api/profiles answered")`) == "true" })
	p.wantSaved("after a list from before Save", background)
	p.wantNothingUncaught()
}

// wantProfileNote checks the note below the box now.
func (p *page) wantProfileNote(when, want string) {
	p.t.Helper()
	if got := p.profileNote(); got != want {
		p.t.Errorf("%s the note says %q, want %q", when, got, want)
	}
}

func TestControlsDuringAMeasurement(t *testing.T) {
	t.Parallel()
	p, ts, cam := selectPage(t, nil)
	// What disabled() leaves out.
	regionDisabled := func() string {
		t.Helper()
		return unquote(t, p.js(`["create", "region-x", "measure", "cancel-region", "profile", "delete-profile", "make-jpeg"]
			.filter((id) => document.getElementById(id).matches(":disabled")).join(" ")`))
	}
	p.click("set-region")

	// This page's photo and JPEG: the draft can change, but nothing is measured.
	letGo := hold(t, cam)
	p.typeID("1")
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	if got, want := regionDisabled(), "create measure make-jpeg"; got != want {
		t.Errorf("during this page's photo %q are disabled, want %q", got, want)
	}
	letGo()
	waitFor(t, "the photo", func() bool { return strings.HasPrefix(p.photoNote(), "Saved") })
	saved := p.photoNote()
	p.pick("saved-photo", "1-obverse.dng")
	p.pick("jpeg-profile", "side")
	p.js(`holdNext("POST /api/jpegs", [500, { error: "the disk is full" }])`)
	p.click("make-jpeg")
	if got, want := regionDisabled(), "create measure make-jpeg"; got != want {
		t.Errorf("during this page's JPEG %q are disabled, want %q", got, want)
	}
	p.js("letGo()")
	p.waitSavedNote("after the JPEG", "Not made: the disk is full")

	p.click("delete-profile")
	p.wantDeleteQuestion("before Measure", askDeleteSide)
	// A drag that goes on when Measure is pressed.
	p.mouse("mousePressed", 0.4, 0.4)
	letGo = hold(t, cam)
	p.click("measure")
	cam.waitPhotos(t, 2)
	p.wantDeleteQuestion("during the measurement", "")
	p.wantDisabled("during the measurement", allDisabled)
	if got, want := regionDisabled(), "create region-x measure cancel-region profile delete-profile make-jpeg"; got != want {
		t.Errorf("during the measurement %q are disabled, want %q", got, want)
	}
	p.mouse("mouseMoved", 0.6, 0.6)
	p.press("Escape", 27)
	p.wantFields("after Escape and a move during the measurement", "3 30 10 40")
	// The status names this page's own measurement.
	p.passTime(time.Second)
	p.wantPhotoNote("during the measurement", saved)
	letGo()
	p.waitProfileNote("after the measurement", measuredNote)
	p.wantDisabled("after the measurement", "")
	if got := regionDisabled(); got != "" {
		t.Errorf("after the measurement %q are disabled", got)
	}
	evenResult := measuredLine(0.3, 0.4, 0.35) + "\n" + ownNumbers + "\n" + saveWrites + "\nTarget 0.4, JPEG 0.8\n[Save]"
	// It draws nothing after the answer either.
	p.mouse("mouseMoved", 0.7, 0.7)
	p.mouse("mouseReleased", 0.7, 0.7)
	p.wantFields("after a drag from before the measurement", "3 30 10 40")
	p.wantResult("after a drag from before the measurement", evenResult)

	// A drag during the measurement, and a press that is held until after it.
	letGo = hold(t, cam)
	p.click("measure")
	cam.waitPhotos(t, 3)
	p.drag(0.5, 0.5, 0.7, 0.7)
	p.mouse("mousePressed", 0.4, 0.4)
	letGo()
	p.waitProfileNote("after the second measurement", measuredNote)
	p.mouse("mouseMoved", 0.6, 0.6)
	p.mouse("mouseReleased", 0.6, 0.6)
	p.wantFields("after a press during the measurement", "3 30 10 40")
	p.wantResult("after a press during the measurement", evenResult)

	// Another page's photo.
	letGo = hold(t, cam)
	answer := ts.captureLater(captureOf("2", "obverse", false))
	cam.waitPhotos(t, 4)
	p.passTime(time.Second)
	p.wantPhotoNote("during another page's photo", "A photo is being taken")
	if got, want := regionDisabled(), "create measure make-jpeg"; got != want {
		t.Errorf("during another page's photo %q are disabled, want %q", got, want)
	}
	p.wantResult("during another page's photo", evenResult)
	letGo()
	wantCode(t, answer, http.StatusCreated)
	p.passTime(time.Second)

	// A change that waits is sent first, and a refused one stops the measurement.
	p.requests()
	p.nudge("Shutter darker")
	p.click("measure")
	p.waitProfileNote("after a change", measuredNote)
	p.wantRequests("after a change", "PUT /api/settings", measureOf(`{"x":0.03,"y":0.3,"w":0.1,"h":0.4}`))
	cam.set(func() { cam.refuse = errors.New("the camera said no") })
	p.nudge("Shutter darker")
	p.click("measure")
	p.waitProfileNote("after a refused change", "Not measured: the exposure could not be changed")
	p.wantRequests("after a refused change", "PUT /api/settings")
	cam.wantPhotos(t, 5)
}

// measuredLine is the first line of the result for an even region.
func measuredLine(red, green, blue float64) string {
	return fmt.Sprintf("Measured: red %.3f, green %.3f, blue %.3f, even within 0.00 stop.", red, green, blue)
}

func TestDrawOnlyAt8xOrLess(t *testing.T) {
	t.Parallel()
	p, _, _ := selectPage(t, nil)
	p.click("set-region")
	// magnify presses a level and waits until the page shows it.
	magnify := func(label string, zoom float64, enlarged bool) {
		t.Helper()
		p.pressLevel(label)
		want := fmt.Sprintf("[%v,%v]", zoom, enlarged)
		deadline := time.Now().Add(5 * time.Second)
		for p.js(`JSON.stringify([view.zoom, enlarged])`) != fmt.Sprintf("%q", want) {
			if time.Now().After(deadline) {
				t.Fatalf("after %s the page shows %s, want %s", label, p.js(`JSON.stringify([view.zoom, enlarged])`), want)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	const zoomOut = "Zoom out to 5x or less to draw a region, or type the numbers."
	wantZoomNote := func(when, want string) {
		t.Helper()
		if got := unquote(t, p.js(`zoomNote.textContent`)); got != want {
			t.Errorf("%s the zoom note says %q, want %q", when, got, want)
		}
	}
	// zoomWrites counts the writes to the zoom note. watchZoomNote counts from now on.
	p.js(`window.zoomWrites = 0;
		new MutationObserver(() => window.zoomWrites++).observe(zoomNote, { childList: true, characterData: true, subtree: true })`)
	watchZoomNote := func() {
		t.Helper()
		p.js(`window.zoomWrites = 0`)
	}

	// The test camera magnifies up to 5 times, and the page enlarges that to 10.
	// While selecting, the note shows without a drag.
	magnify("10x", 5, true)
	wantZoomNote("after 10x while selecting", zoomOut)
	// A press says it again, for a screen reader.
	watchZoomNote()
	p.drag(0.2, 0.2, 0.8, 0.8)
	p.wantFields("after a drag at 10x", "3 30 10 40")
	wantZoomNote("after a drag at 10x", zoomOut)
	if got := p.js(`window.zoomWrites`); got == "0" {
		t.Errorf("a press at 10x didn't write the zoom note again")
	}
	// Typing still works.
	p.js(`regionFields.x.value = "4"; regionFields.x.dispatchEvent(new Event("input", { bubbles: true }))`)
	p.wantFields("after typing at 10x", "4 30 10 40")

	// The view is read every second, but the note is written once, and the
	// line below the profile box keeps its own note.
	p.click("measure")
	p.waitProfileNote("after Measure at 10x", measuredNote)
	watchZoomNote()
	p.requests()
	p.passTime(time.Second)
	p.passTime(time.Second)
	if got := p.requests(); !strings.Contains(got, "GET /api/magnification answered") {
		t.Fatalf("in 2 seconds at 10x the page didn't read the view: %s", got)
	}
	if got := p.js(`window.zoomWrites`); got != "0" {
		t.Errorf("at 10x the zoom note was written %s times in 2 seconds, want 0", got)
	}
	p.wantProfileNote("2 seconds after Measure at 10x", measuredNote)
	wantZoomNote("2 seconds after Measure at 10x", zoomOut)
	// A press says to zoom out on its own line.
	p.drag(0.2, 0.2, 0.8, 0.8)
	p.wantProfileNote("after a drag at 10x after Measure", measuredNote)

	magnify("5x", 5, false)
	wantZoomNote("at 5x", "")
	p.drag(0.2, 0.2, 0.8, 0.8)
	if got := p.js(`regionFields.x.value`); got == `"4"` {
		t.Errorf("after a drag at 5x the fields are unchanged")
	}

	magnify("10x", 5, true)
	p.click("cancel-region")
	wantZoomNote("after Cancel at 10x", "")
	// Without selecting, 10x says nothing, also after the next read of the view.
	p.passTime(time.Second)
	wantZoomNote("at 10x without selecting", "")

	// Starting at 10x says it at once.
	p.click("set-region")
	wantZoomNote("after Set sampling region at 10x", zoomOut)
	magnify("1x", 1, false)
	wantZoomNote("after 1x", "")

	// A picture that stops shows at 5x again, which can be drawn on. Last, as
	// the camera starts live view again at 1x.
	magnify("10x", 5, true)
	wantZoomNote("at 10x again", zoomOut)
	p.js(`live.dispatchEvent(new Event("error"))`)
	wantZoomNote("after the picture stopped", "")
}

// The target and the JPEG brightness on the page.

const highTarget = "Warning: the target is less than one stop below clipping. Bright parts of a coin can clip. " +
	"A faster shutter and a new measurement leave more room."

// wantTargetText checks the line about the target, "hidden" while it is.
func (p *page) wantTargetText(when, want string) {
	p.t.Helper()
	got := unquote(p.t, p.js(`targetText.checkVisibility() ? targetText.textContent : "hidden"`))
	if got != want {
		p.t.Errorf("%s the target's line says %q, want %q", when, got, want)
	}
}

// wantGreenNote checks the text beside "Use this photo's green".
func (p *page) wantGreenNote(when, want string) {
	p.t.Helper()
	if got := unquote(p.t, p.js(`greenNote.textContent`)); got != want {
		p.t.Errorf("%s the green's note says %q, want %q", when, got, want)
	}
}

// wantWarning checks the warning line below the fields.
func (p *page) wantWarning(when, want string) {
	p.t.Helper()
	if got := unquote(p.t, p.js(`targetWarning.textContent`)); got != want {
		p.t.Errorf("%s the warning says %q, want %q", when, got, want)
	}
}

func TestSaveTypedNumbers(t *testing.T) {
	t.Parallel()
	p, ts, _ := selectPage(t, stepRight(0.5))
	own := measuredLine(0.3, 0.4, 0.35) + "\n" + ownNumbers + "\n" + saveWrites
	p.click("set-region")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	p.wantResult("after Measure", own+"\nTarget 0.4, JPEG 0.8\n[Save]")
	p.wantGreenNote("after Measure", "This photo's green is 0.4.")

	// Typing a number keeps the measurement.
	p.typeField("region-target", "0.35")
	p.typeField("region-jpeg-level", "0.7")
	p.wantResult("after typing", own+"\nTarget 0.35, JPEG 0.7\n[Save]")
	p.wantProfileNote("after typing", measuredNote)
	// A change of the rectangle drops it with the typed numbers.
	p.typeField("region-x", "4")
	p.waitProfileNote("after a change of the rectangle", changedNote)
	p.wantResult("after a change of the rectangle", "hidden")
	p.typeField("region-x", "3")
	p.click("measure")
	p.waitProfileNote("after Measure again", measuredNote)
	p.wantResult("after Measure again", own+"\nTarget 0.4, JPEG 0.8\n[Save]")

	p.typeField("region-target", "0.35")
	p.typeField("region-jpeg-level", "0.7")
	p.click("save-region")
	p.waitProfileNote("after Save", "Saved the sampling region of side, with target 0.35 and JPEG brightness 0.7.")
	p.wantTargetText("after Save", "Target 0.35, JPEG brightness 0.7.")
	saved, err := ts.profiles.Load("side")
	if err != nil {
		t.Fatal(err)
	}
	want := sideProfile()
	want.Target = 0.35
	want.JPEGLevel = 0.7
	want.Reference = referenceOf(t, regionPhoto(stepRight(0.5)), background)
	if saved != want {
		t.Errorf("the file has %+v, want %+v", saved, want)
	}
	p.wantNothingUncaught()
}

// The browser checks the fields, and Save sends nothing while one is wrong.
func TestSaveChecksTheNumbers(t *testing.T) {
	t.Parallel()
	p, ts, _ := selectPage(t, nil)
	p.click("set-region")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	before := readText(t, ts.profileFile("side"))
	// Both are named and described by the hint, and the target by the warning.
	if got := p.js(`[targetField, jpegLevelField].map((field) => field.labels[0].textContent + ": " + field.ariaDescribedByElements.map((e) => e.id).join(" ")).join()`); got != `"Target: region-numbers-hint target-warning,Background brightness in the JPEG: region-numbers-hint"` {
		t.Errorf("the fields' names and descriptions are %s", got)
	}
	p.requests()
	for _, tt := range []struct {
		id, label, text string
	}{
		{"region-target", "Target", ""},
		{"region-target", "Target", "0"},
		{"region-target", "Target", "-1"},
		{"region-target", "Target", "1"},
		{"region-target", "Target", "2"},
		{"region-jpeg-level", "Background brightness in the JPEG", ""},
		{"region-jpeg-level", "Background brightness in the JPEG", "0"},
		{"region-jpeg-level", "Background brightness in the JPEG", "1.5"},
	} {
		when := fmt.Sprintf("with %q in %s", tt.text, tt.id)
		p.typeField("region-target", "0.4")
		p.typeField("region-jpeg-level", "0.8")
		p.typeField(tt.id, tt.text)
		p.click("save-region")
		message := unquote(t, p.js(fmt.Sprintf(`document.getElementById(%q).validationMessage`, tt.id)))
		if message == "" {
			t.Errorf("%s the field has no validationMessage", when)
		}
		p.wantProfileNote(when, "Not saved: "+tt.label+": "+message)
		p.wantFocus(when, tt.id)
		p.wantRequests(when)
		if got := p.js(`saveButton.checkVisibility()`); got != "true" {
			t.Errorf("%s Save is gone", when)
		}
	}
	// With both wrong, the first is named.
	p.typeField("region-target", "0")
	p.typeField("region-jpeg-level", "0")
	p.click("save-region")
	p.wantFocus("with both wrong", "region-target")
	if got := p.profileNote(); !strings.HasPrefix(got, "Not saved: Target: ") {
		t.Errorf("with both wrong the note says %q, want the target's reason", got)
	}
	p.wantRequests("with both wrong")
	wantFile(t, ts.profileFile("side"), before)

	// The edges pass.
	for _, numbers := range [][2]string{
		{"0.0001", "0.8"},
		{"0.9999", "0.8"},
		{"0.4", "0.0001"},
		{"0.4", "1"},
	} {
		if p.js(`selecting`) == "false" {
			p.click("set-region")
		}
		p.click("measure")
		// After 0.9999 it warns too.
		waitFor(t, "the measurement", func() bool { return strings.HasPrefix(p.profileNote(), measuredNote) })
		p.typeField("region-target", numbers[0])
		p.typeField("region-jpeg-level", numbers[1])
		p.click("save-region")
		waitFor(t, "the save of "+numbers[0]+" "+numbers[1], func() bool { return strings.HasPrefix(p.profileNote(), "Saved") })
		saved, err := ts.profiles.Load("side")
		if err != nil {
			t.Fatal(err)
		}
		if got := fmt.Sprint(saved.Target, " ", saved.JPEGLevel); got != numbers[0]+" "+numbers[1] {
			t.Errorf("the file has %s, want %v", got, numbers)
		}
	}
	p.wantNothingUncaught()
}

// The page never refuses a number of the profile's own.
func TestSaveASmallTarget(t *testing.T) {
	t.Parallel()
	small := sideProfile()
	small.Name = "small"
	small.Target = 0.0005
	p, ts, _ := selectPage(t, nil, small)
	p.chooseProfile("small")
	p.wantTargetText("at the start", "Target 0.0005, JPEG brightness 0.8.")
	p.click("set-region")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	p.click("save-region")
	p.waitProfileNote("after Save", "Saved the sampling region of small, with target 0.0005 and JPEG brightness 0.8.")
	if saved, err := ts.profiles.Load("small"); err != nil || saved.Target != 0.0005 {
		t.Errorf("the file has %+v, %v, want the target 0.0005", saved, err)
	}
}

// The arrow keys and the field's own arrows would step a number by 1, to the
// edge of its range, and Save would write that.
func TestArrowsKeepTheNumbers(t *testing.T) {
	t.Parallel()
	p, _, _ := selectPage(t, nil)
	p.click("set-region")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	for _, id := range []string{"region-target", "region-jpeg-level"} {
		wantValue := func(when, want string) {
			t.Helper()
			if got := unquote(t, p.js(fmt.Sprintf(`document.getElementById(%q).value`, id))); got != want {
				t.Errorf("%s %s holds %s, want %s", when, id, got, want)
			}
		}
		p.typeField(id, "0.4")
		p.press("ArrowDown", 40)
		wantValue("after Arrow Down", "0.4")
		// Below the range, so that a step up stays in it.
		p.typeField(id, "-5")
		p.press("ArrowUp", 38)
		wantValue("after Arrow Up", "-5")
		// Chrome draws its arrows at the right end of the field, the lower one
		// below the middle.
		p.typeField(id, "0.4")
		b := p.box(id)
		at := fmt.Sprintf(`"x": %v, "y": %v, "button": "left", "clickCount": 1`, b.X+b.Width-6, b.Y+b.Height*0.75)
		for _, kind := range []string{"mouseMoved", "mousePressed", "mouseReleased"} {
			p.input("Input.dispatchMouseEvent", fmt.Sprintf(`{"type": %q, %s}`, kind, at))
		}
		wantValue("after a click on the lower arrow", "0.4")
	}
	p.wantNothingUncaught()
}

func TestTargetWarning(t *testing.T) {
	t.Parallel()
	bare := sideProfile()
	bare.Name = "bare"
	bare.Target = 0
	bare.JPEGLevel = 0
	p, ts, cam := selectPage(t, nil, bare)
	p.chooseProfile("bare")
	p.click("set-region")
	p.click("measure")
	// 0.4 from the photo.
	p.waitProfileNote("after Measure", measuredNote)
	p.wantWarning("after Measure", "")
	for _, tt := range []struct{ text, want string }{
		{"0.5", ""},
		{"0.51", highTarget},
		{"0.4", ""},
	} {
		p.typeField("region-target", tt.text)
		p.wantWarning("with "+tt.text, tt.want)
	}
	if got := p.js(`[targetWarning.role, getComputedStyle(targetWarning).fontWeight].join()`); got != `"status,700"` {
		t.Errorf("the warning's role and weight are %s, want status and bold", got)
	}
	// Written once, so a screen reader reads it once.
	p.js(`window.warnings = 0;
		new MutationObserver((records) => { warnings += records.length; }).observe(targetWarning, { childList: true, characterData: true, subtree: true })`)
	for _, text := range []string{"0.6", "0.61", "0.62"} {
		p.typeField("region-target", text)
	}
	if got := p.js(`warnings`); got != "1" {
		t.Errorf("from 0.4 to 0.62 the warning was written %s times, want 1", got)
	}

	// A bright background fills in a target above 0.5.
	bright := regionPhoto(nil)
	bright.Background = [3]float64{0.5, 0.6, 0.55}
	cam.setPhoto(func() { cam.data = bright.DNG() })
	p.click("measure")
	p.waitProfileNote("after a bright Measure", measuredNote+" "+highTarget)
	p.wantWarning("after a bright Measure", highTarget)
	green := greenOf(t, bright, background).G
	target, jpegLevel := round4(green), round4(green*plainGain)
	if !(target > 0.5) {
		t.Fatalf("the target %v is too low for this test", target)
	}
	p.click("save-region")
	p.waitProfileNote("after Save", fmt.Sprintf("Saved the sampling region of bare, with target %v and JPEG brightness %v. %s", target, jpegLevel, highTarget))
	// It never refuses a save.
	if saved, err := ts.profiles.Load("bare"); err != nil || saved.Target != target {
		t.Errorf("the file has %+v, %v, want the target %v", saved, err, target)
	}
	p.wantWarning("after Save", "")
	p.wantNothingUncaught()
}

// The button puts the photo's green in the field, and its line says when the
// photo had other settings than the profile.
func TestUseThisPhotosGreen(t *testing.T) {
	t.Parallel()
	p, ts, cam := selectPage(t, nil)
	bright := regionPhoto(nil)
	bright.Background = [3]float64{0.5, 0.6, 0.55}
	cam.setPhoto(func() { cam.data = bright.DNG() })
	green := round4(greenOf(t, bright, background).G)
	p.click("set-region")
	p.nudge("Shutter darker")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	// The profile's own target, and the box unticked, since it has one.
	p.wantGreenNote("after Measure", fmt.Sprintf("This photo's green is %v. Taken with shutter 1/45, but side uses 1/30.", green))
	if got := p.result(); !strings.HasSuffix(got, "\nTarget 0.4, JPEG 0.8\n[ ] settings\n[Save]") {
		t.Errorf("after Measure the result is %q, want the profile's numbers and the box unticked", got)
	}
	p.wantWarning("after Measure", "")
	// The box and Save say which settings the photo had.
	for _, id := range []string{"save-settings", "save-region"} {
		described := unquote(t, p.js(fmt.Sprintf(`document.getElementById(%q).ariaDescribedByElements.map((e) => e.innerText).join()`, id)))
		if !strings.Contains(described, "Taken with shutter 1/45, but side uses 1/30.") {
			t.Errorf("%s is described by %q, want the shutter that differs", id, described)
		}
	}
	p.click("use-green")
	if got := unquote(t, p.js(`targetField.value`)); got != fmt.Sprint(green) {
		t.Errorf("after the button the target is %s, want %v", got, green)
	}
	p.wantFocus("after the button", "region-target")
	p.wantWarning("after the button", highTarget)
	p.click("save-region")
	// The profile keeps its settings.
	p.waitProfileNote("after Save", fmt.Sprintf("Saved the sampling region of side, with target %v and JPEG brightness 0.8. "+
		"Taken with shutter 1/45, but side uses 1/30. %s", green, highTarget))
	saved, err := ts.profiles.Load("side")
	if err != nil {
		t.Fatal(err)
	}
	if saved.Target != green || saved.Shutter != "1/30" {
		t.Errorf("the file has %+v, want the target %v and the shutter 1/30", saved, green)
	}
	p.wantFlag("after Save", "Shutter is 1/45, but side uses 1/30. [button]")
	p.wantNothingUncaught()
}

// A new profile whose first Measure is clipped takes the settings of the photo
// that gives it its target.
func TestSaveThePhotosSettings(t *testing.T) {
	t.Parallel()
	newer := sideProfile()
	newer.Name = "new"
	newer.SamplingRegion = profile.Region{}
	newer.Target = 0
	newer.JPEGLevel = 0
	p, ts, cam := selectPage(t, nil, newer)
	clipped := regionPhoto(nil)
	clipped.Clipped = true
	cam.setPhoto(func() { cam.data = clipped.DNG() })
	p.chooseProfile("new")
	p.click("set-region")
	p.typeField("region-x", "0")
	p.typeField("region-y", "0")
	p.typeField("region-w", "10")
	p.typeField("region-h", "20")
	p.click("measure")
	waitFor(t, "the refusal", func() bool { return strings.HasSuffix(p.profileNote(), "Use a faster shutter, or move the region") })

	cam.setPhoto(func() { cam.data = regionPhoto(nil).DNG() })
	p.choose("shutter=1/60")
	p.click("measure")
	p.waitProfileNote("after Measure at 1/60", measuredNote)
	green := greenOf(t, regionPhoto(nil), profile.Region{W: 0.1, H: 0.2}).G
	target, jpegLevel := round4(green), round4(green*plainGain)
	// Ticked at first, since new has no target.
	p.wantResult("after Measure at 1/60", measuredLine(0.3, 0.4, 0.35)+"\n"+
		"The target and the JPEG brightness are from this photo.\n"+saveWrites+
		fmt.Sprintf("\nTarget %v, JPEG %v\n[x] settings\n[Save]", target, jpegLevel))
	p.wantGreenNote("after Measure at 1/60", fmt.Sprintf("This photo's green is %v. Taken with shutter 1/60, but new uses 1/30.", target))
	p.click("save-region")
	p.waitProfileNote("after Save", fmt.Sprintf("Saved the sampling region of new, with target %v and JPEG brightness %v. new now uses shutter 1/60.", target, jpegLevel))
	saved, err := ts.profiles.Load("new")
	if err != nil {
		t.Fatal(err)
	}
	if settingsOf(saved) != [3]string{"400", "1/60", "11"} || saved.Target != target {
		t.Errorf("the file has %+v, want the shutter 1/60 and the target %v", saved, target)
	}
	// The page's copy has it too.
	p.wantFlag("after Save", "")
	p.typeID("1")
	p.click("take-photo")
	p.waitPhotoNote("after a photo", ts.savedBoth("1-obverse")+"\nWith the profile new the background was on target")
	p.wantNothingUncaught()
}

// A click on the box changes what Save stores, both ways.
func TestSaveSettingsBoxChanged(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		target  float64 // the profile's
		from    string  // where the result says the numbers come from
		box     string  // the box after Measure, as the result shows it
		clicked string  // the box after a click on it
		saved   string  // the note after Save
		shutter string  // in the file after Save
		flag    string  // beside Take photo after Save
	}{
		{
			name:    "ticked on a profile with a target",
			target:  0.4,
			from:    ownNumbers,
			box:     "[ ] settings",
			clicked: "[x] settings",
			saved:   "Saved the sampling region of own, with target 0.4 and JPEG brightness 0.8. own now uses shutter 1/45.",
			shutter: "1/45",
			flag:    "",
		},
		{
			name:    "unticked on a profile without a target",
			target:  0,
			from:    "The target is from this photo.",
			box:     "[x] settings",
			clicked: "[ ] settings",
			saved: "Saved the sampling region of own, with target 0.4 and JPEG brightness 0.8. " +
				"Taken with shutter 1/45, but own uses 1/30.",
			shutter: "1/30",
			flag:    "Shutter is 1/45, but own uses 1/30. [button]",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			own := sideProfile()
			own.Name = "own"
			own.Target = tt.target
			p, ts, _ := selectPage(t, nil, own)
			p.chooseProfile("own")
			p.click("set-region")
			p.nudge("Shutter darker")
			p.click("measure")
			p.waitProfileNote("after Measure", measuredNote)
			// The photo's green is 0.4, as is own's target.
			p.wantResult("after Measure", measuredLine(0.3, 0.4, 0.35)+"\n"+tt.from+"\n"+saveWrites+
				"\nTarget 0.4, JPEG 0.8\n"+tt.box+"\n[Save]")
			// The target is the photo's green, ticked or not.
			if got := p.js(`keepTarget.textContent`); got != `""` {
				t.Errorf("after Measure the line about the target says %s, want nothing", got)
			}
			p.click("save-settings")
			if got := p.result(); !strings.HasSuffix(got, "\n"+tt.clicked+"\n[Save]") {
				t.Errorf("after a click on the box the result is %q, want %s", got, tt.clicked)
			}
			p.click("save-region")
			p.waitProfileNote("after Save", tt.saved)
			saved, err := ts.profiles.Load("own")
			if err != nil {
				t.Fatal(err)
			}
			if settingsOf(saved) != [3]string{"400", tt.shutter, "11"} || saved.Target != 0.4 {
				t.Errorf("the file has %+v, want the shutter %s and the target 0.4", saved, tt.shutter)
			}
			// The page's copy has the same.
			p.wantFlag("after Save", tt.flag)
			p.wantNothingUncaught()
		})
	}
}

// While the box is ticked, a line says when the target isn't the photo's green.
func TestKeepTargetLine(t *testing.T) {
	t.Parallel()
	own := sideProfile()
	own.Name = "own"
	own.Target = 0.3
	p, _, _ := selectPage(t, nil, own)
	p.chooseProfile("own")
	p.click("set-region")
	p.nudge("Shutter darker")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	wantLine := func(when, want string) {
		t.Helper()
		if got := unquote(t, p.js(`keepTarget.textContent`)); got != want {
			t.Errorf("%s the line says %q, want %q", when, got, want)
		}
	}
	const stays = "The target in the field isn't this photo's green. Press Use this photo's green if it should match these settings."
	// A screen reader reads the line when it is written, and with the box.
	if got := p.js(`[keepTarget.role, saveSettings.getAttribute("aria-describedby")].join()`); got != `"status,green-note keep-target"` {
		t.Errorf("the line's role and the box's description are %s", got)
	}

	wantLine("with the box unticked", "")
	p.click("save-settings")
	wantLine("after ticking the box", stays)
	// The photo's green is 0.4.
	p.click("use-green")
	wantLine("after Use this photo's green", "")
	// Typing key by key writes the line once, so a screen reader reads it once.
	p.js(`window.keepWrites = 0;
		new MutationObserver((records) => { keepWrites += records.length; }).observe(keepTarget, { childList: true, characterData: true, subtree: true })`)
	p.typeField("region-target", "")
	for _, key := range []string{"0", ".", "3", "5"} {
		p.call("Input.insertText", map[string]any{"text": key}, nil)
	}
	wantLine("after typing 0.35", stays)
	if got := p.js(`keepWrites`); got != "1" {
		t.Errorf("typing 0.35 wrote the line %s times, want 1", got)
	}
	p.typeField("region-target", "")
	wantLine("with the field empty", "")
	p.typeField("region-target", "0.35")
	p.click("save-settings")
	wantLine("after unticking the box", "")

	// A new measurement starts with the box unticked, and the line empty.
	p.click("save-settings")
	wantLine("after ticking the box again", stays)
	first := p.js(`measured.measurement`)
	p.click("measure")
	waitFor(t, "the new measurement", func() bool {
		return p.js(fmt.Sprintf(`typeof measured?.measurement === "string" && measured.measurement !== %s`, first)) == "true"
	})
	wantLine("after a new Measure", "")
	p.wantNothingUncaught()
}

// Only when a setting differs, and only when it can be stored.
func TestSaveSettingsBoxShows(t *testing.T) {
	t.Parallel()
	p, _, cam := selectPage(t, nil)
	p.click("set-region")
	shows := func(when string, want bool) {
		t.Helper()
		p.click("measure")
		p.waitProfileNote(when, measuredNote)
		if got := p.js(`saveSettingsLabel.checkVisibility()`); got != fmt.Sprint(want) {
			t.Errorf("%s the box shows: %s, want %v", when, got, want)
		}
	}
	shows("with the profile's settings", false)
	p.nudge("Shutter darker")
	shows("with another shutter", true)
	// The shutter on a value that a profile can't hold.
	cam.set(func() { cam.settings[camera.Shutter] = offers("bulb", "1/30 1/45") })
	shows("on bulb", false)
}

func TestTargetText(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, sideProfile())
	p.wantTargetText("with None", "hidden")
	p.chooseProfile("side")
	p.wantTargetText("with side", "Target 0.4, JPEG brightness 0.8.")
	// Plain text, as it is written every second.
	if got := p.js(`targetText.role`); got != "null" {
		t.Errorf("the line's role is %s, want none", got)
	}
	for _, tt := range []struct {
		target, jpegLevel float64
		want              string
	}{
		{0.31, 0.45, "Target 0.31, JPEG brightness 0.45."},
		{0.31, 0, "Target 0.31, no JPEG brightness yet. Measure a sampling region to set it."},
		{0, 0.45, "No target yet, JPEG brightness 0.45. Measure a sampling region to set one."},
		{0, 0, "No target yet. Measure a sampling region to set one."},
	} {
		edited := sideProfile()
		edited.Target = tt.target
		edited.JPEGLevel = tt.jpegLevel
		ts.saveProfile(t, edited)
		p.passTime(time.Second)
		p.wantTargetText(fmt.Sprintf("after an edit to %v and %v", tt.target, tt.jpegLevel), tt.want)
	}
	ts.writeProfileFile(t, "side", "{")
	p.passTime(time.Second)
	p.wantTargetText("with the file broken", "hidden")
	if err := ts.profiles.Delete("side"); err != nil {
		t.Fatal(err)
	}
	p.passTime(time.Second)
	p.wantTargetText("with the file deleted", "hidden")
}
