package web

import (
	"fmt"
	"math"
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
