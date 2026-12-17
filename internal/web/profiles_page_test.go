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
	if want := `"exposure,magnify,profiles,profile-note,photo-form,saved-form,profiles,Profile,status,Set the profile's settings"`; got != want {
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
		`POST /api/captures {"id":"1","side":"obverse","profile":"side"}`, "GET /api/photos")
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

// Creating and deleting profiles on the page.

// profileNote returns the note below the box.
func (p *page) profileNote() string {
	p.t.Helper()
	return unquote(p.t, p.js(`document.getElementById("profile-note").textContent`))
}

func (p *page) waitProfileNote(when, want string) {
	p.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := p.profileNote()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("%s the note says %q, want %q", when, got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// typeName types into the field "New profile" what it then holds.
func (p *page) typeName(name string) {
	p.t.Helper()
	p.js(`document.getElementById("new-name").focus(); document.getElementById("new-name").select()`)
	p.call("Input.insertText", map[string]any{"text": name}, nil)
}

// focusOn gives the element with this id the focus.
func (p *page) focusOn(id string) {
	p.t.Helper()
	p.js(fmt.Sprintf(`document.getElementById(%q).focus()`, id))
}

// wantDeleteQuestion checks the question about deleting, "" while it is hidden.
func (p *page) wantDeleteQuestion(when, want string) {
	p.t.Helper()
	got := unquote(p.t, p.js(`document.getElementById("delete-question").checkVisibility() ?
		document.getElementById("delete-question-text").textContent : ""`))
	if got != want {
		p.t.Errorf("%s the question says %q, want %q", when, got, want)
	}
}

func (p *page) wantProfile(when, want string) {
	p.t.Helper()
	if got := unquote(p.t, p.js("profile.value")); got != want {
		p.t.Errorf("%s the profile is %q, want %q", when, got, want)
	}
}

// madeNote is the note after a profile was made with a testCamera's first settings.
func madeNote(name string) string {
	return "Made the profile " + name + " with ISO 100, aperture 8, shutter 1/60. " +
		"It has no sampling region and no target yet, so it can't take photos."
}

const askDeleteSide = "Delete the profile side? Its target and tint are lost."

func TestCreateOnThePage(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	other := sideProfile()
	other.Name = "macro"
	p, ts := profilesPage(t, cam, sideProfile(), other)
	p.chooseProfile("side")
	p.send()
	p.choose("iso=100", "shutter=1/60", "aperture=8")
	p.send()
	cam.waitValue(t, camera.Aperture, "8")
	p.requests()

	p.typeName(" new ")
	p.pressEnter()
	p.waitProfileNote("after Enter", madeNote("new"))
	p.wantRequests("after Enter", `POST /api/profiles {"name":" new "}`)
	if got, want := p.options(), "None, plain JPEG\nmacro\nnew\nside"; got != want {
		t.Errorf("the dropdown has %q, want %q", got, want)
	}
	p.wantProfile("after Enter", "side")
	p.wantFocus("after Enter", "new-name")
	if got := p.js(`newName.value`); got != `""` {
		t.Errorf("the field still has %s", got)
	}
	wantFiles(t, ts.profiles.Dir, "macro.json", "new.json", "side.json")

	// Last in the list, with the button.
	p.typeName("z")
	p.focusOn("create")
	p.pressEnter()
	p.waitProfileNote("after the button", madeNote("z"))
	p.wantFocus("after the button", "create")
	if got, want := p.options(), "None, plain JPEG\nmacro\nnew\nside\nz"; got != want {
		t.Errorf("the dropdown has %q, want %q", got, want)
	}

	// The new profile sets the camera, as one that was listed does.
	p.choose("shutter=1/30")
	p.send()
	cam.waitValue(t, camera.Shutter, "1/30")
	cam.set(func() { cam.changes = nil })
	p.chooseProfile("new")
	p.send()
	p.waitExposure("with the new profile", "100 1/60 8", "")
	cam.wantChanges(t, "with the new profile", "shutter=1/60")
	p.waitProfileNote("after a choice", "")
	cam.wantPhotos(t, 0)
	p.wantNothingUncaught()

	names := p.js(`[
		newName.labels[0].textContent,
		newName.autocomplete,
		createButton.textContent,
		deleteButton.textContent,
	].join()`)
	if want := `"New profile,off,Create,Delete profile"`; names != want {
		t.Errorf("the names are %s, want %s", names, want)
	}
}

func TestCreateWithoutALensContact(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	cam.settings[camera.Aperture] = setting{Value: "implicit auto"}
	p, _ := profilesPage(t, cam)
	p.typeName("bellows")
	p.pressEnter()
	p.waitProfileNote("without an aperture", "Made the profile bellows with ISO 100, aperture not set, shutter 1/60. "+
		"It has no sampling region and no target yet, so it can't take photos.")
}

func TestCreateFails(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, sideProfile())
	p.js(`{
		window.notes = [];
		new MutationObserver((records) => {
			for (const { addedNodes } of records) {
				notes.push(...Array.from(addedNodes, (node) => node.textContent));
			}
		}).observe(profileNote, { childList: true });
	}`)
	wantNotes := func(want ...string) {
		t.Helper()
		waitFor(t, "the notes", func() bool { return p.js("notes.length") == fmt.Sprint(len(want)) })
		if got := unquote(t, p.js(`notes.splice(0).join("\n")`)); got != strings.Join(want, "\n") {
			t.Errorf("the note got %q, want %q", got, want)
		}
	}
	const exists = `Not made: there is already a profile "side"`
	p.typeName("side")
	p.pressEnter()
	wantNotes(exists)
	// Written again, so that it is read out again.
	p.pressEnter()
	wantNotes(exists)
	if got := p.js("newName.value"); got != `"side"` {
		t.Errorf("after the refusal the field has %s, want what was typed", got)
	}

	p.typeName("new")
	cam.set(func() {
		cam.settings[camera.ISO] = offers("Auto", "100 400")
		cam.settings[camera.Shutter] = offers("auto", "1/30 1/60")
		cam.settings[camera.Aperture] = setting{Value: "implicit auto", Choices: []string{"8", "11"}}
	})
	p.pressEnter()
	wantNotes(`Not made: the iso is "Auto", which a profile can't set the camera to`)
	cam.set(func() { cam.fail = camera.ErrNotManual })
	p.pressEnter()
	wantNotes("Not made: the mode dial is not on M")
	p.js(`holdNext("POST /api/profiles", "throw")`)
	p.pressEnter()
	p.js("letGo()")
	wantNotes("coinbench stopped answering. The profile may still have been made.")
	p.js(`holdNext("POST /api/profiles", [500, { error: "no space" }])`)
	p.pressEnter()
	p.js("letGo()")
	wantNotes("Not made: no space")

	if got, want := p.options(), "None, plain JPEG\nside"; got != want {
		t.Errorf("the dropdown has %q, want %q", got, want)
	}
	wantFiles(t, ts.profiles.Dir, "side.json")
	p.wantNothingUncaught()
}

func TestCreateOnce(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam)
	p.typeName("new")
	p.js(`holdNext("POST /api/profiles")`)
	p.pressEnter()
	p.pressEnter()
	p.click("create")
	p.js("letGo()")
	p.waitProfileNote("after three presses", madeNote("new"))
	p.wantRequests("after three presses", `POST /api/profiles {"name":"new"}`)

	// Another one can be made after that.
	p.typeName("newer")
	p.pressEnter()
	p.waitProfileNote("after the second profile", madeNote("newer"))

	// Deleted elsewhere, so the dropdown still has it.
	if err := ts.profiles.Delete("new"); err != nil {
		t.Fatal(err)
	}
	p.typeName("new")
	p.pressEnter()
	p.waitProfileNote("after making it again", madeNote("new"))
	if got, want := p.options(), "None, plain JPEG\nnew\nnewer"; got != want {
		t.Errorf("the dropdown has %q, want %q", got, want)
	}
}

// The profile gets what the controls show, as a photo does.
func TestCreateRightAfterAChange(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam)
	p.nudge("Shutter darker")
	p.typeName("new")
	p.pressEnter()
	p.waitProfileNote("after a nudge", strings.Replace(madeNote("new"), "1/60", "1/90", 1))
	p.wantRequests("after a nudge", "PUT /api/settings", `POST /api/profiles {"name":"new"}`)

	cam.set(func() { cam.refuse = errors.New("the camera said no") })
	p.nudge("Shutter darker")
	p.typeName("other")
	p.pressEnter()
	p.waitProfileNote("after a refused nudge", "Not made: the exposure could not be changed")
	p.wantRequests("after a refused nudge", "PUT /api/settings")
	wantFiles(t, ts.profiles.Dir, "new.json")
}

func TestProfilesDuringAPhoto(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, testProfile())
	letGo := hold(t, cam)
	p.typeID("1")
	p.chooseProfile("macro")
	p.click("take-photo")
	cam.waitPhotos(t, 1)
	p.requests()
	p.typeName("new")
	p.pressEnter()
	p.click("create")
	if got := p.js("createButton.disabled"); got != "true" {
		t.Errorf("during the photo the button's disabled is %s, want true", got)
	}
	p.wantRequests("during the photo")

	// Deleting asks the camera for nothing.
	p.click("delete-profile")
	p.click("delete")
	p.waitProfileNote("during the photo", "Deleted the profile macro")
	wantFiles(t, ts.profiles.Dir)
	letGo()
	p.waitPhotoNote("after the photo", ts.savedNote("1-obverse.dng"))
	if got := p.js("createButton.disabled"); got != "false" {
		t.Errorf("after the photo the button's disabled is %s, want false", got)
	}
}

func TestDeleteOnThePage(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	other := sideProfile()
	other.Name = "macro"
	p, ts := profilesPage(t, cam, sideProfile(), other)
	wantDisabled := func(when, want string) {
		t.Helper()
		if got := p.js("deleteButton.disabled"); got != want {
			t.Errorf("%s the button's disabled is %s, want %s", when, got, want)
		}
	}
	wantDisabled("without a profile", "true")
	p.typeID("1")
	p.chooseProfile("side")
	wantDisabled("with a profile", "false")
	p.click("take-photo")
	p.waitPhotoNote("after the photo", ts.savedNote("1-obverse.dng"))
	p.send()

	p.focusOn("delete-profile")
	p.pressEnter()
	p.wantDeleteQuestion("after the button", askDeleteSide)
	p.wantFocus("after the button", "keep-profile")
	described := p.js(`["delete", "keep-profile"].map((id) => document.getElementById(id).ariaDescribedByElements.map((e) => e.textContent).join()).join("|")`)
	if want := `"` + askDeleteSide + "|" + askDeleteSide + `"`; described != want {
		t.Errorf("the buttons are described by %s, want %s", described, want)
	}
	p.pressEnter()
	p.wantDeleteQuestion("after Keep it", "")
	p.wantFocus("after Keep it", "delete-profile")

	// Another choice closes the question.
	p.pressEnter()
	p.chooseProfile("macro")
	p.wantDeleteQuestion("after another choice", "")
	p.chooseProfile("side")
	p.wantDeleteQuestion("after choosing it again", "")
	p.send()
	p.waitExposure("after choosing it again", "400 1/30 11", "")
	wantFiles(t, ts.profiles.Dir, "macro.json", "side.json")

	p.nudge("Shutter darker")
	p.wantFlag("after a nudge", "Shutter is 1/45, but side uses 1/30. [button]")
	p.click("take-photo")
	p.waitQuestion()
	p.requests()
	p.focusOn("delete-profile")
	p.pressEnter()
	p.focusOn("delete")
	p.pressEnter()
	p.waitProfileNote("after Delete it", "Deleted the profile side")
	p.wantRequests("after Delete it", "DELETE /api/profiles/side")
	// The next list leaves the note.
	p.passTime(time.Second)
	if got := p.profileNote(); got != "Deleted the profile side" {
		t.Errorf("a second after Delete it the note says %q, want %q", got, "Deleted the profile side")
	}
	p.wantProfile("after Delete it", "")
	p.wantFlag("after Delete it", "")
	p.wantDeleteQuestion("after Delete it", "")
	p.wantFocus("after Delete it", "profile")
	wantDisabled("after Delete it", "true")
	if got := p.js(`question.checkVisibility()`); got != "false" {
		t.Error("the question about the photo is still there")
	}
	if got, want := p.options(), "None, plain JPEG\nmacro"; got != want {
		t.Errorf("the dropdown has %q, want %q", got, want)
	}
	wantFiles(t, ts.profiles.Dir, "macro.json")

	// Its name is free again.
	p.typeName("side")
	p.pressEnter()
	waitFor(t, "the new profile", func() bool { return p.options() == "None, plain JPEG\nmacro\nside" })
	p.wantNothingUncaught()
}

func TestDeleteFails(t *testing.T) {
	t.Parallel()
	p, ts := profilesPage(t, newPhotoCamera(), sideProfile())
	p.chooseProfile("side")
	p.send()
	p.nudge("Shutter darker")
	for _, tt := range []struct{ fake, want string }{
		{`[500, { error: "not permitted" }]`, "Not deleted: not permitted"},
		{`"throw"`, "coinbench stopped answering. The profile may still have been deleted."},
	} {
		p.click("delete-profile")
		p.js(fmt.Sprintf(`holdNext("DELETE /api/profiles/side", %s)`, tt.fake))
		p.click("delete")
		p.waitProfileNote("before the answer", "")
		p.js("letGo()")
		p.waitProfileNote("after the answer", tt.want)
		p.wantProfile("after the answer", "side")
		p.wantFlag("after the answer", "Shutter is 1/45, but side uses 1/30. [button]")
		if got, want := p.options(), "None, plain JPEG\nside"; got != want {
			t.Errorf("the dropdown has %q, want %q", got, want)
		}
	}
	wantFiles(t, ts.profiles.Dir, "side.json")

	// Deleted elsewhere, it goes here too.
	if err := ts.profiles.Delete("side"); err != nil {
		t.Fatal(err)
	}
	p.click("delete")
	p.waitProfileNote("without its file", "Deleted the profile side")
	p.wantProfile("without its file", "")
	p.wantNothingUncaught()
}

func TestDeleteNamesWithSigns(t *testing.T) {
	t.Parallel()
	var saved []profile.Profile
	for _, name := range []string{"a", "a#b", "a?b", "50", "50%", "50%25"} {
		p := sideProfile()
		p.Name = name
		saved = append(saved, p)
	}
	p, ts := profilesPage(t, newPhotoCamera(), saved...)
	for _, name := range []string{"a#b", "a?b", "50%"} {
		p.chooseProfile(name)
		p.click("delete-profile")
		p.click("delete")
		p.waitProfileNote("after Delete it", "Deleted the profile "+name)
	}
	wantFiles(t, ts.profiles.Dir, "50%25.json", "50.json", "a.json")
}

// A held Enter presses one button of the box, and none that the focus goes to.
func TestHeldEnterInTheProfileBox(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, ts := profilesPage(t, cam, sideProfile())
	p.typeID("1")
	p.chooseProfile("side")
	p.send()
	cam.waitValue(t, camera.Aperture, "11")

	p.focusOn("delete-profile")
	p.holdEnter()
	p.wantDeleteQuestion("after a held Enter on Delete profile", askDeleteSide)
	p.wantFocus("after a held Enter on Delete profile", "keep-profile")
	p.holdEnter()
	p.wantDeleteQuestion("after a held Enter on Keep it", "")
	p.wantFocus("after a held Enter on Keep it", "delete-profile")

	p.requests()
	p.focusOn("delete-profile")
	p.pressEnter()
	p.focusOn("delete")
	p.holdEnter()
	p.waitProfileNote("after a held Enter on Delete it", "Deleted the profile side")
	p.wantRequests("after a held Enter on Delete it", "DELETE /api/profiles/side")
	p.wantFocus("after a held Enter on Delete it", "profile")

	// The key repeats after the answer too, when the field is empty again.
	const made = "Made the profile %s with ISO 400, aperture 11, shutter 1/30. " +
		"It has no sampling region and no target yet, so it can't take photos."
	for _, tt := range []struct{ focus, name string }{
		{"new-name", "x"},
		{"create", "y"},
	} {
		p.typeName(tt.name)
		p.focusOn(tt.focus)
		p.enterKey("keyDown", false)
		p.waitProfileNote("after the first press", fmt.Sprintf(made, tt.name))
		p.enterKey("keyDown", true)
		p.enterKey("keyUp", false)
		p.wantRequests("after a held Enter in "+tt.focus, fmt.Sprintf(`POST /api/profiles {"name":%q}`, tt.name))
		p.waitProfileNote("after a held Enter in "+tt.focus, fmt.Sprintf(made, tt.name))
	}
	wantFiles(t, ts.profiles.Dir, "x.json", "y.json")
	cam.wantPhotos(t, 0)
}
