package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
)

// testCamera is the fake with settings that the test can change, and with
// calls that fail.
type testCamera struct {
	*camera.Fake
	mu       sync.Mutex
	settings map[camera.Setting]setting
	fail     error    // what Setting() and SetSetting() return
	refuse   error    // what SetSetting() returns
	reads    int      // calls of Setting()
	changes  []string // calls of SetSetting(), such as "iso=200"
}

// newTestCamera returns a camera with other values and steps than the fake's:
// two stops for the ISO, half stops for the shutter and the aperture.
func newTestCamera() *testCamera {
	return &testCamera{
		Fake: camera.NewFake(),
		settings: map[camera.Setting]setting{
			camera.ISO:      offers("100", "100 400"),
			camera.Shutter:  offers("1/60", "1/30 1/45 1/60 1/90 1/125"),
			camera.Aperture: offers("8", "5.6 6.7 8 9.5 11"),
		},
	}
}

// newBulbCamera returns a camera on bulb, with a lens without contacts.
func newBulbCamera() *testCamera {
	cam := newTestCamera()
	cam.settings[camera.Shutter] = offers("bulb", "0.5 1/13")
	cam.settings[camera.Aperture] = setting{Value: "implicit auto"}
	return cam
}

// offers returns a setting with its choices, which are separated by spaces.
func offers(value, choices string) setting {
	return setting{
		Value:   value,
		Choices: strings.Fields(choices),
	}
}

// set changes the camera under its lock.
func (c *testCamera) set(change func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change()
}

func (c *testCamera) Setting(s camera.Setting) (string, []string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.reads++
	if c.fail != nil {
		return "", nil, c.fail
	}
	return c.settings[s].Value, c.settings[s].Choices, nil
}

func (c *testCamera) SetSetting(s camera.Setting, value string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.changes = append(c.changes, fmt.Sprintf("%s=%s", s, value))
	if c.fail != nil {
		return c.fail
	}
	if c.refuse != nil {
		return c.refuse
	}
	choices := c.settings[s].Choices
	if !slices.Contains(choices, value) {
		return fmt.Errorf("%w: %s %q", camera.ErrNotOffered, s, value)
	}
	c.settings[s] = setting{
		Value:   value,
		Choices: choices,
	}
	return nil
}

// wantCalls checks how often the camera was read, and what it was told to set.
func (c *testCamera) wantCalls(t *testing.T, reads int, changes string) {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	if got := strings.Join(c.changes, " "); c.reads != reads || got != changes {
		t.Errorf("the camera was read %d times and set %q, want %d and %q", c.reads, got, reads, changes)
	}
}

// waitValue waits until the camera has the value for s.
func (c *testCamera) waitValue(t *testing.T, s camera.Setting, want string) {
	t.Helper()
	waitFor(t, fmt.Sprintf("the camera's %s to be %s", s, want), func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.settings[s].Value == want
	})
}

func change(s camera.Setting, value string) string {
	return fmt.Sprintf(`{"setting":%q,"value":%q}`, s, value)
}

// wantAnswer sends a request to /api/settings and checks the status and the
// whole body.
func (ts *testServer) wantAnswer(t *testing.T, method, body string, wantCode int, want string) {
	t.Helper()
	resp, got := ts.send(t, method, "/api/settings", body, nil)
	if resp.StatusCode != wantCode || strings.TrimSpace(got) != want {
		t.Errorf("%s %s: got %d %s, want %d %s", method, body, resp.StatusCode, got, wantCode, want)
	}
}

func TestSettings(t *testing.T) {
	ts := startConnected(t, newBulbCamera())
	const settings = `{"aperture":{"value":"implicit auto","choices":[]},` +
		`"iso":{"value":"100","choices":["100","400"]},` +
		`"shutter":{"value":"%s","choices":["0.5","1/13"]}}`
	ts.wantAnswer(t, "GET", "", http.StatusOK, fmt.Sprintf(settings, "bulb"))
	ts.wantAnswer(t, "PUT", change(camera.Shutter, "0.5"), http.StatusNoContent, "")
	ts.wantAnswer(t, "GET", "", http.StatusOK, fmt.Sprintf(settings, "0.5"))
}

func TestBadChange(t *testing.T) {
	cam := newBulbCamera()
	ts := startConnected(t, cam)
	const notOffered = `{"error":"the camera does not offer that value: `
	for _, tt := range []struct {
		body string
		want string // how the answer starts
	}{
		{change("zoom", "5"), `{"error":"unknown setting \"zoom\""}`},
		{`{"value":"100"}`, `{"error":"unknown setting \"\""}`},
		{change(camera.ISO, "200"), notOffered + `iso \"200\""}`},
		{change(camera.Shutter, "bulb"), notOffered + `shutter \"bulb\""}`},
		// Not JSON, and a number for the value. The rest is in Go's words.
		{`setting=iso&value=400`, `{"error":"bad request: `},
		{`{"setting":"iso","value":400}`, `{"error":"bad request: `},
	} {
		resp, got := ts.send(t, "PUT", "/api/settings", tt.body, nil)
		if resp.StatusCode != http.StatusBadRequest || !strings.HasPrefix(got, tt.want) {
			t.Errorf("PUT %s: got %d %s, want 400 %s", tt.body, resp.StatusCode, got, tt.want)
		}
	}
	// The camera was only asked about the settings it has.
	cam.wantCalls(t, 0, "iso=200 shutter=bulb")
}

func TestSettingsWhenTheCameraFails(t *testing.T) {
	for _, tt := range []struct {
		fail error
		want int
	}{
		{camera.ErrNotManual, http.StatusConflict},
		{errors.New("the camera said no"), http.StatusInternalServerError},
		{fmt.Errorf("the cable: %w", camera.ErrDisconnected), http.StatusServiceUnavailable},
		{fmt.Errorf("%w, try again (libgphoto2 error -110)", camera.ErrNotReady), http.StatusServiceUnavailable},
	} {
		for _, method := range []string{"GET", "PUT"} {
			cam := newTestCamera()
			cam.fail = tt.fail
			ts := startConnected(t, cam)
			ts.wantAnswer(t, method, change(camera.ISO, "400"), tt.want, fmt.Sprintf(`{"error":"%v"}`, tt.fail))
		}
	}
}

func TestSettingsWithoutCamera(t *testing.T) {
	release := make(chan struct{})
	// A try to connect that doesn't end.
	ts := startServer(t, func() (camera.Camera, error) {
		<-release
		return openFails()
	})
	t.Cleanup(func() { close(release) })
	const notConnected = `{"error":"camera is not connected"}`
	ts.wantAnswer(t, "GET", "", http.StatusServiceUnavailable, notConnected)
	ts.wantAnswer(t, "PUT", change(camera.ISO, "400"), http.StatusServiceUnavailable, notConnected)
	ts.wantAnswer(t, "PUT", change("zoom", "5"), http.StatusBadRequest, `{"error":"unknown setting \"zoom\""}`)
}

// stuckCamera takes as long for a frame as the test says.
type stuckCamera struct {
	*testCamera
	frameTime time.Duration
}

func (c stuckCamera) LiveViewFrame() ([]byte, error) {
	time.Sleep(c.frameTime)
	return []byte("frame"), nil
}

func TestChangeWhileTheCameraIsBusy(t *testing.T) {
	const busy = `{"error":"the camera is busy"}` + "\n"
	const magnified = `{"zoom":5,"part":{"x":0.4,"y":0.4,"w":0.2,"h":0.2},"choices":[1,5]}` + "\n"
	iso := change(camera.ISO, "400")
	const magnify = `{"zoom":5,"x":0.5,"y":0.5}`
	for _, tt := range []struct {
		method      string
		path        string
		body        string
		frameTime   time.Duration
		wantWait    time.Duration
		wantCode    int
		wantBody    string
		wantChanges string
		wantZoom    float64
	}{
		{"PUT", "/api/settings", iso, 2999 * time.Millisecond, 2999 * time.Millisecond, http.StatusNoContent, "", "iso=400", 1},
		{"PUT", "/api/settings", iso, 3001 * time.Millisecond, 3 * time.Second, http.StatusServiceUnavailable, busy, "", 1},
		{"GET", "/api/settings", "", 3001 * time.Millisecond, 3 * time.Second, http.StatusServiceUnavailable, busy, "", 1},
		{"PUT", "/api/magnification", magnify, 2999 * time.Millisecond, 2999 * time.Millisecond, http.StatusOK, magnified, "", 5},
		{"PUT", "/api/magnification", magnify, 3001 * time.Millisecond, 3 * time.Second, http.StatusServiceUnavailable, busy, "", 1},
		{"GET", "/api/magnification", "", 3001 * time.Millisecond, 3 * time.Second, http.StatusServiceUnavailable, busy, "", 1},
	} {
		t.Run(tt.method+" "+tt.path+" "+tt.frameTime.String(), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cam := stuckCamera{
					testCamera: newTestCamera(),
					frameTime:  tt.frameTime,
				}
				// The fake turns live view on with its first frame, which a
				// stuckCamera doesn't ask it for.
				if _, err := cam.Fake.LiveViewFrame(); err != nil {
					t.Fatal(err)
				}
				sess := newSession(t, func() (camera.Camera, error) { return cam, nil })
				synctest.Wait()
				viewer, err := sess.Watch()
				if err != nil {
					t.Fatal(err)
				}
				defer viewer.Close()
				// The session is in the middle of its first frame.
				synctest.Wait()

				// Without a network, as synctest's clock needs that.
				began := time.Now()
				answer := httptest.NewRecorder()
				request := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
				New(sess, t.TempDir(), profile.Store{}, nil).routes().ServeHTTP(answer, request)
				if answer.Code != tt.wantCode || answer.Body.String() != tt.wantBody {
					t.Errorf("got %d %s, want %d %s", answer.Code, answer.Body, tt.wantCode, tt.wantBody)
				}
				if waited := time.Since(began); waited != tt.wantWait {
					t.Errorf("the answer came after %v, want %v", waited, tt.wantWait)
				}
				// A change that was answered with "busy" never runs later.
				time.Sleep(10 * time.Second)
				cam.wantCalls(t, 0, tt.wantChanges)
				if zoom, _ := cam.Magnification(); zoom != tt.wantZoom {
					t.Errorf("the camera is at %vx, want %vx", zoom, tt.wantZoom)
				}
			})
		})
	}
}

// settingsOf reads the settings and fails the test on anything but 200.
func (ts *testServer) settingsOf(t *testing.T) (map[camera.Setting]setting, string) {
	t.Helper()
	resp, body := ts.do(t, "GET", "/api/settings", nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("got %d %s, want 200", resp.StatusCode, body)
	}
	var all map[camera.Setting]setting
	if err := json.Unmarshal([]byte(body), &all); err != nil {
		t.Fatal(err)
	}
	return all, body
}

func TestSettingsSlowShutters(t *testing.T) {
	all, _ := startConnected(t, camera.NewFake()).settingsOf(t)
	want := strings.Fields("30 25 20 15 13 10.3 8 6.3 5 4 3.2 2.5 2 1.6 1.3")
	if got := all[camera.Shutter].Slow; !slices.Equal(got, want) {
		t.Errorf("the fake's slow shutters are %q, want %q", got, want)
	}
	// 100 and 8 would read as slower than 1 s.
	for _, name := range []camera.Setting{camera.ISO, camera.Aperture} {
		if got := all[name].Slow; got != nil {
			t.Errorf("the %s has slow %q, want none", name, got)
		}
	}

	odd := newTestCamera()
	odd.settings[camera.Shutter] = offers("1/13", "30 odd 1/13")
	all, _ = startConnected(t, odd).settingsOf(t)
	if got := all[camera.Shutter].Slow; !slices.Equal(got, []string{"30"}) {
		t.Errorf("with a name that doesn't read the slow shutters are %q, want only 30", got)
	}

	if _, body := startConnected(t, newBulbCamera()).settingsOf(t); strings.Contains(body, "slow") {
		t.Errorf("without slow shutters the answer is %s, want no slow in it", body)
	}

	t.Run("a photo at 30", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			fake := camera.NewFake()
			if err := fake.SetSetting(camera.Shutter, "30"); err != nil {
				t.Fatal(err)
			}
			sess := newSession(t, func() (camera.Camera, error) { return fake, nil })
			synctest.Wait()
			began := time.Now()
			w := httptest.NewRecorder()
			New(sess, t.TempDir(), profile.Store{}, nil).routes().ServeHTTP(w, httptest.NewRequest("POST", "/api/captures", strings.NewReader(captureOf("1", "obverse", false))))
			if w.Code != http.StatusCreated {
				t.Errorf("got %d %s, want 201", w.Code, w.Body)
			}
			if took := time.Since(began); took != 30*time.Second {
				t.Errorf("the photo took %v, want 30s", took)
			}
		})
	})
}
