package web

import (
	"errors"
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
	if err := os.WriteFile(filepath.Join(ts.profiles.Dir, "broken.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts.wantProfiles(t, `{"profiles":[{"name":"broken"},`+
		`{"name":"macro","iso":"400","shutter":"1/30"},`+
		`{"name":"side","iso":"400","aperture":"11","shutter":"1/30"}]}`)

	if resp, _ := ts.do(t, "POST", "/api/profiles", nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: got %d, want 405", resp.StatusCode)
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
