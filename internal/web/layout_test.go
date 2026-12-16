package web

import (
	"math"
	"testing"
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

// The layout's "display: grid" must not show a box that is hidden.
func TestWideWindowKeepsHiddenBoxesHidden(t *testing.T) {
	t.Parallel()
	p, _ := watchingPage(t)
	p.resize(1826, 965)
	p.js(`document.getElementById("exposure").hidden = true`)
	if got := p.js(`document.getElementById("exposure").checkVisibility()`); got != "false" {
		t.Error("the hidden exposure box shows")
	}
}
