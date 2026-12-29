package web

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/record"
)

// The page's side of making a JPEG from a saved photo.

// savedServer starts a server with the profile macro and an empty photo
// folder. Without a camera when cam is nil.
func savedServer(t *testing.T, cam camera.Camera) *testServer {
	t.Helper()
	ts := startServer(t, openFails)
	if cam != nil {
		ts = startConnected(t, cam)
	}
	if err := os.MkdirAll(ts.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ts.saveProfile(t, testProfile())
	return ts
}

// writeDNG saves a photo with a background at 0.4, which is the target of macro.
func writeDNG(t *testing.T, dir, name string) {
	t.Helper()
	writeFile(t, dir, name, string(testPhoto(0.4, 0.4, 0.4).DNG()))
}

// openSaved opens the page, which has read both lists once it has loaded, and
// counts its requests.
func openSaved(t *testing.T, ts *testServer) *page {
	t.Helper()
	p := openPage(t, ts)
	p.countRequests()
	return p
}

// pick chooses value in the dropdown with this id, as a person does.
func (p *page) pick(id, value string) {
	p.t.Helper()
	p.js(fmt.Sprintf(`(() => {
		const select = document.getElementById(%q);
		select.value = %q;
		select.dispatchEvent(new Event("input", { bubbles: true }));
		select.dispatchEvent(new Event("change", { bubbles: true }));
	})()`, id, value))
}

// typeLevel types into the brightness field what it then holds.
func (p *page) typeLevel(text string) {
	p.t.Helper()
	p.js(`jpegLevel.focus(); jpegLevel.select()`)
	p.call("Input.insertText", map[string]any{"text": text}, nil)
}

func (p *page) text(id string) string {
	p.t.Helper()
	return unquote(p.t, p.js(fmt.Sprintf(`document.getElementById(%q).textContent`, id)))
}

func (p *page) wantText(when, id, want string) {
	p.t.Helper()
	if got := p.text(id); got != want {
		p.t.Errorf("%s %s says %q, want %q", when, id, got, want)
	}
}

// jpegChoices returns the profiles for the JPEG, with "(off)" after one that
// can't be chosen and "*" before the chosen one.
func (p *page) jpegChoices() string {
	p.t.Helper()
	return unquote(p.t, p.js(`Array.from(jpegProfile.options, (option) =>
		(option.selected ? "*" : "") + option.textContent + (option.disabled ? " (off)" : "")).join("\n")`))
}

func (p *page) wantJPEGChoices(when, want string) {
	p.t.Helper()
	if got := p.jpegChoices(); got != want {
		p.t.Errorf("%s the profiles for the JPEG are\n%s\nwant\n%s", when, got, want)
	}
}

// savedNote returns the lines of the note under the box, after "hidden: " when
// it is.
func (p *page) savedNote() string {
	p.t.Helper()
	return unquote(p.t, p.js(`(() => {
		const lines = Array.from(savedNote.childNodes, (line) => line.textContent).join("\n");
		return savedNote.checkVisibility() ? lines : "hidden: " + lines;
	})()`))
}

func (p *page) waitSavedNote(when, want string) {
	p.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		got := p.savedNote()
		if got == want {
			return
		}
		if time.Now().After(deadline) {
			p.t.Fatalf("%s the note says %q, want %q", when, got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// jpegQuestion returns the question's text, "" while it is hidden.
func (p *page) jpegQuestion() string {
	p.t.Helper()
	return unquote(p.t, p.js(`jpegQuestion.checkVisibility() ? document.getElementById("jpeg-question-text").textContent : ""`))
}

func (p *page) waitJPEGQuestion(when, want string) {
	p.t.Helper()
	waitFor(p.t, "the question", func() bool { return p.jpegQuestion() != "" })
	if got := p.jpegQuestion(); got != want {
		p.t.Errorf("%s the question says %q, want %q", when, got, want)
	}
	p.wantFocus(when, "jpeg-keep")
}

func (p *page) shown(id string) string {
	p.t.Helper()
	return p.js(fmt.Sprintf(`document.getElementById(%q).checkVisibility()`, id))
}

// jpegNote is the note after a JPEG of file made with macro.
func (ts *testServer) jpegNote(file string, level float64) string {
	return fmt.Sprintf("Made %s.jpg from %s in %s, background at %v\nWith the profile macro the background was on target",
		strings.TrimSuffix(file, filepath.Ext(file)), file, ts.dir, level)
}

const makeWithMacro = `POST /api/jpegs {"file":"1-obverse.dng","profile":"macro"}`

func TestSavedBox(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	writeDNG(t, ts.dir, "1-obverse.dng")
	p := openSaved(t, ts)
	got := p.js(`[
		...Array.from(document.getElementById("saved-form").children, (element) => element.id),
		document.querySelector("#saved legend").textContent,
		...Array.from(document.querySelectorAll("#saved select, #saved input"), (control) => control.labels[0].textContent + "=" + control.autocomplete),
		jpegLevel.ariaDescribedByElements[0].textContent,
		document.getElementById("saved-line").role,
		savedNote.role,
		...["jpeg-replace", "jpeg-keep"].map((id) => document.getElementById(id).ariaDescribedByElements[0].id),
	].join("|")`)
	want := `"saved|saved-note|Saved photos|Photo=off|Profile for the JPEG=off|Background brightness in the JPEG=off|` +
		`From 0.01 to 1. Empty keeps the profile's.|status|status|jpeg-question-text|jpeg-question-text"`
	if got != want {
		t.Errorf("the box has %s, want %s", got, want)
	}
}

func TestSavedPhotosWithoutACamera(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	writeDNG(t, ts.dir, "1-obverse.dng")
	writeFile(t, ts.dir, "2-reverse.dng", "not a RAW file")
	p := openSaved(t, ts)
	for id, want := range map[string]string{"saved": "true", "saved-note": "true", "photo": "false", "profiles": "false", "exposure": "false"} {
		if got := p.shown(id); got != want {
			t.Errorf("without a camera %s shows: %s, want %s", id, got, want)
		}
	}
	if got, want := unquote(t, p.js(`Array.from(savedPhoto.options, (option) => option.textContent).join("\n")`)), "Choose a photo\n1-obverse.dng\n2-reverse.dng"; got != want {
		t.Errorf("the photos are %q, want %q", got, want)
	}
	p.wantJPEGChoices("at the start", "*Choose a profile\nAs in the photo record (off)\nmacro")
	p.wantText("at the start", "saved-line", "")

	p.pick("saved-photo", "1-obverse.dng")
	p.wantText("with a photo without a JPEG", "saved-line", "No JPEG yet")
	p.pick("jpeg-profile", "macro")
	p.focusOn("make-jpeg")
	p.pressEnter()
	p.waitSavedNote("after Make JPEG", ts.jpegNote("1-obverse.dng", 0.8))
	p.wantRequests("after Make JPEG", makeWithMacro, "GET /api/photos")
	p.wantFocus("after Make JPEG", "make-jpeg")
	p.wantText("after Make JPEG", "saved-line", "JPEG made with the profile macro, background at 0.8")
	wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.jpg", "1-obverse.json", "2-reverse.dng")
	wantRecord(t, ts.dir, "1-obverse", testProfile())

	// Refused by the server: the folder stays as it is.
	before := folderState(t, ts.dir)
	p.pick("saved-photo", "2-reverse.dng")
	p.wantJPEGChoices("with the next photo", "Choose a profile\nAs in the photo record (off)\n*macro")
	p.click("make-jpeg")
	p.waitSavedNote("after a refused JPEG", "Not made: "+notRAW)
	wantState(t, ts.dir, before)

	p.passTime(idleLimit)
	if got := p.shown("saved"); got != "true" {
		t.Errorf("on a paused page the box shows: %s, want true", got)
	}
	ts.shutDown(t)
	p.passTime(time.Second)
	if got := p.shown("saved"); got != "false" {
		t.Errorf("with coinbench stopped the box shows: %s, want false", got)
	}
	p.wantText("with coinbench stopped", "saved-note", "Not made: "+notRAW)
	if got := p.shown("saved-note"); got != "true" {
		t.Error("with coinbench stopped the note is hidden")
	}
	p.wantNothingUncaught()
}

func TestSavedPhotoWithARecord(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	writeDNG(t, ts.dir, "1-obverse.dng")
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	saveRecord(t, ts.dir, "1-obverse", record.Record{Profile: levelProfile(0.6)})
	p := openSaved(t, ts)

	p.pick("saved-photo", "1-obverse.dng")
	p.wantText("with a photo with a record", "saved-line", "JPEG made with the profile macro, background at 0.6")
	p.wantJPEGChoices("with a photo with a record", "Choose a profile\n*As in the photo record\nmacro")
	p.focusOn("make-jpeg")
	p.pressEnter()
	p.waitJPEGQuestion("with a JPEG there", "1-obverse.jpg is already there. Replace it with a JPEG made with the profile macro?")
	p.wantText("with the question", "saved-note", "")
	wantFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), "old JPEG")

	p.pressEnter()
	p.wantFocus("after Keep it", "make-jpeg")
	if got := p.jpegQuestion(); got != "" {
		t.Errorf("after Keep it the question says %q", got)
	}
	p.wantRequests("after Keep it", `POST /api/jpegs {"file":"1-obverse.dng"}`, "GET /api/photos")
	wantFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), "old JPEG")

	p.pressEnter()
	p.waitJPEGQuestion("the second time", "1-obverse.jpg is already there. Replace it with a JPEG made with the profile macro?")
	p.focusOn("jpeg-replace")
	p.pressEnter()
	p.waitSavedNote("after Replace it", ts.jpegNote("1-obverse.dng", 0.6))
	p.wantFocus("after Replace it", "make-jpeg")
	p.wantRequests("after Replace it", `POST /api/jpegs {"file":"1-obverse.dng"}`, "GET /api/photos",
		`POST /api/jpegs {"file":"1-obverse.dng","replace":true}`, "GET /api/photos")
	wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 0.6, 0.6, 0.6)
	wantRecord(t, ts.dir, "1-obverse", levelProfile(0.6))

	// A profile without a JPEG level loads, and the line leaves the level out.
	writeDNG(t, ts.dir, "2-obverse.dng")
	writeFile(t, ts.dir, "2-obverse.jpg", "old JPEG")
	saveRecord(t, ts.dir, "2-obverse", record.Record{Profile: levelProfile(0)})
	p.js("readSavedPhotos()")
	p.pick("saved-photo", "2-obverse.dng")
	p.wantText("with a record without a level", "saved-line", "JPEG made with the profile macro")
}

func TestSavedPhotoWithoutARecord(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	writeDNG(t, ts.dir, "1-obverse.dng")
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	p := openSaved(t, ts)

	p.click("make-jpeg")
	p.wantText("without a photo", "saved-note", "Not made: choose a photo first")
	p.pick("saved-photo", "1-obverse.dng")
	p.wantText("with a photo", "saved-line", "A JPEG without a photo record. coinbench doesn't know what it was made with.")
	p.wantJPEGChoices("with a photo without a record", "*Choose a profile\nAs in the photo record (off)\nmacro")
	p.js(`window.noteWrites = 0;
		new MutationObserver((records) => { noteWrites += records.length; }).observe(savedNote, { childList: true });`)
	p.click("make-jpeg")
	p.wantText("without a profile", "saved-note", "Not made: choose a profile first")
	// Written again, so a screen reader reads it again.
	p.js("noteWrites = 0")
	p.click("make-jpeg")
	if got := p.js("noteWrites"); got == "0" {
		t.Error("the same answer was not written again")
	}
	if got := p.js("makeButton.disabled"); got != "false" {
		t.Error("Make JPEG is disabled without a profile")
	}
	p.wantRequests("without a photo or a profile")
	wantFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), "old JPEG")
}

// A profile is chosen once for a row of photos without a record.
func TestProfileKeptForARow(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	for _, name := range []string{"1-obverse.dng", "2-obverse.dng", "3-obverse.dng", "4-obverse.dng"} {
		writeDNG(t, ts.dir, name)
	}
	saveRecord(t, ts.dir, "3-obverse", record.Record{Profile: levelProfile(0.6)})
	p := openSaved(t, ts)

	p.pick("saved-photo", "1-obverse.dng")
	p.pick("jpeg-profile", "macro")
	p.click("make-jpeg")
	p.waitSavedNote("after the first photo", ts.jpegNote("1-obverse.dng", 0.8))
	p.pick("saved-photo", "2-obverse.dng")
	p.wantJPEGChoices("with the second photo", "Choose a profile\nAs in the photo record (off)\n*macro")
	p.click("make-jpeg")
	p.waitSavedNote("after the second photo", ts.jpegNote("2-obverse.dng", 0.8))
	p.pick("saved-photo", "3-obverse.dng")
	p.wantJPEGChoices("with a photo with a record", "Choose a profile\n*As in the photo record\nmacro")
	p.pick("saved-photo", "4-obverse.dng")
	p.wantJPEGChoices("after a photo with a record", "Choose a profile\nAs in the photo record (off)\n*macro")
	p.click("make-jpeg")
	p.waitSavedNote("after the last photo", ts.jpegNote("4-obverse.dng", 0.8))
	p.wantRequests("after the row", makeWithMacro, "GET /api/photos",
		`POST /api/jpegs {"file":"2-obverse.dng","profile":"macro"}`, "GET /api/photos",
		`POST /api/jpegs {"file":"4-obverse.dng","profile":"macro"}`, "GET /api/photos")

	// A list that is read again keeps the choices. Without the record the
	// entry for it goes.
	p.pick("saved-photo", "3-obverse.dng")
	if err := os.Remove(filepath.Join(ts.dir, "3-obverse.json")); err != nil {
		t.Fatal(err)
	}
	p.js("window.shownOptions = Array.from(savedPhoto.options)")
	p.js("readSavedPhotos()")
	// The same names leave the options as they are, so an open list stays open.
	if got := p.js("Array.from(savedPhoto.options).every((option, i) => option === shownOptions[i])"); got != "true" {
		t.Error("a list with the same names replaced the photos in the dropdown")
	}
	p.wantText("with the record gone", "saved-line", "No JPEG yet")
	p.wantJPEGChoices("with the record gone", "*Choose a profile\nAs in the photo record (off)\nmacro")
	if got := p.js("savedPhoto.value"); got != `"3-obverse.dng"` {
		t.Errorf("after another list the photo is %s, want it kept", got)
	}

	// Choose a profile is kept too.
	p.pick("saved-photo", "1-obverse.dng")
	p.pick("jpeg-profile", "")
	p.pick("saved-photo", "3-obverse.dng")
	p.wantJPEGChoices("after Choose a profile", "*Choose a profile\nAs in the photo record (off)\nmacro")
}

func TestJPEGQuestions(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	for _, name := range []string{"1-obverse.dng", "2-obverse.dng", "3-obverse.dng"} {
		writeDNG(t, ts.dir, name)
	}
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	saveRecord(t, ts.dir, "2-obverse", record.Record{Profile: levelProfile(0.6)})
	writeFile(t, ts.dir, "3-obverse.jpg", "old JPEG")
	writeFile(t, ts.dir, "3-obverse.json", "{")
	p := openSaved(t, ts)
	p.pick("jpeg-profile", "macro")
	before := folderState(t, ts.dir)

	for _, tt := range []struct {
		file, line, question string
	}{
		{
			"1-obverse.dng",
			"A JPEG without a photo record. coinbench doesn't know what it was made with.",
			"1-obverse.jpg is already there. Replace it with a JPEG made with the profile macro? It has no photo record, so coinbench can't make the old one again.",
		},
		{
			"2-obverse.dng",
			"No JPEG, only a photo record for the profile macro",
			"2-obverse.json, a photo record without its JPEG, is already there. Replace it and make a JPEG with the profile macro?",
		},
		{
			"3-obverse.dng",
			"Its photo record can't be read: 3-obverse.json: jsontext: unexpected EOF after offset 1",
			"3-obverse.jpg is already there. Replace it with a JPEG made with the profile macro? Its photo record can't be read. It is replaced too.",
		},
	} {
		p.pick("saved-photo", tt.file)
		p.wantText(tt.file, "saved-line", tt.line)
		p.pick("jpeg-profile", "macro")
		p.click("make-jpeg")
		p.waitJPEGQuestion(tt.file, tt.question)
	}
	wantState(t, ts.dir, before)

	// Each control closes it.
	for _, change := range []string{
		`savedPhoto.value = "1-obverse.dng"; savedPhoto.dispatchEvent(new Event("input", { bubbles: true }))`,
		`jpegProfile.value = "macro"; jpegProfile.dispatchEvent(new Event("input", { bubbles: true }))`,
		`jpegLevel.value = "0.5"; jpegLevel.dispatchEvent(new Event("input", { bubbles: true }))`,
	} {
		p.click("make-jpeg")
		waitFor(t, "the question", func() bool { return p.jpegQuestion() != "" })
		p.js(change)
		if got := p.jpegQuestion(); got != "" {
			t.Errorf("after %s the question says %q", change, got)
		}
	}
}

func TestBrightness(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	writeDNG(t, ts.dir, "1-obverse.dng")
	writeDNG(t, ts.dir, "2-obverse.dng")
	p := openSaved(t, ts)
	p.pick("saved-photo", "1-obverse.dng")
	p.pick("jpeg-profile", "macro")

	// The browser stops these, and says why.
	for _, text := range []string{"2", "0", "1e"} {
		p.typeLevel(text)
		p.click("make-jpeg")
		if got := p.js(`jpegLevel.validationMessage !== ""`); got != "true" {
			t.Errorf("with %s the field is valid", text)
		}
	}
	p.wantRequests("with brightnesses the field refuses")

	p.typeLevel("0.455")
	p.click("make-jpeg")
	p.waitSavedNote("with a brightness", ts.jpegNote("1-obverse.dng", 0.455))
	p.wantRequests("with a brightness", `POST /api/jpegs {"file":"1-obverse.dng","profile":"macro","jpegLevel":0.455}`, "GET /api/photos")
	if got := p.js("jpegLevel.value"); got != `"0.455"` {
		t.Errorf("after the JPEG the field holds %s, want it kept", got)
	}
	p.pick("saved-photo", "2-obverse.dng")
	if got := p.js("jpegLevel.value"); got != `""` {
		t.Errorf("after another photo the field holds %s, want it empty", got)
	}

	// Enter in the field makes the JPEG once.
	p.typeLevel("1")
	p.pressEnter()
	p.waitSavedNote("after Enter", ts.jpegNote("2-obverse.dng", 1))
	p.wantFocus("after Enter", "jpeg-level")
	p.wantRequests("after Enter", `POST /api/jpegs {"file":"2-obverse.dng","profile":"macro","jpegLevel":1}`, "GET /api/photos")

	// A held Enter doesn't go on to answer the question.
	p.enterKey("keyDown", false)
	p.waitJPEGQuestion("after Enter on a JPEG that is there",
		"2-obverse.jpg is already there. Replace it with a JPEG made with the profile macro, background at 1?")
	p.enterKey("keyDown", true)
	p.enterKey("keyUp", false)
	if got := p.jpegQuestion(); got == "" {
		t.Error("a held Enter closed the question")
	}
	p.wantRequests("after a held Enter", `POST /api/jpegs {"file":"2-obverse.dng","profile":"macro","jpegLevel":1}`, "GET /api/photos")
	p.wantNothingUncaught()
}

// A wheel turn over the field scrolls the page and leaves the number as it is.
func TestWheelOverBrightness(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	writeDNG(t, ts.dir, "1-obverse.dng")
	p := openSaved(t, ts)
	p.pick("saved-photo", "1-obverse.dng")
	p.pick("jpeg-profile", "macro")
	at := p.js(`(() => {
		jpegLevel.scrollIntoView();
		jpegLevel.focus();
		const { x, y, width, height } = jpegLevel.getBoundingClientRect();
		return { x: x + width / 2, y: y + height / 2 };
	})()`)
	for _, delta := range []int{-100, 100, -100} {
		p.input("Input.dispatchMouseEvent", fmt.Sprintf(`{"type": "mouseWheel", "deltaX": 0, "deltaY": %d, %s`, delta, at[1:]))
		if got := p.js("jpegLevel.value"); got != `""` {
			t.Fatalf("after a wheel turn of %d the field holds %s, want it empty", delta, got)
		}
	}
	p.click("make-jpeg")
	p.waitSavedNote("after the wheel", ts.jpegNote("1-obverse.dng", 0.8))
	p.wantRequests("after the wheel", makeWithMacro, "GET /api/photos")
}

func TestJPEGAnswers(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	writeDNG(t, ts.dir, "1-obverse.dng")
	p := openSaved(t, ts)
	p.pick("saved-photo", "1-obverse.dng")
	p.pick("jpeg-profile", "macro")

	for _, tt := range []struct {
		name string
		fake string
		want string
	}{
		{
			"a JPEG without a record",
			`[201, { file: "1-obverse.dng", jpeg: "1-obverse.jpg", folder: "/f", profile: "macro", jpegLevel: 0.5, exposureError: 1.5, large: true, recordError: "1-obverse.json could not be saved: no room" }]`,
			"Made 1-obverse.jpg from 1-obverse.dng in /f, background at 0.5\nWith the profile macro the background was 1.50 stops too dark\n" +
				"Warning: that is a lot. The profile may not match how this photo was taken.\nNo photo record: 1-obverse.json could not be saved: no room",
		},
		{"400", `[400, { error: "bad" }]`, "Not made: bad"},
		{"404", `[404, { error: "gone" }]`, "Not made: gone"},
		{"422", `[422, { error: "clipped", clipped: true }]`, "Not made: clipped"},
		{"500", `[500, { error: "no room" }]`, "Not made: no room"},
		{"no answer", `"throw"`, "coinbench stopped answering. The JPEG may still have been made."},
		{"another job", `[409, { error: "a photo is being taken", running: "capture" }]`, "Not made: a photo is being taken"},
	} {
		p.js(`holdNext("POST /api/jpegs", ` + tt.fake + `); letGo()`)
		p.click("make-jpeg")
		p.waitSavedNote(tt.name, tt.want)
	}
	// Until a status says that the photo is done.
	if got := p.js("makeButton.disabled"); got != "true" {
		t.Error("Make JPEG is enabled after an answer that names another job")
	}
	p.passTime(time.Second)
	if got := p.js(`Array.from(savedNote.querySelectorAll(".warning"), (line) => line.textContent).join()`); got != `""` {
		t.Errorf("the last note has warnings %s", got)
	}
	p.js(`holdNext("POST /api/jpegs", [201, { file: "f", jpeg: "j", folder: "/f", profile: "p", jpegLevel: 1, exposureError: 1, large: true }]); letGo()`)
	p.click("make-jpeg")
	waitFor(t, "the warning", func() bool {
		return p.js(`savedNote.querySelector(".warning")?.textContent ?? ""`) == `"Warning: that is a lot. The profile may not match how this photo was taken."`
	})
	p.wantNothingUncaught()
}

// The note is written for each JPEG, so a screen reader reads each answer.
func TestSameJPEGTwice(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	writeDNG(t, ts.dir, "1-obverse.dng")
	p := openSaved(t, ts)
	p.js(`window.noteTexts = [];
		new MutationObserver(() => noteTexts.push(savedNote.textContent)).observe(savedNote, { childList: true });`)
	p.pick("saved-photo", "1-obverse.dng")
	p.pick("jpeg-profile", "macro")
	p.click("make-jpeg")
	p.waitSavedNote("after the first JPEG", ts.jpegNote("1-obverse.dng", 0.8))
	p.click("make-jpeg")
	waitFor(t, "the question", func() bool { return p.jpegQuestion() != "" })
	p.click("jpeg-replace")
	p.waitSavedNote("after the second JPEG", ts.jpegNote("1-obverse.dng", 0.8))
	made := strings.ReplaceAll(ts.jpegNote("1-obverse.dng", 0.8), "\n", "")
	got := unquote(t, p.js(`noteTexts.filter((text) => text !== "").join("\n")`))
	if want := strings.Join([]string{"Making the JPEG", made, "Making the JPEG", "Making the JPEG", made}, "\n"); got != want {
		t.Errorf("the note said\n%s\nwant\n%s", got, want)
	}
}

func TestTwoFilesWithOneName(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	writeDNG(t, ts.dir, "1-obverse.dng")
	writeFile(t, ts.dir, "1-obverse.png", "a PNG")
	writeDNG(t, ts.dir, "2-obverse.dng")
	writeFile(t, ts.dir, "2-obverse.png", "a PNG")
	writeFile(t, ts.dir, "2-obverse.tif", "a TIFF")
	p := openSaved(t, ts)
	p.pick("jpeg-profile", "macro")
	before := folderState(t, ts.dir)

	const two = "1-obverse.dng and 1-obverse.png have the same name. Move one away."
	p.pick("saved-photo", "1-obverse.png")
	p.wantText("with two files", "saved-line", two)
	p.click("make-jpeg")
	p.waitSavedNote("with two files", "Not made: "+two)
	p.pick("saved-photo", "2-obverse.tif")
	p.wantText("with three files", "saved-line", "2-obverse.dng, 2-obverse.png and 2-obverse.tif have the same name. Move one away.")
	p.click("make-jpeg")
	p.waitSavedNote("with three files", "Not made: 2-obverse.dng, 2-obverse.png and 2-obverse.tif have the same name. Move one away.")
	wantState(t, ts.dir, before)
}

// When coinbench comes back, the list is read again and the question is gone.
func TestSavedBoxComesBack(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	writeDNG(t, ts.dir, "1-obverse.dng")
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	p := openSaved(t, ts)
	p.pick("saved-photo", "1-obverse.dng")
	p.pick("jpeg-profile", "macro")
	p.click("make-jpeg")
	waitFor(t, "the question", func() bool { return p.jpegQuestion() != "" })

	p.js(`holdNext("GET /api/status", "throw"); letGo()`)
	p.passTime(time.Second)
	if got := p.shown("saved"); got != "false" {
		t.Fatalf("without an answer the box shows: %s, want false", got)
	}
	writeDNG(t, ts.dir, "2-obverse.dng")
	p.requests()
	p.passTime(time.Second)
	waitFor(t, "the list", func() bool {
		return p.js(`Array.from(savedPhoto.options, (option) => option.value).join()`) == `",1-obverse.dng,2-obverse.dng"`
	})
	if got := p.shown("saved"); got != "true" {
		t.Errorf("when coinbench answers again the box shows: %s, want true", got)
	}
	if got := p.jpegQuestion(); got != "" {
		t.Errorf("when the box comes back the question says %q", got)
	}
	if got := p.js(`requests.includes("GET /api/photos")`); got != "true" {
		t.Error("the list was not read when the box came back")
	}
	p.wantNothingUncaught()
}

func TestSavedPhotoListFails(t *testing.T) {
	t.Parallel()
	ts := startServer(t, openFails)
	p := openSaved(t, ts)
	p.wantText("without a folder", "saved-line", "No saved photos in "+ts.dir)
	if got := p.js("makeButton.disabled"); got != "true" {
		t.Error("Make JPEG is enabled without photos")
	}

	writeFile(t, filepath.Dir(ts.dir), filepath.Base(ts.dir), "a file")
	p.js("readSavedPhotos()")
	if got := p.text("saved-line"); !strings.HasPrefix(got, "The saved photos can't be read: can't read "+ts.dir) {
		t.Errorf("with a file for the folder the line says %q", got)
	}
	p.js(`holdNext("GET /api/photos", "throw"); letGo()`)
	p.js("readSavedPhotos()")
	p.wantText("without an answer", "saved-line", "The saved photos can't be read: coinbench stopped answering")
	if got := p.js("makeButton.disabled"); got != "true" {
		t.Error("Make JPEG is enabled without a list")
	}
	p.wantNothingUncaught()

	// A page whose first list fails starts as any other.
	fresh := openSaved(t, ts)
	if got := fresh.text("saved-line"); !strings.HasPrefix(got, "The saved photos can't be read") {
		t.Errorf("with a list that failed from the start the line says %q", got)
	}
	fresh.wantJPEGChoices("with a list that failed from the start", "*Choose a profile\nAs in the photo record (off)")
}

// cameraWithPhoto starts a server on a camera, with 1-obverse.dng and an old
// JPEG of it, and opens the page with macro chosen for it.
func cameraWithPhoto(t *testing.T) (*page, *testServer, *photoCamera) {
	t.Helper()
	cam := newPhotoCamera()
	cam.data = testPhoto(0.4, 0.4, 0.4).DNG()
	ts := savedServer(t, cam)
	writeDNG(t, ts.dir, "1-obverse.dng")
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	p := openWatching(t, ts)
	p.countRequests()
	p.pick("saved-photo", "1-obverse.dng")
	p.pick("jpeg-profile", "macro")
	return p, ts, cam
}

func TestReplaceWithACamera(t *testing.T) {
	t.Parallel()
	p, ts, cam := cameraWithPhoto(t)
	p.focusOn("make-jpeg")
	p.pressEnter()
	waitFor(t, "the question", func() bool { return p.jpegQuestion() != "" })
	p.focusOn("jpeg-replace")
	p.pressEnter()
	p.waitSavedNote("after Replace it", ts.jpegNote("1-obverse.dng", 0.8))
	p.wantFocus("after Replace it", "make-jpeg")

	p.holdEnter()
	waitFor(t, "the question", func() bool { return p.jpegQuestion() != "" })
	p.wantRequests("after a held Enter", makeWithMacro, "GET /api/photos",
		`POST /api/jpegs {"file":"1-obverse.dng","profile":"macro","replace":true}`, "GET /api/photos",
		makeWithMacro, "GET /api/photos")
	cam.wantPhotos(t, 0)
}

func TestPageDuringItsJPEG(t *testing.T) {
	t.Parallel()
	p, ts, _ := cameraWithPhoto(t)
	p.js(`holdNext("POST /api/jpegs", [201, { file: "1-obverse.dng", jpeg: "1-obverse.jpg", folder: "/f", profile: "macro", jpegLevel: 0.8, exposureError: 0 }])`)
	p.click("make-jpeg")
	p.wantText("during the JPEG", "saved-note", "Making the JPEG")
	p.wantDisabled("during the JPEG", allDisabled)
	if got := p.js("makeButton.disabled"); got != "true" {
		t.Error("Make JPEG is enabled during the JPEG")
	}
	// A status that names the job is about this page's own.
	if _, ok := ts.server.begin(jpegJob); !ok {
		t.Fatal("the slot is taken")
	}
	p.passTime(time.Second)
	p.wantPhotoNote("with the status during the JPEG", "")
	ts.server.end()
	p.js("letGo()")
	p.waitSavedNote("after the JPEG", "Made 1-obverse.jpg from 1-obverse.dng in /f, background at 0.8\nWith the profile macro the background was on target")
	p.passTime(time.Second)
	p.wantDisabled("after the JPEG", "")
	p.wantPhotoNote("after the JPEG", "")
}

func TestStatusFromBeforeTheJPEG(t *testing.T) {
	t.Parallel()
	p, ts, _ := cameraWithPhoto(t)
	if _, ok := ts.server.begin(jpegJob); !ok {
		t.Fatal("the slot is taken")
	}
	p.js(`holdNext("GET /api/status")`)
	p.startTime(time.Second)
	waitFor(t, "the status", func() bool {
		return strings.Contains(p.js("requests.join()"), "GET /api/status")
	})
	ts.server.end()
	p.pick("saved-photo", "1-obverse.dng")
	p.click("make-jpeg")
	waitFor(t, "the question", func() bool { return p.jpegQuestion() != "" })
	// The status says that a JPEG is being made, but the answer came after it.
	p.js("letGo()")
	waitFor(t, "the update", func() bool {
		return p.js("timers.size") == "2"
	})
	p.wantPhotoNote("after a status from before the answer", "")
	p.wantDisabled("after a status from before the answer", "")
}

func TestAnotherPagesJPEG(t *testing.T) {
	t.Parallel()
	p, ts, cam := cameraWithPhoto(t)
	if _, ok := ts.server.begin(jpegJob); !ok {
		t.Fatal("the slot is taken")
	}
	p.passTime(time.Second)
	p.wantPhotoNote("during another page's JPEG", "A JPEG is being made")
	p.wantDisabled("during another page's JPEG", allDisabled)
	if got := p.js(`[makeButton.disabled, document.getElementById("jpeg-replace").disabled, jpegKeep.disabled].join()`); got != `"true,true,true"` {
		t.Errorf("during another page's JPEG Make JPEG and the question's buttons are disabled: %s, want all", got)
	}
	// Another page's photo right after its JPEG.
	ts.server.end()
	if _, ok := ts.server.begin(captureJob); !ok {
		t.Fatal("the slot is taken")
	}
	p.passTime(time.Second)
	p.wantPhotoNote("during another page's photo after its JPEG", "A photo is being taken")
	ts.server.end()
	p.passTime(time.Second)
	p.wantPhotoNote("after another page's JPEG", "")
	p.wantDisabled("after another page's JPEG", "")
	if got := p.js("makeButton.disabled"); got != "false" {
		t.Error("Make JPEG is disabled after another page's JPEG")
	}

	// A photo of this page joins the list.
	p.typeID("2")
	p.click("take-photo")
	waitFor(t, "the photo", func() bool { return strings.HasPrefix(p.photoNote(), "Saved") })
	if got := p.js(`Array.from(savedPhoto.options, (option) => option.value).join()`); got != `",1-obverse.dng,2-obverse.dng"` {
		t.Errorf("after a photo the list has %s", got)
	}
	if got := p.js("savedPhoto.value"); got != `"1-obverse.dng"` {
		t.Errorf("after a photo the chosen photo is %s, want it kept", got)
	}
	cam.wantPhotos(t, 1)
}

// A page that pauses during another page's JPEG doesn't write the photo that
// follows it, and still empties the note after both.
func TestAnotherPagesJobsWhilePaused(t *testing.T) {
	t.Parallel()
	p, ts, _ := cameraWithPhoto(t)
	if _, ok := ts.server.begin(jpegJob); !ok {
		t.Fatal("the slot is taken")
	}
	p.passTime(time.Second)
	p.wantPhotoNote("during another page's JPEG", "A JPEG is being made")
	p.passTime(idleLimit)
	ts.server.end()
	if _, ok := ts.server.begin(captureJob); !ok {
		t.Fatal("the slot is taken")
	}
	p.passTime(time.Second)
	p.wantPhotoNote("on a paused page during another page's photo", "A JPEG is being made")
	ts.server.end()
	p.passTime(time.Second)
	p.wantPhotoNote("on a paused page after both", "")
}

func TestProfilesForTheJPEG(t *testing.T) {
	t.Parallel()
	p, ts, _ := cameraWithPhoto(t)
	saveRecord(t, ts.dir, "1-obverse", record.Record{Profile: levelProfile(0.6)})
	writeDNG(t, ts.dir, "2-obverse.dng")
	p.js("readSavedPhotos()")

	// Both dropdowns get a new profile, but not above the entry for the record.
	for _, name := range []string{"-a", "record"} {
		p.typeName(name)
		p.click("create")
		p.waitProfileNote("after Create", madeNote(name))
	}
	p.waitOptions("None, plain JPEG\n-a\nmacro\nrecord")
	p.wantJPEGChoices("after Create", "Choose a profile\nAs in the photo record\n-a\n*macro\nrecord")

	// The profile named record is not the record.
	p.pick("saved-photo", "2-obverse.dng")
	p.pick("jpeg-profile", "record")
	p.click("make-jpeg")
	waitFor(t, "the answer", func() bool { return strings.HasPrefix(p.savedNote(), "Not made") })
	p.pick("saved-photo", "1-obverse.dng")
	p.click("make-jpeg")
	waitFor(t, "the question", func() bool { return p.jpegQuestion() != "" })
	p.wantRequests("with record and the record", "GET /api/photos", `POST /api/profiles {"name":"-a"}`, `POST /api/profiles {"name":"record"}`,
		`POST /api/jpegs {"file":"2-obverse.dng","profile":"record"}`, "GET /api/photos",
		`POST /api/jpegs {"file":"1-obverse.dng"}`, "GET /api/photos")

	// The kept profile is deleted.
	p.pick("saved-photo", "2-obverse.dng")
	p.wantJPEGChoices("before the delete", "Choose a profile\nAs in the photo record (off)\n-a\nmacro\n*record")
	p.js(`holdNext("POST /api/jpegs", [409, { error: "there", exists: "2-obverse.jpg" }]); letGo()`)
	p.click("make-jpeg")
	waitFor(t, "the question", func() bool { return p.jpegQuestion() != "" })
	for _, name := range []string{"record", "-a"} {
		p.chooseProfile(name)
		p.click("delete-profile")
		p.click("delete")
		p.waitProfileNote("after Delete it", "Deleted the profile "+name)
	}
	p.wantJPEGChoices("after the delete", "*Choose a profile\nAs in the photo record (off)\nmacro")
	if got := p.jpegQuestion(); got != "" {
		t.Errorf("after the delete of its profile the question says %q", got)
	}
	p.pick("saved-photo", "1-obverse.dng")
	p.wantJPEGChoices("with a record after the delete", "Choose a profile\n*As in the photo record\nmacro")
	p.pick("saved-photo", "2-obverse.dng")
	p.wantJPEGChoices("without a record after the delete", "*Choose a profile\nAs in the photo record (off)\nmacro")
	p.waitOptions("None, plain JPEG\nmacro")
}

// A JPEG with the color saved with the profile has a warning in place of the
// line about the exposure.
func TestJPEGWithTheSavedColor(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	writeFile(t, ts.dir, "1-obverse.dng", string(testPhoto(1, 1, 1).DNG()))
	saveRecord(t, ts.dir, "1-obverse", record.Record{
		Profile: adjustProfile(),
		Adjust:  1,
	})
	writeDNG(t, ts.dir, "2-obverse.dng")
	saveRecord(t, ts.dir, "2-obverse", record.Record{
		Profile: adjustProfile(),
		Adjust:  1,
	})
	p := openSaved(t, ts)
	p.pick("saved-photo", "1-obverse.dng")
	p.pick("jpeg-profile", "/record")
	// The record is there without its JPEG.
	p.click("make-jpeg")
	waitFor(t, "the question", func() bool { return p.jpegQuestion() != "" })
	p.click("jpeg-replace")
	// The background is white, not at the level.
	p.waitSavedNote("with the saved color", fmt.Sprintf("Made 1-obverse.jpg from 1-obverse.dng in %s\n"+
		"Warning: the adjustment clipped the background. The JPEG has the color that was saved with the profile, and its brightness could not be checked.", ts.dir))

	// Not clipped, the background is measured.
	p.pick("saved-photo", "2-obverse.dng")
	p.pick("jpeg-profile", "/record")
	p.click("make-jpeg")
	waitFor(t, "the question", func() bool { return p.jpegQuestion() != "" })
	p.click("jpeg-replace")
	p.waitSavedNote("not clipped", fmt.Sprintf("Made 2-obverse.jpg from 2-obverse.dng in %s, background at 0.4\n"+
		"With the profile macro the background was 1.00 stop too dark\nWarning: that is a lot. The profile may not match how this photo was taken.", ts.dir))
}
