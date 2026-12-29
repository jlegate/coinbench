package web

import (
	"math"
	"strings"
	"testing"

	"github.com/jlegate/coinbench/internal/record"
)

// resize gives the page's window this size.
func (p *page) resize(width, height int) {
	p.t.Helper()
	p.call("Emulation.setDeviceMetricsOverride", map[string]any{
		"width":             width,
		"height":            height,
		"deviceScaleFactor": 1,
		"mobile":            false,
	}, nil)
}

func TestPictureFitsTheWindow(t *testing.T) {
	t.Parallel()
	p, fake := watchingPage(t)
	for _, size := range []struct{ width, height int }{
		{1826, 965},
		{1920, 600},
		{1200, 1000},
		{1120, 700}, // the narrowest with the controls beside the picture
	} {
		p.resize(size.width, size.height)
		p.js(`scrollTo(0, 0)`)
		view, controls := p.box("frame"), p.box("controls")
		if view.X < controls.X+controls.Width {
			t.Errorf("at %v the picture starts at %v, on the controls that end at %v", size, view.X, controls.X+controls.Width)
		}
		if view.Y < 0 || view.Y+view.Height > float64(size.height) || view.X+view.Width > float64(size.width) {
			t.Errorf("at %v the picture is at %+v, not all in the window", size, view)
		}
		// Not distorted, and the box has the picture's size.
		if ratio := view.Width / view.Height; math.Abs(ratio-1.5) > 0.01 {
			t.Errorf("at %v the picture is %.3f times as wide as high, want 1.5", size, ratio)
		}
		p.wantWindow("after a resize", 0, 0, 1, 1)
		if got := p.js(`document.documentElement.scrollWidth <= innerWidth`); got != "true" {
			t.Errorf("at %v the page is wider than its window", size)
		}
	}
	// A click still finds its place when the window's height sets the size.
	p.resize(1920, 600)
	p.clickAt(0.31, 0.62)
	p.waitMagnified(fake, 5, 0.21, 0.52, "5x")
}

func TestNarrowWindowStacksThePicture(t *testing.T) {
	t.Parallel()
	p, _ := watchingPage(t)
	p.resize(1119, 900)
	view, controls := p.box("frame"), p.box("controls")
	if view.Y < controls.Y+controls.Height {
		t.Errorf("the picture starts at %v, want it below the controls that end at %v", view.Y, controls.Y+controls.Height)
	}
	if view.X != controls.X {
		t.Errorf("the picture starts at %v from the left, want %v like the controls", view.X, controls.X)
	}
}

func TestLongProfileNameFits(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	long := sideProfile()
	long.Name = strings.Repeat("longname", 25)
	p, _ := profilesPage(t, cam, long)
	p.typeID("1")
	p.chooseProfile(long.Name)
	p.nudge("Shutter darker")
	p.click("take-photo")
	waitFor(t, "the photo", func() bool { return strings.HasPrefix(p.photoNote(), "Saved") })
	p.click("take-photo")
	p.waitQuestion()
	p.click("delete-profile")
	p.js(`
		profileNote.textContent = profile.value;
		showNote(photoNote, "Taken with shutter 1/45, but " + profile.value + " uses 1/30.");`)
	for _, size := range []struct{ width, height int }{
		{1826, 965},
		{360, 800},
	} {
		p.resize(size.width, size.height)
		wide := p.js(`(() => {
			const { right } = document.getElementById("controls").getBoundingClientRect();
			return ["profiles", "profile", "delete-profile", "delete-question", "delete-question-text", "delete", "keep-profile",
				"new-profile", "new-name", "create", "profile-note", "photo", "differs-note", "set-profile", "question-text", "photo-note"].filter((id) => {
				const element = document.getElementById(id);
				return !element.checkVisibility() || element.getBoundingClientRect().right > right || element.scrollWidth > element.clientWidth && element.clientWidth > 0;
			}).join();
		})()`)
		if wide != `""` {
			t.Errorf("at %v these don't show or don't fit: %s", size, wide)
		}
	}
}

func TestNotesBelowTakePhoto(t *testing.T) {
	t.Parallel()
	cam := newPhotoCamera()
	p, _ := profilesPage(t, cam, sideProfile())
	p.chooseProfile("side")
	for _, size := range []struct{ width, height int }{
		{1826, 965},
		{773, 1000},
	} {
		p.resize(size.width, size.height)
		empty := p.box("photo").Height
		p.nudge("Shutter darker")
		p.js(`adjustmentNote.textContent = "The adjustment is back."; slowNote.textContent = "The shutter is slow."`)
		above := p.box("take-photo")
		for _, id := range []string{"adjustment-note", "slow-note", "differs-note", "set-profile"} {
			box := p.box(id)
			if box.Y < above.Y+above.Height {
				t.Errorf("at %v %s starts at %v, want it below %v", size, id, box.Y, above.Y+above.Height)
			}
			if left := p.box("adjustment-note").X; box.X != left {
				t.Errorf("at %v %s starts at %v from the left, want %v like the first note", size, id, box.X, left)
			}
			above = box
		}
		p.js(`adjustmentNote.textContent = ""; slowNote.textContent = ""`)
		p.nudge("Shutter brighter")
		if got := p.box("photo").Height; got != empty {
			t.Errorf("at %v the box is %v high without the notes, want %v as before", size, got, empty)
		}
	}
}

// The adjustment is in the row of the coin id, the sides and "Take photo", and
// its label stays with it where the row wraps.
func TestAdjustmentInTheRow(t *testing.T) {
	t.Parallel()
	p, _ := profilesPage(t, newPhotoCamera(), adjustProfile())
	p.chooseProfile("macro")
	// Only the label and the dropdown, and nothing shown as a block that
	// would put "Take photo" on a line of its own.
	got := unquote(t, p.js(`(() => {
		const group = document.getElementById("side").nextElementSibling;
		const shown = [group, ...group.children].map((e) => e.tagName + " " + getComputedStyle(e).display);
		return shown.join() + "|" + group.nextElementSibling.id;
	})()`))
	if want := "SPAN inline,LABEL inline,SELECT inline-block|take-photo"; got != want {
		t.Errorf("between the sides and Take photo the box has %q, want %q", got, want)
	}
	for _, size := range []struct{ width, height int }{
		{1826, 965},
		{773, 1000},
		{360, 800},
	} {
		p.resize(size.width, size.height)
		var label box
		p.jsInto(&label, `(() => {
			const { x, y, width, height } = adjustment.labels[0].getBoundingClientRect();
			return { x, y, width, height };
		})()`)
		dropdown, photo := p.box("adjustment"), p.box("photo")
		if middle := label.Y + label.Height/2; middle < dropdown.Y || middle > dropdown.Y+dropdown.Height || label.X+label.Width > dropdown.X {
			t.Errorf("at %v the label is at %+v, not on the line before the dropdown at %+v", size, label, dropdown)
		}
		if label.X < photo.X || dropdown.X+dropdown.Width > photo.X+photo.Width {
			t.Errorf("at %v the label at %+v and the dropdown at %+v are not inside the box at %+v", size, label, dropdown, photo)
		}
	}
	// With room, Take photo is on the dropdown's line.
	p.resize(1826, 965)
	dropdown, take := p.box("adjustment"), p.box("take-photo")
	if middle := take.Y + take.Height/2; middle < dropdown.Y || middle > dropdown.Y+dropdown.Height {
		t.Errorf("Take photo is at %+v, not on the line of the dropdown at %+v", take, dropdown)
	}

	// While it is empty, the status line takes no room.
	shown := p.box("photo").Height
	p.js(`adjustmentNote.style.display = "none"`)
	if without := p.box("photo").Height; shown != without {
		t.Errorf("the box is %v high with the empty status line, want %v as without it", shown, without)
	}
}

// Each row of the box "Profile" starts at its left edge, and nothing is beside
// the question. Without the question and the note there is no gap for them.
func TestProfileBoxRows(t *testing.T) {
	t.Parallel()
	p, _ := profilesPage(t, newPhotoCamera(), sideProfile())
	p.chooseProfile("side")
	for _, size := range []struct{ width, height int }{
		{1826, 965},
		{773, 1000},
		{360, 800},
	} {
		p.resize(size.width, size.height)
		before := p.box("profiles").Height
		below := p.box("photo").Y
		p.click("delete-profile")
		left := p.box("new-profile").X
		above := p.box("delete-profile")
		for _, row := range [][]string{
			{"delete-question-text"},
			{"delete", "keep-profile"},
			{"new-name", "create"},
		} {
			for _, id := range row {
				if box := p.box(id); box.Y < above.Y+above.Height {
					t.Errorf("at %v %s starts at %v, want it below %v", size, id, box.Y, above.Y+above.Height)
				}
			}
			first, last := p.box(row[0]), p.box(row[len(row)-1])
			if middle := last.Y + last.Height/2; middle < first.Y || middle > first.Y+first.Height {
				t.Errorf("at %v %s is not on the line of %s", size, row[len(row)-1], row[0])
			}
			above = first
		}
		for _, id := range []string{"delete-question-text", "delete"} {
			if box := p.box(id); box.X != left {
				t.Errorf("at %v %s starts at %v from the left, want %v", size, id, box.X, left)
			}
		}
		p.js(`profileNote.textContent = "A note."`)
		if note := p.box("profile-note"); p.box("photo").Y < note.Y+note.Height || note.Height == 0 {
			t.Errorf("at %v the note is at %+v, not between the boxes", size, note)
		}
		p.js(`profileNote.textContent = ""`)
		p.click("keep-profile")
		if got := p.box("profiles").Height; got != before {
			t.Errorf("at %v the box is %v high without the question, want %v as before", size, got, before)
		}
		if got := p.box("photo").Y; got != below {
			t.Errorf("at %v the next box starts at %v without the note, want %v as before", size, got, below)
		}
		if profiles := p.box("profiles"); below-profiles.Y-profiles.Height > 16 {
			t.Errorf("at %v there is a gap of %v below the box", size, below-profiles.Y-profiles.Height)
		}
	}
}

// The layout's "display: grid" must not show a box that is hidden.
func TestWideWindowKeepsHiddenBoxesHidden(t *testing.T) {
	t.Parallel()
	p, _ := watchingPage(t)
	p.resize(1826, 965)
	p.js(`document.getElementById("exposure").hidden = true`)
	if got := p.js(`document.getElementById("exposure").checkVisibility()`); got != "false" {
		t.Error("the hidden exposure box shows")
	}
	if got := p.js(`jpegQuestion.checkVisibility()`); got != "false" {
		t.Error("the hidden question about a JPEG shows")
	}
}

// Without a camera, so the box "Saved photos" is the only one.
func TestLongFileNameFits(t *testing.T) {
	t.Parallel()
	ts := savedServer(t, nil)
	long := testProfile()
	long.Name = strings.Repeat("longname", 25)
	ts.saveProfile(t, long)
	file := long.Name + "-obverse.dng"
	writeDNG(t, ts.dir, file)
	writeFile(t, ts.dir, long.Name+"-obverse.jpg", "old JPEG")
	// So the line under Photo names the profile.
	saveRecord(t, ts.dir, long.Name+"-obverse", record.Record{Profile: long})
	p := openPage(t, ts)
	p.pick("saved-photo", file)
	p.pick("jpeg-profile", long.Name)
	p.click("make-jpeg")
	waitFor(t, "the question", func() bool { return p.jpegQuestion() != "" })
	p.js(`showNote(savedNote, "Made ` + long.Name + `.jpg from ` + file + `")`)
	rows := []string{"saved-photo", "saved-line", "jpeg-profile", "jpeg-level", "jpeg-level-hint", "make-jpeg", "jpeg-question-text", "jpeg-replace"}
	for _, size := range []struct{ width, height int }{
		{1826, 965},
		{400, 800},
	} {
		p.resize(size.width, size.height)
		wide := p.js(`(() => {
			const { right } = document.getElementById("controls").getBoundingClientRect();
			return ["saved", "saved-photo", "saved-line", "jpeg-profile", "jpeg-question-text", "saved-note"].filter((id) => {
				const element = document.getElementById(id);
				return !element.checkVisibility() || element.getBoundingClientRect().right > right || element.scrollWidth > element.clientWidth && element.clientWidth > 0;
			}).join();
		})()`)
		if wide != `""` {
			t.Errorf("at %v these don't show or don't fit: %s", size, wide)
		}
		if got := p.js(`document.documentElement.scrollWidth <= innerWidth`); got != "true" {
			t.Errorf("at %v the page is wider than its window", size)
		}
		// Each control is below the one before it.
		above := p.box("saved-photo")
		for _, id := range rows[1:] {
			box := p.box(id)
			if box.Y < above.Y+above.Height {
				t.Errorf("at %v %s starts at %v, want it below %v", size, id, box.Y, above.Y+above.Height)
			}
			above = box
		}
	}
}

// The group "Sampling region" fits in the box beside the picture and in a
// narrow window, with two fields to a line and the result open, with the
// checkbox and the warning.
func TestRegionGroupFits(t *testing.T) {
	t.Parallel()
	p, _, _ := selectPage(t, stepRight(0.5))
	p.click("set-region")
	p.typeField("region-x", "15")
	p.nudge("Shutter darker")
	p.click("measure")
	p.waitProfileNote("after Measure", measuredNote)
	p.typeField("region-target", "0.6")
	// The tallest result: the box ticked beside another target than the photo's green.
	p.click("save-settings")
	if got := p.js(`keepTarget.textContent !== ""`); got != "true" {
		t.Fatalf("the line about the target is empty")
	}
	for _, size := range []struct{ width, height int }{
		{1826, 965},
		{360, 800},
	} {
		p.resize(size.width, size.height)
		wide := p.js(`(() => {
			const { right } = document.getElementById("controls").getBoundingClientRect();
			return ["profiles", "region-text", "target-text", "set-region", "region-group", "region-hint", "region-fields", "region-x", "region-y", "region-w", "region-h",
				"measure", "region-values", "region-target", "use-green", "green-note", "region-jpeg-level", "region-numbers-hint", "target-warning",
				"save-settings-label", "keep-target", "save-region", "cancel-region"].filter((id) => {
				const element = document.getElementById(id);
				if (id === "set-region") {
					return element.checkVisibility();
				}
				return !element.checkVisibility() || element.getBoundingClientRect().right > right || element.scrollWidth > element.clientWidth && element.clientWidth > 0;
			}).join();
		})()`)
		if wide != `""` {
			t.Errorf("at %v these don't show, don't fit or show while selecting: %s", size, wide)
		}
		if got := p.js(`document.documentElement.scrollWidth <= innerWidth`); got != "true" {
			t.Errorf("at %v the page is wider than its window", size)
		}
		// Two fields to a line, and the buttons below them, each on a line of its own.
		x, y, w, h := p.box("region-x"), p.box("region-y"), p.box("region-w"), p.box("region-h")
		if y.Y != x.Y || h.Y != w.Y || w.Y < x.Y+x.Height || y.X <= x.X+x.Width || w.X != x.X {
			t.Errorf("at %v the fields are at %+v, %+v, %+v and %+v, want Left and Top on one line, Width and Height below them", size, x, y, w, h)
		}
		if text, target := p.box("region-text"), p.box("target-text"); target.Y < text.Y+text.Height {
			t.Errorf("at %v the target's line starts at %v, want it below %v", size, target.Y, text.Y+text.Height)
		}
		above := h
		for _, id := range []string{"measure", "region-values", "region-target", "use-green", "green-note", "region-jpeg-level",
			"region-numbers-hint", "target-warning", "save-settings-label", "save-region", "cancel-region"} {
			box := p.box(id)
			if box.Y < above.Y+above.Height {
				t.Errorf("at %v %s starts at %v, want it below %v", size, id, box.Y, above.Y+above.Height)
			}
			above = box
		}
	}
}
