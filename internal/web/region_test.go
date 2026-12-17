package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jlegate/coinbench/internal/calibrate"
	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/raw"
	"github.com/jlegate/coinbench/internal/raw/rawtest"
)

// regionPhoto is a dark coin on a background, large enough for the tiles of
// Unevenness() in regions of a few percent. The coin is from x 0.3125 to 0.6875
// and y 0.25 to 0.75. light can be nil.
func regionPhoto(light func(x, y float64) float64) rawtest.Photo {
	return rawtest.Photo{
		Width:      640,
		Height:     480,
		Background: [3]float64{0.3, 0.4, 0.35},
		Coin:       [3]float64{0.05, 0.04, 0.03},
		Light:      light,
	}
}

// Regions of a regionPhoto. clean is on bare background, from pixel 16 to 80
// across, so its tiles are 8 pixels wide.
var (
	clean      = profile.Region{X: 0.025, Y: 0.75, W: 0.1, H: 0.2}
	besideCoin = profile.Region{X: 0.2, Y: 0.4, W: 0.1, H: 0.2}
	// besideCoin moved 4% to the right, onto the coin's edge.
	onCoinEdge = profile.Region{X: 0.24, Y: 0.4, W: 0.1, H: 0.2}
	// Right of background, where brighterRight() is brighter.
	rightOfBackground = profile.Region{X: 0.15, Y: 0.3, W: 0.1, H: 0.4}
)

// brighterRight is light that gets brighter in a straight line to the right.
func brighterRight(x, y float64) float64 {
	return 1 + 2*x
}

// stepRight is light that is right times as bright from x 0.14 on, which lies
// between background and rightOfBackground.
func stepRight(right float64) func(x, y float64) float64 {
	return func(x, y float64) float64 {
		if x < 0.14 {
			return 1
		}
		return right
	}
}

// curvedAcross returns light that is brightest at the edges of r and dimmest
// in its middle, so that Unevenness() of r is about stops. It works for regions
// whose tiles are 8 pixels wide.
func curvedAcross(r profile.Region, stops float64) func(x, y float64) float64 {
	// A plane through the tiles of 1 + k*u*u, with u from -0.5 to 0.5 across r,
	// has the largest distance at the edge tiles. Their u*u averages edge, and
	// all tiles together average mean. Both include the spread of the 8 pixels
	// in a tile, 63/12 in pixels squared.
	const spread = 63.0 / 12 / (64 * 64)
	const edge = 3.5*3.5/64 + spread
	const mean = 42.0/8/64 + spread
	ratio := math.Exp2(stops)
	k := (ratio - 1) / (edge - mean*ratio)
	return func(x, y float64) float64 {
		u := (x-r.X)/r.W - 0.5
		return 1 + k*u*u
	}
}

// startMeasuring returns a server with the profile p and a camera that takes
// photo.
func startMeasuring(t *testing.T, photo rawtest.Photo, p profile.Profile) (*testServer, *photoCamera) {
	t.Helper()
	cam := newPhotoCamera()
	cam.data = photo.DNG()
	ts := startConnected(t, cam)
	ts.saveProfile(t, p)
	return ts, cam
}

// measureAnswer is a decoded answer to a measurement.
type measureAnswer struct {
	code int
	body string

	Error       string         `json:"error"`
	Running     string         `json:"running"`
	Measurement string         `json:"measurement"`
	Refused     string         `json:"refused"`
	Region      profile.Region `json:"region"`
	Red         *float64       `json:"red"`
	Green       *float64       `json:"green"`
	Blue        *float64       `json:"blue"`
	Uneven      *float64       `json:"uneven"`
	CarryOver   *carryOver     `json:"carryOver"`
	AF          bool           `json:"af"`
	Differs     []difference   `json:"differs"`
}

func (ts *testServer) measureBody(t *testing.T, name, body string) measureAnswer {
	t.Helper()
	resp, got := ts.send(t, "POST", "/api/profiles/"+name+"/measurements", body, nil)
	a := measureAnswer{
		code: resp.StatusCode,
		body: strings.TrimSpace(got),
	}
	if err := json.Unmarshal([]byte(got), &a); err != nil {
		t.Fatalf("the answer %d %q is not JSON: %v", a.code, got, err)
	}
	return a
}

func (ts *testServer) measure(t *testing.T, name string, r profile.Region) measureAnswer {
	t.Helper()
	return ts.measureBody(t, name, mustJSON(t, r))
}

// mustPass checks that a passed and returns its id.
func (a measureAnswer) mustPass(t *testing.T) string {
	t.Helper()
	if a.code != http.StatusOK || a.Measurement == "" || a.Refused != "" {
		t.Fatalf("got %d %s, want 200 with a measurement", a.code, a.body)
	}
	return a.Measurement
}

// wantRefused checks that a was refused for a reason that has want in it.
func (a measureAnswer) wantRefused(t *testing.T, want string) {
	t.Helper()
	if a.code != http.StatusOK || !strings.Contains(a.Refused, want) || strings.Contains(a.body, "measurement") {
		t.Errorf("got %d %s, want 200, refused with %q and no measurement", a.code, a.body, want)
	}
}

// wantError checks a failure with an error that starts with want.
func (a measureAnswer) wantError(t *testing.T, code int, want string) {
	t.Helper()
	if a.code != code || !strings.HasPrefix(a.Error, want) {
		t.Errorf("got %d %s, want %d %q...", a.code, a.body, code, want)
	}
}

func (ts *testServer) saveRegion(t *testing.T, name, body string) (int, string) {
	t.Helper()
	resp, got := ts.send(t, "PUT", "/api/profiles/"+name+"/region", body, nil)
	return resp.StatusCode, strings.TrimSpace(got)
}

func saveOf(id string) string {
	return fmt.Sprintf(`{"measurement":%q}`, id)
}

// wantRegionSaved checks that the measurement id saves name and returns the profile
// in the file.
func (ts *testServer) wantRegionSaved(t *testing.T, name, id string) profile.Profile {
	t.Helper()
	code, body := ts.saveRegion(t, name, saveOf(id))
	if code != http.StatusOK {
		t.Fatalf("got %d %s, want 200", code, body)
	}
	p, err := ts.profiles.Load(name)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// wantRefusedSave checks that the save of id is refused, and that the file of
// name holds before afterwards.
func (ts *testServer) wantRefusedSave(t *testing.T, name, id string, code int, want, before string) {
	t.Helper()
	got, body := ts.saveRegion(t, name, saveOf(id))
	if got != code || !strings.Contains(body, want) {
		t.Errorf("got %d %s, want %d with %q", got, body, code, want)
	}
	if before != "" {
		wantFile(t, ts.profileFile(name), before)
	}
}

func (ts *testServer) profileFile(name string) string {
	return filepath.Join(ts.profiles.Dir, name+".json")
}

func readText(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// greenOf measures r in photo without the server.
func greenOf(t *testing.T, photo rawtest.Photo, r profile.Region) raw.Measurement {
	t.Helper()
	image, err := raw.Decode(photo.DNG())
	if err != nil {
		t.Fatal(err)
	}
	defer image.Close()
	m, err := image.Measure(raw.Region(r))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// afCamera is a photoCamera whose lens is on autofocus.
type afCamera struct {
	*photoCamera
}

func (c afCamera) TakePhoto() (camera.Photo, error) {
	photo, err := c.photoCamera.TakePhoto()
	photo.AF = true
	return photo, err
}

// The issue's first test: the rectangle lands on the same area in the RAW file.
func TestMeasureLandsOnTheRegion(t *testing.T) {
	ts, _ := startMeasuring(t, regionPhoto(nil), testProfile())
	ts.measure(t, "macro", besideCoin).mustPass(t)
	ts.measure(t, "macro", onCoinEdge).wantRefused(t, "the region is not even")
}

func TestMeasure(t *testing.T) {
	ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
	before := readText(t, ts.profileFile("macro"))
	a := ts.measure(t, "macro", clean)
	if id := a.mustPass(t); len(id) != 26 {
		t.Errorf("the id is %q, want 26 characters from rand.Text()", id)
	}
	if a.Region != clean {
		t.Errorf("the region is %+v, want %+v", a.Region, clean)
	}
	for _, c := range []struct {
		name      string
		got       *float64
		want      float64
		tolerance float64
	}{
		{"red", a.Red, 0.3, 0.001},
		{"green", a.Green, 0.4, 0.001},
		{"blue", a.Blue, 0.35, 0.001},
		{"uneven", a.Uneven, 0, 0.002},
	} {
		if c.got == nil || !(math.Abs(*c.got-c.want) <= c.tolerance) {
			t.Errorf("got %s, want %s near %v", a.body, c.name, c.want)
		}
	}
	for _, key := range []string{"carryOver", "af", "differs", "refused", "error"} {
		if strings.Contains(a.body, `"`+key+`"`) {
			t.Errorf("got %s, want no %s", a.body, key)
		}
	}
	cam.wantPhotos(t, 1)
	wantFile(t, ts.profileFile("macro"), before)
	wantNoFolder(t, ts.dir)

	if err := os.MkdirAll(ts.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ts.measure(t, "macro", clean).mustPass(t)
	wantFiles(t, ts.dir)
	wantFile(t, ts.profileFile("macro"), before)
}

func TestMeasureAFAndDiffers(t *testing.T) {
	photos := newPhotoCamera()
	photos.data = regionPhoto(nil).DNG()
	ts := startConnected(t, afCamera{photos})
	ts.saveProfile(t, sideProfile())
	a := ts.measure(t, "side", clean)
	a.mustPass(t)
	want := []difference{
		{Setting: camera.ISO, Camera: "100", Profile: "400"},
		{Setting: camera.Shutter, Camera: "1/60", Profile: "1/30"},
		{Setting: camera.Aperture, Camera: "8", Profile: "11"},
	}
	if !a.AF || !slices.Equal(a.Differs, want) {
		t.Errorf("got %s, want af and the differences %+v", a.body, want)
	}
	// Taken with the camera's settings as they are.
	if got := strings.Join(photos.shutters, " "); got != "1/60" {
		t.Errorf("the photo was taken at %s, want the camera's 1/60", got)
	}
}

func TestMeasureSmoothLight(t *testing.T) {
	for name, light := range map[string]func(x, y float64) float64{
		"straight": brighterRight,
		"curved":   func(x, y float64) float64 { return 1 + 0.5*x*x + 0.5*y*y },
	} {
		t.Run(name, func(t *testing.T) {
			ts, _ := startMeasuring(t, regionPhoto(light), testProfile())
			ts.measure(t, "macro", clean).mustPass(t)
		})
	}
}

func TestMeasureUnevenLimit(t *testing.T) {
	for _, tt := range []struct {
		stops float64
		pass  bool
	}{
		{unevenLimit - 0.01, true},
		{unevenLimit + 0.01, false},
	} {
		t.Run(fmt.Sprint(tt.stops), func(t *testing.T) {
			ts, _ := startMeasuring(t, regionPhoto(curvedAcross(clean, tt.stops)), testProfile())
			a := ts.measure(t, "macro", clean)
			if a.Uneven == nil || !(math.Abs(*a.Uneven-tt.stops) <= 0.003) {
				t.Fatalf("got %s, want uneven near %v", a.body, tt.stops)
			}
			if tt.pass {
				a.mustPass(t)
			} else {
				a.wantRefused(t, fmt.Sprintf("off by %.3f stop, and the limit is %v", *a.Uneven, unevenLimit))
			}
		})
	}
}

func TestMeasureRefusals(t *testing.T) {
	ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
	id := ts.measure(t, "macro", clean).mustPass(t)
	before := readText(t, ts.profileFile("macro"))

	// The 8 by 8 square in the corner.
	clipped := regionPhoto(nil)
	clipped.Clipped = true
	dark := regionPhoto(nil)
	dark.Background = [3]float64{0.0005, 0.0005, 0.0005}
	// The lower half of clean is in a shadow.
	shadow := regionPhoto(func(x, y float64) float64 {
		if y > clean.Y+clean.H/2 {
			return 0.3
		}
		return 1
	})
	// The left half of clean is black, the right half is not.
	halfBlack := regionPhoto(func(x, y float64) float64 {
		if x < clean.X+clean.W/2 {
			return 0
		}
		return 1
	})
	corner := profile.Region{W: 0.1, H: 0.2}
	tiny := profile.Region{X: 0.03, Y: 0.75, W: 0.02, H: 0.02}
	for _, tt := range []struct {
		name     string
		photo    rawtest.Photo
		region   profile.Region
		want     string
		measured bool // whether the answer has the values
	}{
		{"too small for the camera", regionPhoto(nil), tiny, "the sampling region is too small for this camera's photos: make it larger", false},
		{"clipped", clipped, corner, "the sampling region is clipped: 64 pixels are at the limit. Use a faster shutter, or move the region", true},
		{"too dark", dark, clean, "the sampling region is too dark to measure: a color is more than 10 stops below clipping", true},
		{"a coin's edge", regionPhoto(nil), onCoinEdge, "the region is not even: a shadow, a coin or an edge may be in it. It is off by", true},
		{"a shadow", shadow, clean, "the region is not even: a shadow, a coin or an edge may be in it. It is off by", true},
		{"black in places", halfBlack, clean, "the region is not even: a shadow, a coin or an edge may be in it. Parts of it are near black", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cam.setPhoto(func() { cam.data = tt.photo.DNG() })
			a := ts.measure(t, "macro", tt.region)
			a.wantRefused(t, tt.want)
			if a.Region != tt.region {
				t.Errorf("the region is %+v, want %+v", a.Region, tt.region)
			}
			if got := a.Red != nil && a.Green != nil && a.Blue != nil; got != tt.measured {
				t.Errorf("got %s, want the values: %v", a.body, tt.measured)
			}
		})
	}
	cam.wantPhotos(t, 7)
	// A refusal replaces nothing.
	ts.wantRegionSaved(t, "macro", id)
	if after := readText(t, ts.profileFile("macro")); after == before {
		t.Error("the save after the refusals changed nothing")
	}
}

// The first reason that applies is given, and what can be checked before the
// photo is.
func TestMeasureOrderOfChecks(t *testing.T) {
	clipped := regionPhoto(nil)
	clipped.Clipped = true
	dark := regionPhoto(nil)
	dark.Background = [3]float64{0.0005, 0.0005, 0.0005}
	// Dark, and a stop darker on the right, which would be not even.
	darkAndUneven := dark
	darkAndUneven.Light = func(x, y float64) float64 {
		if x > clean.X+clean.W/2 {
			return 0.5
		}
		return 1
	}
	for _, tt := range []struct {
		name   string
		photo  rawtest.Photo
		region profile.Region
		want   string
	}{
		{"clipped and too small for the camera", clipped, profile.Region{W: 0.02, H: 0.02}, "too small for this camera"},
		{"clipped and not even", clipped, profile.Region{W: 0.1, H: 0.2}, "is clipped"},
		{"too dark and not even", darkAndUneven, clean, "too dark"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts, _ := startMeasuring(t, tt.photo, testProfile())
			ts.measure(t, "macro", tt.region).wantRefused(t, tt.want)
		})
	}

	t.Run("before the photo", func(t *testing.T) {
		ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
		if _, ok := ts.server.begin(jpegJob); !ok {
			t.Fatal("the slot is taken")
		}
		defer ts.server.end()
		ts.measureBody(t, "nope", "not JSON").wantError(t, http.StatusNotFound, `unknown profile "nope"`)
		ts.measureBody(t, "macro", "not JSON").wantError(t, http.StatusBadRequest, "bad request: ")
		ts.measure(t, "macro", profile.Region{X: 0.1, Y: 0.1, W: 0.01, H: 0.1}).wantError(t, http.StatusBadRequest, "the sampling region is too small")
		cam.wantPhotos(t, 0)
	})
}

func TestMeasureTooSmall(t *testing.T) {
	ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
	const want = "the sampling region is too small: it has to be at least 2% of the frame each way"
	for _, r := range []profile.Region{
		{X: 0.03, Y: 0.75, W: 0.019, H: 0.2},
		{X: 0.03, Y: 0.75, W: 0.1, H: 0.019},
		{X: 0.03, Y: 0.75, W: 0.01, H: 0.01},
	} {
		a := ts.measure(t, "macro", r)
		if a.code != http.StatusBadRequest || a.Error != want {
			t.Errorf("%+v: got %d %s, want 400 %q", r, a.code, a.body, want)
		}
	}
	cam.wantPhotos(t, 0)
}

func TestMeasureRounds(t *testing.T) {
	ts, _ := startMeasuring(t, regionPhoto(brighterRight), testProfile())

	// Under 2% before the rounding, and tall enough for the tiles.
	a := ts.measureBody(t, "macro", `{"x":0.003,"y":0.05,"w":0.019999999999999997,"h":0.9}`)
	a.mustPass(t)
	if want := (profile.Region{X: 0.003, Y: 0.05, W: 0.02, H: 0.9}); a.Region != want {
		t.Errorf("the region is %+v, want %+v", a.Region, want)
	}

	a = ts.measureBody(t, "macro", `{"x":0.01,"y":0.75,"w":0.12300000000000001,"h":0.2}`)
	if want := (profile.Region{X: 0.01, Y: 0.75, W: 0.123, H: 0.2}); a.Region != want {
		t.Errorf("the region is %+v, want %+v", a.Region, want)
	}
	ts.wantRegionSaved(t, "macro", a.mustPass(t))
	if text := readText(t, ts.profileFile("macro")); !strings.Contains(text, `"w": 0.123,`) {
		t.Errorf("the file has %s, want w 0.123", text)
	}

	// The profile's own region, written by hand with more decimals and sent back
	// as the page shows it, with float noise. It starts at pixel 21, and the
	// rounded one at pixel 20, on light that would carry the target over.
	p := testProfile()
	p.SamplingRegion.X = 0.03282
	ts.saveProfile(t, p)
	a = ts.measureBody(t, "macro", `{"x":0.032799999999999996,"y":0.30000000000000004,"w":0.09999999999999999,"h":0.4}`)
	a.mustPass(t)
	if want := (profile.Region{X: 0.0328, Y: 0.3, W: 0.1, H: 0.4}); a.CarryOver != nil || a.Region != want {
		t.Errorf("got %s, want the region %+v and no carry-over", a.body, want)
	}
}

// A region and a target written by hand with more decimals than the page sends.
// On even light the carried target rounds to what the old one rounds to.
func TestMeasureHandWrittenRegion(t *testing.T) {
	p := testProfile()
	p.SamplingRegion.X = 0.0125
	p.Target = 0.312345
	ts, _ := startMeasuring(t, regionPhoto(nil), p)
	a := ts.measure(t, "macro", profile.Region{X: 0.013, Y: 0.3, W: 0.1, H: 0.4})
	a.mustPass(t)
	if a.CarryOver != nil {
		t.Errorf("got %s, want no carry-over", a.body)
	}
	if p := ts.wantRegionSaved(t, "macro", a.Measurement); p.Target != 0.312345 || p.JPEGLevel != 0.8 || p.SamplingRegion.X != 0.013 {
		t.Errorf("saved %+v, want the target and the JPEG level as before and x 0.013", p)
	}
}

func TestMeasureBadRequest(t *testing.T) {
	ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
	for _, tt := range []struct {
		body string
		want string
	}{
		{`{"x":0.95,"y":0.5,"w":0.1,"h":0.1}`, "the sampling region is empty or outside the frame"},
		{`{"x":-0.01,"y":0.5,"w":0.1,"h":0.1}`, "the sampling region is empty or outside the frame"},
		{`{"x":0.1,"y":0.5,"w":0,"h":0.1}`, "the sampling region is empty or outside the frame"},
		{`{"x":0.1,"y":0.5,"w":0.1}`, "the sampling region needs x, y, w and h"},
		{`{}`, "the sampling region needs x, y, w and h"},
		{`{"x":0.1,"y":0.5,"w":0.1,"h":"0.1"}`, "bad request: "},
		{"not JSON", "bad request: "},
		{"", "bad request: "},
	} {
		ts.measureBody(t, "macro", tt.body).wantError(t, http.StatusBadRequest, tt.want)
	}
	cam.wantPhotos(t, 0)
}

func TestMeasureBadProfile(t *testing.T) {
	for _, tt := range []struct {
		name    string
		profile string
		prepare func(*testing.T, *testServer)
		code    int
		want    string
	}{
		{"unknown", "nope", nil, http.StatusNotFound, `unknown profile "nope"`},
		{"a bad name", "a%2Fb", nil, http.StatusBadRequest, `the profile's file name "a/b.json" can't contain a slash`},
		{"broken", "macro", func(t *testing.T, ts *testServer) {
			ts.writeProfileFile(t, "macro", "{")
		}, http.StatusBadRequest, "macro.json: "},
		{"not readable", "macro", func(t *testing.T, ts *testServer) {
			skipAsRoot(t)
			if err := os.Chmod(ts.profileFile("macro"), 0); err != nil {
				t.Fatal(err)
			}
		}, http.StatusInternalServerError, "open "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
			if tt.prepare != nil {
				tt.prepare(t, ts)
			}
			ts.measure(t, tt.profile, clean).wantError(t, tt.code, tt.want)
			cam.wantPhotos(t, 0)
		})
	}
}

// An unfinished profile, as POST /api/profiles makes it, can be measured.
func TestMeasureUnfinishedProfile(t *testing.T) {
	bare := profile.Profile{
		Name:      "bare",
		Tolerance: profile.MinTolerance,
	}
	ts, _ := startMeasuring(t, regionPhoto(brighterRight), bare)
	a := ts.measure(t, "bare", clean)
	a.mustPass(t)
	if a.CarryOver != nil {
		t.Errorf("got %s, want no carry-over", a.body)
	}
	code, body := ts.saveRegion(t, "bare", saveOf(a.Measurement))
	want := `{"region":{"x":0.025,"y":0.75,"w":0.1,"h":0.2},"target":0,"jpegLevel":0,"notReady":"the profile has no target yet"}`
	if code != http.StatusOK || body != want {
		t.Errorf("got %d %s, want 200 %s", code, body, want)
	}
	wantProfile := bare
	wantProfile.SamplingRegion = clean
	if p, err := ts.profiles.Load("bare"); err != nil || p != wantProfile {
		t.Errorf("the file has %+v, %v, want %+v", p, err, wantProfile)
	}
}

func TestMeasureWithoutAProfileFolder(t *testing.T) {
	cam := newPhotoCamera()
	cam.data = regionPhoto(nil).DNG()
	sess := newSession(t, cameras(cam))
	waitFor(t, "the camera", func() bool { return sess.Status().Connected })
	routes := New(sess, filepath.Join(t.TempDir(), "photos"), profile.Store{}, errors.New("no home")).routes()
	for _, req := range []struct {
		method, path, body string
	}{
		{"POST", "/api/profiles/macro/measurements", mustJSON(t, clean)},
		{"PUT", "/api/profiles/macro/region", saveOf("x")},
	} {
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, httptest.NewRequest(req.method, req.path, strings.NewReader(req.body)))
		if want := `{"error":"no home"}` + "\n"; w.Code != http.StatusInternalServerError || w.Body.String() != want {
			t.Errorf("%s %s: got %d %s, want 500 %s", req.method, req.path, w.Code, w.Body, want)
		}
	}
	cam.wantPhotos(t, 0)
}

func TestMeasureWhenTheCameraFails(t *testing.T) {
	for _, tt := range []struct {
		fail error
		code int
	}{
		{camera.ErrNotManual, http.StatusConflict},
		{errors.New("the camera said no"), http.StatusInternalServerError},
		{fmt.Errorf("the cable: %w", camera.ErrDisconnected), http.StatusServiceUnavailable},
	} {
		ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
		cam.failWith = tt.fail
		if a, want := ts.measure(t, "macro", clean), fmt.Sprintf(`{"error":%q}`, tt.fail); a.code != tt.code || a.body != want {
			t.Errorf("got %d %s, want %d %s", a.code, a.body, tt.code, want)
		}
		cam.wantPhotos(t, 1)
	}

	t.Run("no RAW file", func(t *testing.T) {
		ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
		cam.data = nil
		if a, want := ts.measure(t, "macro", clean), fmt.Sprintf(`{"error":%q}`, notRAW); a.code != http.StatusInternalServerError || a.body != want {
			t.Errorf("got %d %s, want 500 %s", a.code, a.body, want)
		}
	})

	t.Run("no camera", func(t *testing.T) {
		ts := startServer(t, openFails)
		ts.saveProfile(t, testProfile())
		if a, want := ts.measure(t, "macro", clean), `{"error":"camera is not connected"}`; a.code != http.StatusServiceUnavailable || a.body != want {
			t.Errorf("got %d %s, want 503 %s", a.code, a.body, want)
		}
	})
}

func TestNoMeasurementAfterStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cam, server := startBusy(t, 2*time.Second)
		server.profiles = profile.Store{Dir: t.TempDir()}
		if err := server.profiles.Save(testProfile(), false); err != nil {
			t.Fatal(err)
		}
		// The server's context, which ends on Ctrl-C.
		ctx, stop := context.WithCancel(t.Context())
		w := httptest.NewRecorder()
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			req := httptest.NewRequestWithContext(ctx, "POST", "/api/profiles/macro/measurements", strings.NewReader(mustJSON(t, clean)))
			server.routes().ServeHTTP(w, req)
		}()
		time.Sleep(time.Second)
		stop()
		<-answered
		if want := `{"error":"coinbench is stopping"}` + "\n"; w.Code != http.StatusServiceUnavailable || w.Body.String() != want {
			t.Errorf("got %d %s, want 503 %s", w.Code, w.Body, want)
		}
		time.Sleep(10 * time.Second)
		cam.wantPhotos(t, 0)
		server.Wait(t.Context())
		if job := server.Running(); job != "" {
			t.Errorf("%q still runs", job)
		}
	})
}

// A measurement that fails replaces nothing either.
func TestMeasureFailureKeepsTheKept(t *testing.T) {
	ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
	id := ts.measure(t, "macro", clean).mustPass(t)

	ts.measureBody(t, "macro", "not JSON").wantError(t, http.StatusBadRequest, "bad request: ")
	cam.setPhoto(func() { cam.failWith = errors.New("the camera said no") })
	ts.measure(t, "macro", clean).wantError(t, http.StatusInternalServerError, "the camera said no")
	cam.setPhoto(func() {
		cam.failWith = nil
		cam.data = nil
	})
	ts.measure(t, "macro", clean).wantError(t, http.StatusInternalServerError, notRAW)
	if _, ok := ts.server.begin(jpegJob); !ok {
		t.Fatal("the slot is taken")
	}
	ts.measure(t, "macro", clean).wantError(t, http.StatusConflict, "a JPEG is being made")
	ts.server.end()

	ts.wantRegionSaved(t, "macro", id)
}

func TestMeasureWhileAPhotoRuns(t *testing.T) {
	ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
	const running = `{"error":"a photo is being taken","running":"capture"}`

	letGo := hold(t, cam)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ts.capture(t, captureOf("1", "obverse", false))
	}()
	cam.waitPhotos(t, 1)
	if a := ts.measure(t, "macro", clean); a.code != http.StatusConflict || a.body != running {
		t.Errorf("during a photo: got %d %s, want 409 %s", a.code, a.body, running)
	}
	letGo()
	<-done

	letGo = hold(t, cam)
	measured := make(chan measureAnswer, 1)
	go func() {
		measured <- ts.measure(t, "macro", clean)
	}()
	cam.waitPhotos(t, 2)
	if a := ts.capture(t, captureOf("2", "obverse", false)); a.code != http.StatusConflict || a.body != running {
		t.Errorf("a photo during a measurement: got %d %s, want 409 %s", a.code, a.body, running)
	}
	if a := ts.measure(t, "macro", clean); a.code != http.StatusConflict || a.body != running {
		t.Errorf("a measurement during a measurement: got %d %s, want 409 %s", a.code, a.body, running)
	}
	_, status := ts.do(t, "GET", "/api/status", nil)
	if want := `{"camera":{"connected":true,"model":"Fake camera"},"running":"capture"}`; strings.TrimSpace(status) != want {
		t.Errorf("the status is %s, want %s", status, want)
	}
	letGo()
	(<-measured).mustPass(t)
	cam.wantPhotos(t, 2)
	waitFor(t, "the slot to be free", func() bool { return ts.server.Running() == "" })
}

func TestMeasureDuringAJPEG(t *testing.T) {
	ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
	if _, ok := ts.server.begin(jpegJob); !ok {
		t.Fatal("the slot is taken")
	}
	defer ts.server.end()
	if a, want := ts.measure(t, "macro", clean), `{"error":"a JPEG is being made","running":"jpeg"}`; a.code != http.StatusConflict || a.body != want {
		t.Errorf("got %d %s, want 409 %s", a.code, a.body, want)
	}
	cam.wantPhotos(t, 0)
}

func TestCarryOver(t *testing.T) {
	photo := regionPhoto(brighterRight)
	old := testProfile()
	old.SamplingRegion = rightOfBackground
	old.Tint = profile.RB{R: 0.9, B: 1.1}
	old.Reference = profile.RB{R: 0.6, B: 0.7}
	ts, _ := startMeasuring(t, photo, old)

	// background is left of the old region, so darker.
	a := ts.measure(t, "macro", background)
	id := a.mustPass(t)
	oldM, newM := greenOf(t, photo, rightOfBackground), greenOf(t, photo, background)
	ratio := newM.G / oldM.G
	want := carryOver{
		Stops:        math.Log2(ratio),
		OldTarget:    0.4,
		Target:       math.Round(0.4*ratio*1e4) / 1e4,
		OldJPEGLevel: 0.8,
		JPEGLevel:    math.Round(0.8*ratio*1e4) / 1e4,
	}
	if a.CarryOver == nil || *a.CarryOver != want || !(want.Stops < -0.2) {
		t.Fatalf("got %s, want the carry-over %+v, darker by over 0.2 stop", a.body, want)
	}

	saved := ts.wantRegionSaved(t, "macro", id)
	wantProfile := old
	wantProfile.SamplingRegion = background
	wantProfile.Target = want.Target
	wantProfile.JPEGLevel = want.JPEGLevel
	if saved != wantProfile {
		t.Errorf("saved %+v, want %+v", saved, wantProfile)
	}
	// The photo comes out the same with either profile.
	before, err := calibrate.Correct(old, calibrate.Measurement(oldM), 0)
	if err != nil {
		t.Fatal(err)
	}
	after, err := calibrate.Correct(saved, calibrate.Measurement(newM), 0)
	if err != nil {
		t.Fatal(err)
	}
	if !(math.Abs(after.Gain/before.Gain-1) < 1e-3 && math.Abs(after.Error-before.Error) < 1e-3) {
		t.Errorf("the correction is %+v with the new profile, want %+v", after, before)
	}

}

func TestNoCarryOver(t *testing.T) {
	noTarget := testProfile()
	noTarget.Target = 0
	noTarget.JPEGLevel = 0
	noRegion := testProfile()
	noRegion.SamplingRegion = profile.Region{}
	// Nothing to carry over, so the old region is not measured.
	noTargetOnCoin := noTarget
	noTargetOnCoin.SamplingRegion = onCoinEdge
	for name, p := range map[string]profile.Profile{
		"no target":                       noTarget,
		"no region":                       noRegion,
		"no target, old region on a coin": noTargetOnCoin,
	} {
		t.Run(name, func(t *testing.T) {
			ts, _ := startMeasuring(t, regionPhoto(brighterRight), p)
			a := ts.measure(t, "macro", rightOfBackground)
			a.mustPass(t)
			if a.CarryOver != nil {
				t.Errorf("got %s, want no carry-over", a.body)
			}
			saved := ts.wantRegionSaved(t, "macro", a.Measurement)
			want := p
			want.SamplingRegion = rightOfBackground
			if saved != want {
				t.Errorf("saved %+v, want %+v", saved, want)
			}
		})
	}
}

// A number that is 0 stays 0, also when the place is darker.
func TestCarryOverOfOneNumber(t *testing.T) {
	targetAlone := testProfile()
	targetAlone.JPEGLevel = 0
	ts, _ := startMeasuring(t, regionPhoto(brighterRight), targetAlone)
	a := ts.measure(t, "macro", rightOfBackground)
	a.mustPass(t)
	if c := a.CarryOver; c == nil || !(c.Target > 0.4) || c.JPEGLevel != 0 || c.OldJPEGLevel != 0 {
		t.Errorf("got %s, want a higher target and a JPEG level of 0", a.body)
	}

	jpegAlone := testProfile()
	jpegAlone.Target = 0
	ts, _ = startMeasuring(t, regionPhoto(stepRight(0.25)), jpegAlone)
	a = ts.measure(t, "macro", rightOfBackground)
	a.mustPass(t)
	if c := a.CarryOver; c == nil || !(c.JPEGLevel < 0.21) || c.Target != 0 || c.OldTarget != 0 {
		t.Errorf("got %s, want a lower JPEG level and a target of 0", a.body)
	}
}

// onto1 returns a number with four decimals that the server carries over to
// exactly 1, from background to rightOfBackground in photo.
func onto1(t *testing.T, photo rawtest.Photo) float64 {
	t.Helper()
	ratio := greenOf(t, photo, rightOfBackground).G / greenOf(t, photo, background).G
	for i := -3; i <= 3; i++ {
		v := round4(1/ratio + float64(i)/1e4)
		if round4(v*ratio) == 1 {
			return v
		}
	}
	t.Fatalf("no number carries over to exactly 1 at the ratio %v", ratio)
	return 0
}

// The JPEG level may reach 1, the target may not.
func TestCarryOverOnto1(t *testing.T) {
	photo := regionPhoto(stepRight(1.25))
	v := onto1(t, photo)

	jpeg := testProfile()
	jpeg.JPEGLevel = v
	ts, _ := startMeasuring(t, photo, jpeg)
	a := ts.measure(t, "macro", rightOfBackground)
	a.mustPass(t)
	if c := a.CarryOver; c == nil || c.JPEGLevel != 1 {
		t.Errorf("got %s, want a JPEG level of 1", a.body)
	}

	target := testProfile()
	target.Target = v
	target.JPEGLevel = 0.5
	ts, _ = startMeasuring(t, photo, target)
	ts.measure(t, "macro", rightOfBackground).wantRefused(t, "the target would reach 1")
}

func TestCarryOverRefused(t *testing.T) {
	highJPEG := testProfile()
	highJPEG.JPEGLevel = 0.9
	highTarget := testProfile()
	highTarget.Target = 0.9
	highTarget.JPEGLevel = 0.5
	lowJPEG := testProfile()
	lowJPEG.JPEGLevel = 0.0001
	lowTarget := testProfile()
	lowTarget.Target = 0.0001
	withRegion := func(r profile.Region) profile.Profile {
		p := testProfile()
		p.SamplingRegion = r
		return p
	}
	clipped := regionPhoto(brighterRight)
	clipped.Clipped = true
	// background is too dark, rightOfBackground is not.
	dark := regionPhoto(stepRight(1000))
	dark.Background = [3]float64{0.0005, 0.0005, 0.0005}
	const notCarried = "), so the target and the JPEG brightness can't be carried over. "
	for _, tt := range []struct {
		name  string
		photo rawtest.Photo
		p     profile.Profile
		want  string
	}{
		{"the JPEG level", regionPhoto(brighterRight), highJPEG, "stop brighter than the old one, and the JPEG brightness would go over 1. Choose a darker place, or lower jpegLevel in the file first"},
		{"the target", regionPhoto(brighterRight), highTarget, "stop brighter than the old one, and the target would reach 1. Choose a darker place, or lower target in the file first"},
		// Two stops darker.
		{"the JPEG level to 0", regionPhoto(stepRight(0.25)), lowJPEG, "the new place is 2.00 stop darker than the old one, and the JPEG brightness would round to 0. Choose a brighter place"},
		{"the target to 0", regionPhoto(stepRight(0.25)), lowTarget, "the new place is 2.00 stop darker than the old one, and the target would round to 0. Choose a brighter place"},
		{"the old region on the coin", regionPhoto(brighterRight), withRegion(onCoinEdge),
			"the old sampling region can't be used in this photo (the region is not even: a shadow, a coin or an edge may be in it. It is off by "},
		{"the text of the old region on the coin", regionPhoto(brighterRight), withRegion(onCoinEdge),
			notCarried + "Take away what lies in it and measure again. If it can't be cleared, write the new region into the profile's file by hand"},
		{"the old region clipped", clipped, withRegion(profile.Region{W: 0.1, H: 0.2}),
			"the old sampling region can't be used in this photo (the sampling region is clipped: 64 pixels are at the limit" + notCarried + "Use a faster shutter and measure again"},
		{"the old region too dark", dark, testProfile(),
			"the old sampling region can't be used in this photo (the sampling region is too dark to measure: a color is more than 10 stops below clipping" + notCarried + "Use a slower shutter and measure again"},
		{"the old region too small for the tiles", regionPhoto(brighterRight), withRegion(profile.Region{X: 0.05, Y: 0.05, W: 0.015, H: 0.015}),
			"the old sampling region can't be used in this photo (the sampling region is too small for this camera's photos" + notCarried + "It is too small to be checked, so write the new region into the profile's file by hand"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts, _ := startMeasuring(t, tt.photo, tt.p)
			before := readText(t, ts.profileFile("macro"))
			// Clean of the coin, and in the other part of stepRight().
			a := ts.measure(t, "macro", rightOfBackground)
			a.wantRefused(t, tt.want)
			// The new region's values are there.
			if a.Red == nil || a.Green == nil || a.Blue == nil || a.Uneven == nil || strings.Contains(a.body, "carryOver") {
				t.Errorf("got %s, want the values and no carry-over", a.body)
			}
			wantFile(t, ts.profileFile("macro"), before)
		})
	}
}

// The 2% is not asked of the old region, which may have been written by hand.
func TestCarryOverFromASmallOldRegion(t *testing.T) {
	p := testProfile()
	p.SamplingRegion = profile.Region{X: 0.05, Y: 0.05, W: 0.015, H: 0.9}
	ts, _ := startMeasuring(t, regionPhoto(brighterRight), p)
	a := ts.measure(t, "macro", background)
	a.mustPass(t)
	if a.CarryOver == nil {
		t.Errorf("got %s, want a carry-over", a.body)
	}
}

func TestSaveRegion(t *testing.T) {
	p := testProfile()
	p.Tint = profile.RB{R: 0.9, B: 1.1}
	p.Reference = profile.RB{R: 0.6, B: 0.7}
	p.ISO = "100"
	ts, _ := startMeasuring(t, regionPhoto(nil), p)
	id := ts.measure(t, "macro", clean).mustPass(t)
	code, body := ts.saveRegion(t, "macro", saveOf(id))
	if want := `{"region":{"x":0.025,"y":0.75,"w":0.1,"h":0.2},"target":0.4,"jpegLevel":0.8}`; code != http.StatusOK || body != want {
		t.Errorf("got %d %s, want 200 %s", code, body, want)
	}
	want := p
	want.SamplingRegion = clean
	if got, err := ts.profiles.Load("macro"); err != nil || got != want {
		t.Errorf("the file has %+v, %v, want %+v", got, err, want)
	}
}

func TestSaveRegionRefused(t *testing.T) {
	ts, _ := startMeasuring(t, regionPhoto(nil), testProfile())
	other := testProfile()
	other.Name = "other"
	ts.saveProfile(t, other)
	id := ts.measure(t, "macro", clean).mustPass(t)
	before := readText(t, ts.profileFile("macro"))
	const again = "this measurement is not the newest one any more, or coinbench was started again. Measure again"

	ts.wantRefusedSave(t, "macro", "nope", http.StatusConflict, again, before)
	ts.wantRefusedSave(t, "other", id, http.StatusConflict, again, readText(t, ts.profileFile("other")))
	ts.wantRefusedSave(t, "a%2Fb", id, http.StatusConflict, again, "")
	for _, body := range []string{`{}`, `{"measurement":""}`} {
		if code, got := ts.saveRegion(t, "macro", body); code != http.StatusBadRequest || got != `{"error":"the request names no measurement"}` {
			t.Errorf("%s: got %d %s, want 400", body, code, got)
		}
	}
	if code, got := ts.saveRegion(t, "macro", "not JSON"); code != http.StatusBadRequest || !strings.Contains(got, "bad request: ") {
		t.Errorf("not JSON: got %d %s, want 400", code, got)
	}
	wantFile(t, ts.profileFile("macro"), before)

	// Still the kept one.
	ts.wantRegionSaved(t, "macro", id)
}

func TestSaveRegionOnlyTheNewest(t *testing.T) {
	ts, _ := startMeasuring(t, regionPhoto(nil), testProfile())
	other := testProfile()
	other.Name = "other"
	ts.saveProfile(t, other)
	const again = "this measurement is not the newest one any more"

	first := ts.measure(t, "macro", clean).mustPass(t)
	second := ts.measure(t, "macro", background).mustPass(t)
	ts.wantRefusedSave(t, "macro", first, http.StatusConflict, again, readText(t, ts.profileFile("macro")))

	third := ts.measure(t, "other", clean).mustPass(t)
	ts.wantRefusedSave(t, "macro", second, http.StatusConflict, again, readText(t, ts.profileFile("macro")))
	if p := ts.wantRegionSaved(t, "other", third); p.SamplingRegion != clean {
		t.Errorf("saved %+v, want the region %+v", p, clean)
	}

	// Used once, also when the save changed nothing in the file: the file has
	// background before the first turn.
	for _, r := range []profile.Region{background, clean} {
		id := ts.measure(t, "macro", r).mustPass(t)
		ts.wantRegionSaved(t, "macro", id)
		ts.wantRefusedSave(t, "macro", id, http.StatusConflict, again, readText(t, ts.profileFile("macro")))
	}
}

func TestSaveRegionAfterTheFileChanged(t *testing.T) {
	edited := testProfile()
	edited.Tolerance = 0.3
	for _, tt := range []struct {
		name   string
		change func(*testing.T, *testServer)
		code   int
		want   string
		gone   bool
	}{
		{"edited", func(t *testing.T, ts *testServer) { ts.saveProfile(t, edited) },
			http.StatusConflict, "the profile's file has changed since the measurement. Measure again", false},
		{"deleted", func(t *testing.T, ts *testServer) {
			if err := os.Remove(ts.profileFile("macro")); err != nil {
				t.Fatal(err)
			}
		}, http.StatusNotFound, "the profile was deleted after the measurement", true},
		{"broken", func(t *testing.T, ts *testServer) { ts.writeProfileFile(t, "macro", "{") },
			http.StatusBadRequest, "macro.json: ", false},
		{"made again with other settings", func(t *testing.T, ts *testServer) {
			if err := os.Remove(ts.profileFile("macro")); err != nil {
				t.Fatal(err)
			}
			ts.saveProfile(t, edited)
		}, http.StatusConflict, "the profile's file has changed since the measurement", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts, _ := startMeasuring(t, regionPhoto(nil), testProfile())
			id := ts.measure(t, "macro", clean).mustPass(t)
			tt.change(t, ts)
			if tt.gone {
				ts.wantRefusedSave(t, "macro", id, tt.code, tt.want, "")
				if _, err := os.Stat(ts.profileFile("macro")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("the profile is back: %v", err)
				}
				return
			}
			ts.wantRefusedSave(t, "macro", id, tt.code, tt.want, readText(t, ts.profileFile("macro")))
		})
	}
}

// The comparison is of values, not of bytes.
func TestSaveRegionAfterTheFileWasRewritten(t *testing.T) {
	ts, _ := startMeasuring(t, regionPhoto(nil), testProfile())
	id := ts.measure(t, "macro", clean).mustPass(t)
	ts.writeProfileFile(t, "macro", `{"tolerance":0.2,"jpegLevel":0.8,"target":0.4,`+
		`"samplingRegion":{"h":0.4,"w":0.1,"y":0.3,"x":0.03},"name":"macro"}`)
	if p := ts.wantRegionSaved(t, "macro", id); p.SamplingRegion != clean {
		t.Errorf("saved %+v, want the region %+v", p, clean)
	}
}

// Stands for a restart of coinbench.
func TestSaveRegionOnANewServer(t *testing.T) {
	ts, _ := startMeasuring(t, regionPhoto(nil), testProfile())
	id := ts.measure(t, "macro", clean).mustPass(t)
	before := readText(t, ts.profileFile("macro"))
	routes := New(ts.session, ts.dir, ts.profiles, nil).routes()
	w := httptest.NewRecorder()
	routes.ServeHTTP(w, httptest.NewRequest("PUT", "/api/profiles/macro/region", strings.NewReader(saveOf(id))))
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "Measure again") {
		t.Errorf("got %d %s, want 409", w.Code, w.Body)
	}
	wantFile(t, ts.profileFile("macro"), before)
}

func TestSaveRegionFails(t *testing.T) {
	skipAsRoot(t)
	ts, _ := startMeasuring(t, regionPhoto(nil), testProfile())
	id := ts.measure(t, "macro", clean).mustPass(t)
	before := readText(t, ts.profileFile("macro"))
	readOnly(t, ts.profiles.Dir)
	ts.wantRefusedSave(t, "macro", id, http.StatusInternalServerError, "permission denied", before)
}

func TestSaveRegionDuringAPhoto(t *testing.T) {
	ts, cam := startMeasuring(t, regionPhoto(nil), testProfile())
	id := ts.measure(t, "macro", clean).mustPass(t)
	letGo := hold(t, cam)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ts.capture(t, captureOf("1", "obverse", false))
	}()
	cam.waitPhotos(t, 2)
	ts.wantRegionSaved(t, "macro", id)
	letGo()
	<-done

	id = ts.measure(t, "macro", background).mustPass(t)
	if _, ok := ts.server.begin(jpegJob); !ok {
		t.Fatal("the slot is taken")
	}
	defer ts.server.end()
	ts.wantRegionSaved(t, "macro", id)
}

func TestSaveRegionUnreadable(t *testing.T) {
	skipAsRoot(t)
	ts, _ := startMeasuring(t, regionPhoto(nil), testProfile())
	id := ts.measure(t, "macro", clean).mustPass(t)
	before := readText(t, ts.profileFile("macro"))
	if err := os.Chmod(ts.profileFile("macro"), 0); err != nil {
		t.Fatal(err)
	}
	ts.wantRefusedSave(t, "macro", id, http.StatusInternalServerError, "open ", "")
	if err := os.Chmod(ts.profileFile("macro"), 0o644); err != nil {
		t.Fatal(err)
	}
	wantFile(t, ts.profileFile("macro"), before)
	// The measurement was not used up.
	ts.wantRegionSaved(t, "macro", id)
}

func TestSaveRegionTwiceAtOnce(t *testing.T) {
	ts, _ := startMeasuring(t, regionPhoto(nil), testProfile())
	id := ts.measure(t, "macro", clean).mustPass(t)
	codes := make([]int, 2)
	bodies := make([]string, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			codes[i], bodies[i] = ts.saveRegion(t, "macro", saveOf(id))
		})
	}
	wg.Wait()
	// The second waits for the first, then finds no kept measurement. Without
	// that wait it would find a changed file or save too.
	refused := slices.Index(codes, http.StatusConflict)
	if codes[0]+codes[1] != http.StatusOK+http.StatusConflict || !strings.Contains(bodies[refused], "not the newest one any more") {
		t.Errorf("got %v %q, want one 200 and one 409 that says to measure again", codes, bodies)
	}
}
