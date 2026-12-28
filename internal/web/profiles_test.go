package web

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
)

// background is a region beside the coin in a rawtest.Photo.
var background = profile.Region{
	X: 0.03,
	Y: 0.30,
	W: 0.10,
	H: 0.40,
}

func testProfile() profile.Profile {
	return profile.Profile{
		Name:           "macro",
		SamplingRegion: background,
		Target:         0.4,
		JPEGLevel:      0.8,
		Tolerance:      0.2,
	}
}

// sideProfile has settings that a testCamera offers. It starts with others.
func sideProfile() profile.Profile {
	p := testProfile()
	p.Name = "side"
	p.ISO = "400"
	p.Shutter = "1/30"
	p.Aperture = "11"
	return p
}

func (ts *testServer) saveProfile(t *testing.T, p profile.Profile) {
	t.Helper()
	if err := ts.profiles.Save(p, true); err != nil {
		t.Fatal(err)
	}
}

func (ts *testServer) wantProfiles(t *testing.T, want string) {
	t.Helper()
	resp, body := ts.do(t, "GET", "/api/profiles", nil)
	if got := strings.TrimSpace(body); resp.StatusCode != http.StatusOK || got != want {
		t.Errorf("got %d %s, want 200 %s", resp.StatusCode, got, want)
	}
}

func TestProfilesList(t *testing.T) {
	ts := startServer(t, openFails)
	ts.wantProfiles(t, `{"profiles":[]}`)
	wantNoFolder(t, ts.profiles.Dir)

	ts.saveProfile(t, sideProfile())
	noAperture := sideProfile()
	noAperture.Name = "macro"
	noAperture.Aperture = ""
	ts.saveProfile(t, noAperture)
	jpegAlone := testProfile()
	jpegAlone.Name = "jpeg"
	jpegAlone.Target = 0
	ts.saveProfile(t, jpegAlone)
	// As made by POST /api/profiles, without a region.
	ts.saveProfile(t, profile.Profile{
		Name:      "bare",
		Tolerance: profile.MinTolerance,
	})
	if err := os.WriteFile(filepath.Join(ts.profiles.Dir, "broken.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	const region = `"samplingRegion":{"x":0.03,"y":0.3,"w":0.1,"h":0.4}`
	ts.wantProfiles(t, `{"profiles":[{"name":"bare"},{"name":"broken","error":"broken.json: jsontext: unexpected EOF after offset 1"},`+
		`{"name":"jpeg",`+region+`,"jpegLevel":0.8},`+
		`{"name":"macro","iso":"400","shutter":"1/30",`+region+`,"target":0.4,"jpegLevel":0.8},`+
		`{"name":"side","iso":"400","aperture":"11","shutter":"1/30",`+region+`,"target":0.4,"jpegLevel":0.8}]}`)
}

// wantReply sends a request and checks the status and the whole body.
func (ts *testServer) wantReply(t *testing.T, method, path, body string, wantCode int, want string) {
	t.Helper()
	resp, got := ts.send(t, method, path, body, nil)
	if resp.StatusCode != wantCode || strings.TrimSpace(got) != want {
		t.Errorf("%s %s %s: got %d %s, want %d %s", method, path, body, resp.StatusCode, got, wantCode, want)
	}
}

func TestCreateProfile(t *testing.T) {
	cam := newTestCamera()
	ts := startConnected(t, cam)
	ts.wantReply(t, "POST", "/api/profiles", `{"name":" 20mm tube, infinity "}`, http.StatusCreated,
		`{"name":"20mm tube, infinity","iso":"100","aperture":"8","shutter":"1/60"}`)
	cam.wantCalls(t, 3, "")
	p, err := ts.profiles.Load("20mm tube, infinity")
	want := profile.Profile{
		Name:      "20mm tube, infinity",
		Tolerance: profile.MinTolerance,
		ISO:       "100",
		Aperture:  "8",
		Shutter:   "1/60",
	}
	if err != nil || p != want {
		t.Errorf("the file has %+v, %v, want %+v", p, err, want)
	}
	ts.wantProfiles(t, `{"profiles":[{"name":"20mm tube, infinity","iso":"100","aperture":"8","shutter":"1/60"}]}`)
	a := ts.capture(t, captureWith("1", "20mm tube, infinity", false))
	if a.code != http.StatusBadRequest || a.Error != "the profile has no target yet" {
		t.Errorf("a photo with the new profile: got %d %s, want 400 and what it doesn't have", a.code, a.body)
	}
}

func TestCreateProfileWithoutALensContact(t *testing.T) {
	cam := newBulbCamera()
	cam.settings[camera.Shutter] = offers("1/13", "0.5 1/13")
	ts := startConnected(t, cam)
	ts.wantReply(t, "POST", "/api/profiles", `{"name":"side"}`, http.StatusCreated, `{"name":"side","iso":"100","shutter":"1/13"}`)
	if p, err := ts.profiles.Load("side"); err != nil || p.Aperture != "" {
		t.Errorf("the file has the aperture %q, %v, want none", p.Aperture, err)
	}
}

// A value that the camera couldn't be set to makes no profile.
func TestCreateProfileUnusableValue(t *testing.T) {
	const reason = `{"error":"the %s is \"%s\", which a profile can't set the camera to"}`
	for _, tt := range []struct {
		name     string
		settings map[camera.Setting]setting
		setting  camera.Setting
		value    string
	}{
		{"bulb", newBulbCamera().settings, camera.Shutter, "bulb"},
		// What a camera can report for a moment while its wheel is turned.
		{"all automatic", map[camera.Setting]setting{
			camera.ISO:      offers("Auto", "100 400"),
			camera.Shutter:  offers("auto", "1/30 1/60"),
			camera.Aperture: {Value: "implicit auto", Choices: []string{"8", "11"}},
		}, camera.ISO, "Auto"},
		{"all automatic without choices", map[camera.Setting]setting{
			camera.ISO:      offers("Auto", ""),
			camera.Shutter:  offers("auto", ""),
			camera.Aperture: {Value: "implicit auto"},
		}, camera.ISO, "Auto"},
		{"an automatic shutter without choices", map[camera.Setting]setting{
			camera.ISO:      offers("100", "100 400"),
			camera.Shutter:  offers("auto", ""),
			camera.Aperture: offers("8", "8 11"),
		}, camera.Shutter, "auto"},
		{"an automatic aperture", map[camera.Setting]setting{
			camera.ISO:      offers("100", "100 400"),
			camera.Shutter:  offers("1/60", "1/30 1/60"),
			camera.Aperture: {Value: "implicit auto", Choices: []string{"8", "11"}},
		}, camera.Aperture, "implicit auto"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cam := newTestCamera()
			cam.settings = tt.settings
			ts := startConnected(t, cam)
			ts.wantReply(t, "POST", "/api/profiles", `{"name":"side"}`, http.StatusConflict, fmt.Sprintf(reason, tt.setting, tt.value))
			wantNoFolder(t, ts.profiles.Dir)
		})
	}
}

// turnedCamera reports every setting as automatic in the reads from first to
// last, as a camera can for a few seconds after a turn of its wheel.
type turnedCamera struct {
	*testCamera
	first int
	last  int
}

func (c turnedCamera) Setting(s camera.Setting) (string, []string, error) {
	value, choices, err := c.testCamera.Setting(s)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.reads < c.first || c.reads > c.last {
		return value, choices, err
	}
	if s == camera.Aperture {
		return "implicit auto", nil, nil
	}
	return "auto", nil, nil
}

func TestCreateProfileDuringATurnOfTheWheel(t *testing.T) {
	for _, reads := range [][2]int{{1, 1}, {1, 2}, {1, 3}, {2, 3}, {3, 3}} {
		ts := startConnected(t, turnedCamera{newTestCamera(), reads[0], reads[1]})
		resp, body := ts.send(t, "POST", "/api/profiles", `{"name":"new"}`, nil)
		if resp.StatusCode != http.StatusConflict {
			t.Errorf("automatic in reads %v: got %d %s, want 409", reads, resp.StatusCode, body)
		}
		ts.wantProfiles(t, `{"profiles":[]}`)
	}
}

func TestCreateProfileThatExists(t *testing.T) {
	ts := startConnected(t, newTestCamera())
	// Not as Save() would write it.
	const old = "{ an old profile"
	if err := os.Mkdir(ts.profiles.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ts.profiles.Dir, "side.json"), []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	ts.wantReply(t, "POST", "/api/profiles", `{"name":" side"}`, http.StatusConflict, `{"error":"there is already a profile \"side\""}`)
	wantFile(t, filepath.Join(ts.profiles.Dir, "side.json"), old)
	wantFiles(t, ts.profiles.Dir, "side.json")
}

func TestCreateProfileBadRequest(t *testing.T) {
	for body, want := range map[string]string{
		`{"name":""}`:        "the profile name can't be empty",
		`{"name":"  "}`:      "the profile name can't be empty",
		`{}`:                 "the profile name can't be empty",
		`{"name":"../x"}`:    `the profile's file name "../x.json" can't contain a slash or a backslash`,
		`{"name":"a..b"}`:    `the profile's file name "a..b.json" can't contain two dots in a row`,
		`{"name":"a\u0007"}`: `the profile's file name "a\a.json" can't contain control characters`,
		`{"name":"` + strings.Repeat("x", 251) + `"}`: "the profile name is too long",
		`{"name":1}`: "bad request: ",
		`side`:       "bad request: ",
	} {
		cam := newTestCamera()
		ts := startConnected(t, cam)
		resp, got := ts.send(t, "POST", "/api/profiles", body, nil)
		if a := decodeAnswer(t, resp.StatusCode, got); a.code != http.StatusBadRequest || !strings.HasPrefix(a.Error, want) {
			t.Errorf("%s: got %d %s, want 400 %s", body, a.code, a.body, want)
		}
		cam.wantCalls(t, 0, "")
		wantNoFolder(t, ts.profiles.Dir)
	}
}

func TestCreateProfileWhenTheCameraFails(t *testing.T) {
	for fail, want := range map[error]int{
		camera.ErrNotManual:              http.StatusConflict,
		errBusy:                          http.StatusServiceUnavailable,
		errors.New("the camera said no"): http.StatusInternalServerError,
	} {
		cam := newTestCamera()
		cam.fail = fail
		ts := startConnected(t, cam)
		ts.wantReply(t, "POST", "/api/profiles", `{"name":"side"}`, want, fmt.Sprintf(`{"error":"%v"}`, fail))
		wantNoFolder(t, ts.profiles.Dir)
	}
	// The ISO can be read, and the shutter after it can't.
	ts := startConnected(t, noShutterCamera{newPhotoCamera()})
	ts.wantReply(t, "POST", "/api/profiles", `{"name":"side"}`, http.StatusInternalServerError, `{"error":"the camera said no"}`)
	wantNoFolder(t, ts.profiles.Dir)

	ts = startServer(t, openFails)
	waitFor(t, "the first try to connect", func() bool {
		_, body := ts.do(t, "GET", "/api/status", nil)
		return strings.Contains(body, "error")
	})
	ts.wantReply(t, "POST", "/api/profiles", `{"name":"side"}`, http.StatusServiceUnavailable, `{"error":"camera is not connected"}`)
	ts.wantReply(t, "POST", "/api/profiles", `{"name":""}`, http.StatusBadRequest, `{"error":"the profile name can't be empty"}`)
	wantNoFolder(t, ts.profiles.Dir)
}

func TestCreateProfileSaveFails(t *testing.T) {
	ts := startConnected(t, newTestCamera())
	if err := os.WriteFile(ts.profiles.Dir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	resp, body := ts.send(t, "POST", "/api/profiles", `{"name":"side"}`, nil)
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(body, "not a directory") {
		t.Errorf("with a file as the folder: got %d %s, want 500 and the reason", resp.StatusCode, body)
	}
}

// Deleting needs no camera.
func TestDeleteProfile(t *testing.T) {
	ts := startServer(t, openFails)
	for _, name := range []string{"side", "a", "a#b", "50", "50%", "what? 2"} {
		p := sideProfile()
		p.Name = name
		ts.saveProfile(t, p)
	}
	if err := os.WriteFile(filepath.Join(ts.profiles.Dir, "broken.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(filepath.Dir(ts.profiles.Dir), "outside.json")
	if err := os.WriteFile(outside, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"side", "broken", "a%23b", "50%25", "what%3F%202"} {
		ts.wantReply(t, "DELETE", "/api/profiles/"+name, "", http.StatusNoContent, "")
	}
	wantFiles(t, ts.profiles.Dir, "50.json", "a.json")

	ts.wantReply(t, "DELETE", "/api/profiles/side", "", http.StatusNotFound, `{"error":"unknown profile \"side\""}`)
	ts.wantReply(t, "DELETE", "/api/profiles/..%2Foutside", "", http.StatusBadRequest,
		`{"error":"the profile's file name \"../outside.json\" can't contain a slash or a backslash"}`)
	ts.wantReply(t, "DELETE", "/api/profiles/a..b", "", http.StatusBadRequest,
		`{"error":"the profile's file name \"a..b.json\" can't contain two dots in a row"}`)
	wantFile(t, outside, "")
	wantFiles(t, ts.profiles.Dir, "50.json", "a.json")
}

func TestDeleteProfileFails(t *testing.T) {
	ts := startServer(t, openFails)
	// A folder with something in it can't be removed.
	if err := os.MkdirAll(filepath.Join(ts.profiles.Dir, "side.json", "x"), 0o755); err != nil {
		t.Fatal(err)
	}
	resp, body := ts.do(t, "DELETE", "/api/profiles/side", nil)
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(body, "not empty") {
		t.Errorf("got %d %s, want 500 and the reason", resp.StatusCode, body)
	}
}

func TestProfilesListFails(t *testing.T) {
	ts := startServer(t, openFails)
	if err := os.WriteFile(ts.profiles.Dir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	resp, body := ts.do(t, "GET", "/api/profiles", nil)
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(body, "not a directory") {
		t.Errorf("with a file as the folder: got %d %s, want 500 and the reason", resp.StatusCode, body)
	}
}

func TestWithoutAProfileFolder(t *testing.T) {
	cam := newPhotoCamera()
	cam.data = testPhoto(0.4, 0.4, 0.4).DNG()
	sess := newSession(t, cameras(cam))
	waitFor(t, "the camera", func() bool { return sess.Status().Connected })
	dir := filepath.Join(t.TempDir(), "photos")
	routes := New(sess, dir, profile.Store{}, errors.New("no home")).routes()
	send := func(method, path, body string) answer {
		w := httptest.NewRecorder()
		routes.ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
		return decodeAnswer(t, w.Code, w.Body.String())
	}

	if a := send("GET", "/api/profiles", ""); a.code != http.StatusInternalServerError || a.Error != "no home" {
		t.Errorf("the list: got %d %s, want 500 and the reason", a.code, a.body)
	}
	if a := send("POST", "/api/profiles", `{"name":"side"}`); a.code != http.StatusInternalServerError || a.Error != "no home" {
		t.Errorf("a new profile: got %d %s, want 500 and the reason", a.code, a.body)
	}
	if a := send("DELETE", "/api/profiles/side", ""); a.code != http.StatusInternalServerError || a.Error != "no home" {
		t.Errorf("deleting a profile: got %d %s, want 500 and the reason", a.code, a.body)
	}
	if a := send("POST", "/api/captures", captureWith("1", "macro", false)); a.code != http.StatusInternalServerError || a.Error != "no home" {
		t.Errorf("with a profile: got %d %s, want 500 and the reason", a.code, a.body)
	}
	cam.wantPhotos(t, 0)
	wantNoFolder(t, dir)

	if a := send("POST", "/api/captures", captureOf("1", "obverse", false)); a.code != http.StatusCreated || a.JPEG != "1-obverse.jpg" {
		t.Errorf("without a profile: got %d %s, want 201 and a JPEG", a.code, a.body)
	}
	wantFiles(t, dir, "1-obverse.dng", "1-obverse.jpg")
}

// The check is before the photo, so that no photo is taken for nothing.
func TestCaptureBadProfile(t *testing.T) {
	noTarget := testProfile()
	noTarget.Target = 0
	noRegion := testProfile()
	noRegion.SamplingRegion = profile.Region{}
	save := func(p profile.Profile) func(*testing.T, *testServer) {
		return func(t *testing.T, ts *testServer) { ts.saveProfile(t, p) }
	}
	for _, tt := range []struct {
		name    string
		profile string
		prepare func(*testing.T, *testServer)
		code    int
		want    string // the start of the error
	}{
		{"unknown", "nope", save(testProfile()), 400, `unknown profile "nope"`},
		{"no profiles", "macro", nil, 400, `unknown profile "macro"`},
		{"outside the folder", "../x", nil, 400, `the profile's file name "../x.json" can't contain a slash`},
		{"not trimmed", " macro", save(testProfile()), 400, `unknown profile " macro"`},
		{"no target", "macro", save(noTarget), 400, "the profile has no target yet"},
		{"no region", "macro", save(noRegion), 400, "the profile has no sampling region yet"},
		{"broken", "macro", func(t *testing.T, ts *testServer) {
			ts.saveProfile(t, testProfile())
			if err := os.WriteFile(filepath.Join(ts.profiles.Dir, "macro.json"), []byte("{"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, 400, "macro.json: "},
		{"a folder", "macro", func(t *testing.T, ts *testServer) {
			if err := os.MkdirAll(filepath.Join(ts.profiles.Dir, "macro.json"), 0o755); err != nil {
				t.Fatal(err)
			}
		}, 500, "read "},
		{"not readable", "macro", func(t *testing.T, ts *testServer) {
			skipAsRoot(t)
			ts.saveProfile(t, testProfile())
			if err := os.Chmod(filepath.Join(ts.profiles.Dir, "macro.json"), 0); err != nil {
				t.Fatal(err)
			}
		}, 500, "open "},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cam := newPhotoCamera()
			ts := startConnected(t, cam)
			if tt.prepare != nil {
				tt.prepare(t, ts)
			}
			a := ts.capture(t, captureWith("1", tt.profile, false))
			if a.code != tt.code || !strings.HasPrefix(a.Error, tt.want) {
				t.Errorf("got %d %s, want %d %s...", a.code, a.body, tt.code, tt.want)
			}
			cam.wantPhotos(t, 0)
			wantNoFolder(t, ts.dir)
		})
	}
}

// noShutterCamera is a photoCamera whose shutter can't be read.
type noShutterCamera struct {
	*photoCamera
}

func (c noShutterCamera) Setting(s camera.Setting) (string, []string, error) {
	value, choices, err := c.photoCamera.Setting(s)
	if s == camera.Shutter {
		return "", nil, errors.New("the camera said no")
	}
	return value, choices, err
}

func TestCaptureDiffers(t *testing.T) {
	iso := difference{
		Setting: camera.ISO,
		Camera:  "100",
		Profile: "400",
	}
	shutter := difference{
		Setting: camera.Shutter,
		Camera:  "1/60",
		Profile: "1/30",
	}
	aperture := difference{
		Setting: camera.Aperture,
		Camera:  "8",
		Profile: "11",
	}
	for _, tt := range []struct {
		name     string
		settings [3]string // the profile's ISO, shutter and aperture
		failing  bool      // the shutter can't be read
		want     []difference
		reads    int
	}{
		{"all", [3]string{"400", "1/30", "11"}, false, []difference{iso, shutter, aperture}, 3},
		{"the shutter", [3]string{"100", "1/30", "8"}, false, []difference{shutter}, 3},
		{"none", [3]string{"100", "1/60", "8"}, false, nil, 3},
		{"only an aperture in the profile", [3]string{"", "", "11"}, false, []difference{aperture}, 1},
		{"no settings in the profile", [3]string{}, false, nil, 0},
		{"a read that fails", [3]string{"400", "1/30", "11"}, true, []difference{iso}, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			photos := newPhotoCamera()
			var cam camera.Camera = photos
			if tt.failing {
				cam = noShutterCamera{photos}
			}
			ts := startConnected(t, cam)
			p := sideProfile()
			p.ISO, p.Shutter, p.Aperture = tt.settings[0], tt.settings[1], tt.settings[2]
			ts.saveProfile(t, p)
			// What the photo had counts, and not what the camera has after it.
			photos.setPhoto(func() {
				photos.during = func() {
					photos.set(func() { photos.settings[camera.ISO] = offers("800", "800") })
				}
			})

			a := ts.capture(t, captureWith("1", "side", false))
			if a.code != http.StatusCreated || !slices.Equal(a.Differs, tt.want) {
				t.Errorf("got %d %s, want 201 and %+v", a.code, a.body, tt.want)
			}
			if tt.want == nil && strings.Contains(a.body, "differs") {
				t.Errorf("got %s, want no differs", a.body)
			}
			wantFile(t, filepath.Join(ts.dir, "1-obverse.dng"), "photo 1")
			photos.wantCalls(t, tt.reads, "")
			if got := strings.Join(photos.shutters, " "); got != "1/60" {
				t.Errorf("the photo was taken at %s, want the camera's 1/60", got)
			}
		})
	}
}

// readHookCamera is a photoCamera that runs afterRead after the aperture is
// read, which is the last setting compared.
type readHookCamera struct {
	*photoCamera
	afterRead func()
}

func (c readHookCamera) Setting(s camera.Setting) (string, []string, error) {
	value, choices, err := c.photoCamera.Setting(s)
	if s == camera.Aperture {
		c.afterRead()
	}
	return value, choices, err
}

// A change that arrives between the comparison and the photo waits for the photo.
func TestNoChangeBetweenComparisonAndPhoto(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := profile.Store{Dir: t.TempDir()}
		p := sideProfile()
		p.ISO, p.Shutter, p.Aperture = "100", "1/60", "8"
		if err := store.Save(p, true); err != nil {
			t.Fatal(err)
		}
		var server *Server
		send := func(method, path, body string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			server.routes().ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
			return w
		}
		photos := newPhotoCamera()
		changed := make(chan *httptest.ResponseRecorder, 1)
		cam := readHookCamera{photos, func() {
			go func() {
				changed <- send("PUT", "/api/settings", change(camera.Shutter, "1/30"))
			}()
			// Until the change waits for the camera.
			time.Sleep(time.Second)
		}}
		sess := newSession(t, func() (camera.Camera, error) { return cam, nil })
		synctest.Wait()
		server = New(sess, t.TempDir(), store, nil)

		w := send("POST", "/api/captures", captureWith("1", "side", false))
		if w.Code != http.StatusCreated || strings.Contains(w.Body.String(), "differs") {
			t.Errorf("got %d %s, want 201 and no differs", w.Code, w.Body)
		}
		if got := strings.Join(photos.shutters, " "); got != "1/60" {
			t.Errorf("the photo was taken at %s, want the compared 1/60", got)
		}
		if w := <-changed; w.Code != http.StatusNoContent {
			t.Errorf("the change: got %d %s, want 204", w.Code, w.Body)
		}
	})
}

// A capture without a profile, or without a photo, asks the camera for no setting.
func TestCaptureReadsNoSettings(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	ts.saveProfile(t, sideProfile())
	unfinished := sideProfile()
	unfinished.Name = "unfinished"
	unfinished.Target = 0
	ts.saveProfile(t, unfinished)

	a := ts.capture(t, captureOf("1", "obverse", false))
	if a.code != http.StatusCreated || strings.Contains(a.body, "differs") {
		t.Errorf("without a profile: got %d %s, want 201 and no differs", a.code, a.body)
	}
	if a := ts.capture(t, captureWith("1", "side", false)); a.code != http.StatusConflict {
		t.Errorf("onto a photo: got %d %s, want 409", a.code, a.body)
	}
	if a := ts.capture(t, captureWith("2", "unfinished", false)); a.code != http.StatusBadRequest {
		t.Errorf("with an unfinished profile: got %d %s, want 400", a.code, a.body)
	}
	cam.wantCalls(t, 0, "")
	cam.wantPhotos(t, 1)
}
