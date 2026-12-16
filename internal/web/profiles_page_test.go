package web

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
)

// Choosing a profile on the page, and what the page says when the camera's
// settings differ from it.

// allDiffer is the flag while a testCamera has its first settings and
// sideProfile() is chosen.
const allDiffer = "ISO is 100, but side uses 400. Shutter is 1/60, but side uses 1/30. Aperture is 8, but side uses 11. [button]"

// profilesPage opens the page on cam with these profiles saved, and counts its
// requests.
func profilesPage(t *testing.T, cam *photoCamera, profiles ...profile.Profile) (*page, *testServer) {
	t.Helper()
	ts := startConnected(t, cam)
	names := []string{"None, plain JPEG"}
	for _, p := range profiles {
		ts.saveProfile(t, p)
		names = append(names, p.Name)
	}
	slices.Sort(names[1:])
	p := openWatching(t, ts)
	p.waitOptions(strings.Join(names, "\n"))
	p.countRequests()
	return p, ts
}

// chooseProfile picks these profiles in the same instant, as choose() does.
func (p *page) chooseProfile(names ...string) {
	p.t.Helper()
	for _, name := range names {
		p.js(fmt.Sprintf(`
			profile.value = %q;
			profile.dispatchEvent(new Event("input", { bubbles: true }));
			profile.dispatchEvent(new Event("change", { bubbles: true }));`, name))
	}
}

// wantFlag checks the text beside "Take photo" about settings that differ, with
// "[button]" after it while its button shows, or "[disabled]".
func (p *page) wantFlag(when, want string) {
	p.t.Helper()
	got := unquote(p.t, p.js(`(() => {
		const button = document.getElementById("set-profile");
		const shown = button.disabled ? " [disabled]" : " [button]";
		return document.getElementById("differs-note").textContent + (button.checkVisibility() ? shown : "");
	})()`))
	if got != want {
		p.t.Errorf("%s the flag says %q, want %q", when, got, want)
	}
}

// recordFlags keeps each text that the flag gets from now on.
func (p *page) recordFlags() {
	p.t.Helper()
	p.js(`{
		window.flags = [];
		new MutationObserver((records) => {
			for (const { addedNodes } of records) {
				flags.push(...Array.from(addedNodes, (node) => node.textContent));
			}
		}).observe(document.getElementById("differs-note"), { childList: true });
	}`)
}

// wantFlags checks the texts since the last call.
func (p *page) wantFlags(when string, want ...string) {
	p.t.Helper()
	if got := unquote(p.t, p.js(`flags.splice(0).join("\n")`)); got != strings.Join(want, "\n") {
		p.t.Errorf("%s the flag got %q, want %q", when, got, want)
	}
}

// wantChanges checks what the camera was told to set since the last call, in
// the alphabet's order, as changes sent together can arrive in any.
func (c *testCamera) wantChanges(t *testing.T, when string, want ...string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	slices.Sort(c.changes)
	if !slices.Equal(c.changes, want) {
		t.Errorf("%s the camera was told to set %q, want %q", when, c.changes, want)
	}
	c.changes = nil
}

func (p *page) wantNothingUncaught() {
	p.t.Helper()
	if got := p.js("uncaught"); got != "0" {
		p.t.Errorf("%s promises were not caught", got)
	}
}

func TestProfileBox(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, sideProfile())
	got := p.js(`[
		...Array.from(document.getElementById("controls").children, (element) => element.id).slice(2),
		profile.closest("fieldset").id,
		document.querySelector("#profiles legend").textContent,
		document.getElementById("differs-note").role,
		document.getElementById("set-profile").textContent,
	].join()`)
	if want := `"exposure,magnify,profiles,profile-note,photo-form,profiles,Profile,status,Set the profile's settings"`; got != want {
		t.Errorf("the page has %s, want %s", got, want)
	}

	shows := func(when, want string) {
		t.Helper()
		if got := p.js(`document.getElementById("profiles").checkVisibility()`); got != want {
			t.Errorf("%s the box shows: %s, want %s", when, got, want)
		}
	}
	shows("while watching", "true")
	p.chooseProfile("side")
	p.send()
	p.passTime(idleLimit)
	shows("on a paused page", "false")
	p.click("start")
	p.passTime(time.Second)
	shows("after the pause", "true")
	if got := p.js("profile.value"); got != `"side"` {
		t.Errorf("after the pause the profile is %s, want it kept", got)
	}
	ts.shutDown(t)
	p.passTime(time.Second)
	shows("with coinbench stopped", "false")
}

func TestChooseProfile(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	other := sideProfile()
	other.Name = "dark"
	other.Shutter = "1/125"
	p, _ := profilesPage(t, cam, sideProfile(), other)
	p.recordFlags()

	p.chooseProfile("side")
	p.waitExposure("right after the choice", "400 1/30 11", "")
	cam.wantChanges(t, "right after the choice")
	p.send()
	cam.wantChanges(t, "after the choice", "aperture=11", "iso=400", "shutter=1/30")
	p.passTime(time.Second)
	p.waitExposure("after a read", "400 1/30 11", "")

	// Only what differs is sent, and only for the last of several choices.
	p.chooseProfile("dark", "side", "dark")
	p.send()
	cam.wantChanges(t, "after three quick choices", "shutter=1/125")
	p.waitExposure("after three quick choices", "400 1/125 11", "")
	p.wantFlags("after all the choices")
	p.wantFlag("after all the choices", "")
}

func TestChooseAProfileWithoutSettings(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, _ := profilesPage(t, cam, sideProfile(), testProfile())
	p.recordFlags()
	p.chooseProfile("macro", "")
	p.send()
	cam.wantChanges(t, "with a profile without settings")
	p.wantFlags("with a profile without settings")

	for _, name := range []string{"macro", ""} {
		p.chooseProfile("side")
		p.send()
		p.nudge("Shutter darker")
		p.wantFlag("after a nudge", "Shutter is 1/45, but side uses 1/30. [button]")
		// The change that waits is still sent.
		p.chooseProfile(name)
		p.wantFlag(fmt.Sprintf("with the profile %q", name), "")
		p.send()
		cam.waitValue(t, camera.Shutter, "1/45")
	}
}

func TestChooseAProfileDuringAPhoto(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, sideProfile())
	letGo := hold(t, cam)
	p.typeID("1")
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	p.chooseProfile("side")
	p.wantFlag("during the photo", strings.Replace(allDiffer, "[button]", "[disabled]", 1))
	p.send()
	letGo()
	p.waitPhotoNote("after the photo", ts.savedNote("1-obverse.dng"))
	p.wantFlag("after the photo", allDiffer)
	p.send()
	cam.wantChanges(t, "after the photo")

	p.click("set-profile")
	p.send()
	cam.wantChanges(t, "after the button", "aperture=11", "iso=400", "shutter=1/30")
	p.wantFlag("after the button", "")
}

func TestFlagAfterANudge(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, sideProfile())
	p.chooseProfile("side")
	p.send()
	p.nudge("Shutter darker")
	p.wantFlag("after a nudge", "Shutter is 1/45, but side uses 1/30. [button]")
	p.nudge("Aperture brighter")
	p.wantFlag("after two nudges", "Shutter is 1/45, but side uses 1/30. Aperture is 9.5, but side uses 11. [button]")
	p.nudge("Aperture darker")
	p.nudge("Shutter brighter")
	p.wantFlag("after nudging back", "")

	p.nudge("Shutter darker")
	p.send()
	cam.waitValue(t, camera.Shutter, "1/45")
	cam.wantChanges(t, "after the nudges", "aperture=11", "aperture=11", "iso=400", "shutter=1/30", "shutter=1/45")
	p.js(`document.getElementById("set-profile").focus()`)
	p.pressEnter()
	p.wantFlag("after the button", "")
	p.wantFocus("after the button", "take-photo")
	p.send()
	cam.wantChanges(t, "after the button", "shutter=1/30")
	cam.wantPhotos(t, 0)

	// A held Enter goes on to the button that has the focus now.
	p.typeID("1")
	p.nudge("Shutter darker")
	p.send()
	cam.waitValue(t, camera.Shutter, "1/45")
	p.js(`document.getElementById("set-profile").focus()`)
	p.holdEnter()
	// Taking a photo would disable the button, and the focus would be lost.
	p.wantFocus("after a held Enter", "take-photo")
	p.send()
	cam.wantPhotos(t, 0)
	p.pressEnter()
	cam.waitPhotos(t, 1)
	p.waitPhotoNote("after a new press", ts.savedNote("1-obverse.dng"))

	// The focus stays where it is when the button goes without having it.
	p.nudge("Shutter darker")
	p.js(`document.getElementById("shutter").focus()`)
	p.choose("shutter=1/30")
	p.wantFocus("after a change in the dropdown", "shutter")
}

func TestCameraRefusesTheProfile(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	cam.refuse = errors.New("the camera said no")
	p, _ := profilesPage(t, cam, sideProfile())
	p.chooseProfile("side")
	p.send()
	p.waitExposure("after a refused choice", "100 1/60 8", "Not changed: the camera said no")
	p.wantFlag("after a refused choice", allDiffer)
	if got := p.js("profile.value"); got != `"side"` {
		t.Errorf("after a refused choice the profile is %s, want it kept", got)
	}

	cam.wantChanges(t, "after a refused choice", "aperture=11", "iso=400", "shutter=1/30")
	p.typeID("1")
	p.click("set-profile")
	p.click("take-photo")
	p.waitPhotoNote("with settings that are refused", "Not taken: the exposure could not be changed")
	cam.wantPhotos(t, 0)
	p.wantFlag("after no photo", allDiffer)
}

func TestProfileValueNotOffered(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	// Bulb shows in the dropdown, but can't be chosen.
	cam.settings[camera.Shutter] = offers("bulb", "1/30 1/60")
	slow := sideProfile()
	slow.Name = "slow"
	slow.Shutter = "0.4"
	bulb := sideProfile()
	bulb.Name = "long"
	bulb.Shutter = "bulb"
	p, _ := profilesPage(t, cam, slow, bulb)
	p.choose("shutter=1/60")
	p.chooseProfile("slow")
	p.wantFlag("with a shutter that is not there", "Shutter is 1/60, but slow uses 0.4. The camera does not offer 0.4.")
	p.send()
	cam.wantChanges(t, "with a shutter that is not there", "aperture=11", "iso=400", "shutter=1/60")

	p.nudge("ISO darker")
	p.wantFlag("after a nudge", "ISO is 100, but slow uses 400. Shutter is 1/60, but slow uses 0.4. The camera does not offer 0.4. [button]")
	p.chooseProfile("long")
	p.wantFlag("with bulb", "Shutter is 1/60, but long uses bulb. The camera does not offer bulb.")
	p.send()
	cam.wantChanges(t, "with bulb", "iso=400")
}

func TestFlagFollowsTheCamera(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, sideProfile())
	p.chooseProfile("side")
	p.send()
	p.recordFlags()
	ts.wantAnswer(t, "PUT", change(camera.Shutter, "1/90"), http.StatusNoContent, "")
	const differs = "Shutter is 1/90, but side uses 1/30."
	for range 3 {
		p.passTime(time.Second)
		p.wantFlag("after another page's change", differs+" [button]")
	}
	p.wantFlags("after three reads", differs)

	cam.set(func() { cam.fail = errBusy })
	p.passTime(time.Second)
	p.wantFlag("with a busy camera", differs+" [button]")
	cam.set(func() { cam.fail = camera.ErrNotManual })
	p.passTime(time.Second)
	p.wantFlag("with the dial off M", "")
	p.wantFlags("with the dial off M")

	cam.set(func() { cam.fail, cam.changes = nil, nil })
	p.passTime(time.Second)
	p.wantFlag("back on M", differs+" [button]")
	cam.wantChanges(t, "back on M")
}

func TestChooseAProfileWithTheDialOffM(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	cam.fail = camera.ErrNotManual
	p, _ := profilesPage(t, cam, sideProfile())
	p.chooseProfile("side")
	p.wantFlag("with the dial off M", "")
	p.send()
	p.wantNothingUncaught()
	cam.wantChanges(t, "with the dial off M")

	cam.set(func() { cam.fail = nil })
	p.passTime(time.Second)
	p.wantFlag("back on M", allDiffer)
	cam.wantChanges(t, "back on M")
}

func TestPhotoRightAfterChoosing(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	cam.data = testPhoto(0.4, 0.4, 0.4).DNG()
	p, ts := profilesPage(t, cam, sideProfile())
	p.typeID("1")
	p.chooseProfile("side")
	p.click("take-photo")
	p.waitPhotoNote("after the photo", ts.savedBoth("1-obverse")+"\nWith the profile side the background was on target")
	p.wantRequests("after the photo", "PUT /api/settings", "PUT /api/settings", "PUT /api/settings",
		`POST /api/captures {"id":"1","side":"obverse","profile":"side"}`)
	cam.wantChanges(t, "before the photo", "aperture=11", "iso=400", "shutter=1/30")
	if got := strings.Join(cam.shutters, " "); got != "1/30" {
		t.Errorf("the photo was taken at %s, want the profile's 1/30", got)
	}
}

func TestPhotoThatDiffers(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	cam.data = testPhoto(0.2, 0.2, 0.2).DNG()
	other := sideProfile()
	other.Name = "dark"
	other.Shutter = "1/125"
	p, ts := profilesPage(t, cam, sideProfile(), other)
	const background = "\nWith the profile side the background was 1.00 stop too dark"
	p.typeID("1")
	p.chooseProfile("side")
	p.click("take-photo")
	p.waitPhotoNote("with matching settings", ts.savedBoth("1-obverse")+background+
		"\nWarning: that is a lot. The light or the camera may have moved.")

	p.typeID("2")
	p.nudge("Shutter darker")
	p.nudge("ISO darker")
	p.click("take-photo")
	const takenWith = "\nTaken with ISO 100, but side uses 400.\nTaken with shutter 1/45, but side uses 1/30."
	p.waitPhotoNote("with other settings", ts.savedBoth("2-obverse")+takenWith+background+"\nWarning: that is a lot.")
	p.wantFlag("after the photo", "ISO is 100, but side uses 400. Shutter is 1/45, but side uses 1/30. [button]")

	// Another profile is chosen while the answer is on its way. The photo that
	// replaces the old one still has the first one's name.
	p.js(`holdNext("POST /api/captures")`)
	p.click("take-photo")
	p.chooseProfile("dark")
	p.js("letGo()")
	p.waitQuestion()
	p.click("replace")
	p.waitPhotoNote("after Replace it", ts.savedBoth("2-obverse")+takenWith+background+"\nWarning: that is a lot.")

	p.click("take-photo")
	p.waitQuestion()
	p.chooseProfile("side")
	if got := p.js(`document.getElementById("question").checkVisibility()`); got != "false" {
		t.Error("the question is still there with another profile")
	}
}
