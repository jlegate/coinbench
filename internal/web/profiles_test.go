package web

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

	for _, name := range []string{"tube", "macro"} {
		p := testProfile()
		p.Name = name
		ts.saveProfile(t, p)
	}
	if err := os.WriteFile(filepath.Join(ts.profiles.Dir, "broken.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	ts.wantProfiles(t, `{"profiles":["broken","macro","tube"]}`)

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
