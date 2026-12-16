package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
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

	"github.com/jlegate/coinbench/internal/camera"
	"github.com/jlegate/coinbench/internal/profile"
)

// photoCamera is a testCamera whose photos the test controls. Without data, its
// photo n holds the bytes "photo n", which is no RAW file.
type photoCamera struct {
	*testCamera
	photoMu  sync.Mutex
	shutters []string      // the shutter at each photo
	hold     chan struct{} // a photo waits until it is closed
	during   func()        // runs in the middle of each photo
	failWith error         // what the photo returns
	data     []byte
	ext      string // dng if empty
}

// notRAW is why a photo without data gets no JPEG.
const notRAW = "the photo can't be read as a RAW file: raw: Input/output error"

func newPhotoCamera() *photoCamera {
	return &photoCamera{testCamera: newTestCamera()}
}

func (c *photoCamera) TakePhoto() (camera.Photo, error) {
	// Not through Setting(), which counts the reads.
	c.testCamera.mu.Lock()
	shutter := c.testCamera.settings[camera.Shutter].Value
	c.testCamera.mu.Unlock()
	c.photoMu.Lock()
	c.shutters = append(c.shutters, shutter)
	n, hold, during, fail := len(c.shutters), c.hold, c.during, c.failWith
	data, ext := c.data, c.ext
	c.photoMu.Unlock()

	if during != nil {
		during()
	}
	if hold != nil {
		<-hold
	}
	if fail != nil {
		return camera.Photo{}, fail
	}
	if data == nil {
		data = fmt.Appendf(nil, "photo %d", n)
	}
	if ext == "" {
		ext = "dng"
	}
	return camera.Photo{
		Data: data,
		Ext:  ext,
	}, nil
}

// photos returns how many photos were taken.
func (c *photoCamera) photos() int {
	c.photoMu.Lock()
	defer c.photoMu.Unlock()
	return len(c.shutters)
}

func (c *photoCamera) setPhoto(change func()) {
	c.photoMu.Lock()
	defer c.photoMu.Unlock()
	change()
}

// holdPhotos makes the next photos wait until the returned function is called.
func (c *photoCamera) holdPhotos() (letGo func()) {
	hold := make(chan struct{})
	c.setPhoto(func() { c.hold = hold })
	return sync.OnceFunc(func() {
		c.setPhoto(func() { c.hold = nil })
		close(hold)
	})
}

func (c *photoCamera) wantPhotos(t *testing.T, want int) {
	t.Helper()
	if got := c.photos(); got != want {
		t.Errorf("the camera took %d photos, want %d", got, want)
	}
}

// waitPhotos waits until the camera has started n photos.
func (c *photoCamera) waitPhotos(t *testing.T, n int) {
	t.Helper()
	waitFor(t, fmt.Sprintf("%d photos", n), func() bool {
		return c.photos() >= n
	})
}

// answer is a decoded answer to a capture.
type answer struct {
	code int
	body string
	// The fields of the body.
	Error   string `json:"error"`
	Running string `json:"running"`
	Exists  string `json:"exists"`
	File    string `json:"file"`
	Folder  string `json:"folder"`
	AF      bool   `json:"af"`

	Profile       string   `json:"profile"`
	JPEG          string   `json:"jpeg"`
	WhiteBalance  string   `json:"whiteBalance"`
	ExposureError *float64 `json:"exposureError"`
	Large         bool     `json:"large"`
	Clipped       bool     `json:"clipped"`
	JPEGError     string   `json:"jpegError"`
	RecordError   string   `json:"recordError"`

	Differs []difference `json:"differs"`
}

func decodeAnswer(t *testing.T, code int, body string) answer {
	t.Helper()
	a := answer{
		code: code,
		body: strings.TrimSpace(body),
	}
	if err := json.Unmarshal([]byte(body), &a); err != nil {
		t.Fatalf("the answer %d %q is not JSON: %v", code, body, err)
	}
	return a
}

func (ts *testServer) capture(t *testing.T, body string) answer {
	t.Helper()
	resp, got := ts.send(t, "POST", "/api/captures", body, nil)
	return decodeAnswer(t, resp.StatusCode, got)
}

func captureOf(id, side string, replace bool) string {
	return fmt.Sprintf(`{"id":%q,"side":%q,"replace":%v}`, id, side, replace)
}

// wantSaved checks a 201 for file and that the file holds data, which is no RAW
// file, so there is no JPEG.
func (ts *testServer) wantSaved(t *testing.T, a answer, file, data string) {
	t.Helper()
	want := fmt.Sprintf(`{"file":%q,"folder":%q,"jpegError":%q}`, file, ts.dir, notRAW)
	if a.code != http.StatusCreated || a.body != want {
		t.Errorf("got %d %s, want 201 %s", a.code, a.body, want)
	}
	wantFile(t, filepath.Join(ts.dir, file), data)
}

func wantFile(t *testing.T, path, data string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
		return
	}
	if string(got) != data {
		t.Errorf("%s holds %q, want %q", path, got, data)
	}
}

func wantFiles(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Error(err)
		return
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s holds %q, want %q", dir, got, want)
	}
}

func wantNoFolder(t *testing.T, dir string) {
	t.Helper()
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s was made: %v", dir, err)
	}
}

func skipAsRoot(t *testing.T) {
	t.Helper()
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
}

// readOnly makes dir read-only until the test ends. Also called from the
// session's goroutine, so it doesn't stop the test.
func readOnly(t *testing.T, dir string) {
	t.Helper()
	chmodUntilEnd(t, dir, 0o555)
}

func chmodUntilEnd(t *testing.T, dir string, mode os.FileMode) {
	t.Helper()
	if err := os.Chmod(dir, mode); err != nil {
		t.Error(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
}

func TestCapture(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	ts.wantSaved(t, ts.capture(t, `{"id":"123","side":"obverse"}`), "123-obverse.dng", "photo 1")
	ts.wantSaved(t, ts.capture(t, `{"id":"123","side":"reverse"}`), "123-reverse.dng", "photo 2")
	cam.wantPhotos(t, 2)
	wantFiles(t, ts.dir, "123-obverse.dng", "123-reverse.dng")
	info, err := os.Stat(filepath.Join(ts.dir, "123-obverse.dng"))
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode(); mode != 0o644 {
		t.Errorf("the photo's mode is %v, want 0644", mode)
	}
}

// noExtCamera names its photos without an extension.
type noExtCamera struct {
	*photoCamera
}

func (c noExtCamera) TakePhoto() (camera.Photo, error) {
	photo, err := c.photoCamera.TakePhoto()
	photo.Ext = ""
	return photo, err
}

func TestCaptureWithoutAnExtension(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, noExtCamera{cam})
	ts.wantSaved(t, ts.capture(t, captureOf("123", "obverse", false)), "123-obverse.raw", "photo 1")
	a := ts.capture(t, captureOf("123", "obverse", false))
	want := `{"error":"123-obverse.raw is already there","exists":"123-obverse.raw"}`
	if a.code != http.StatusConflict || a.body != want {
		t.Errorf("got %d %s, want 409 %s", a.code, a.body, want)
	}
	cam.wantPhotos(t, 1)
}

func TestBadCapture(t *testing.T) {
	// 232 bytes of id and "-obverse" make 240.
	longest := strings.Repeat("x", 232)
	for _, tt := range []struct {
		body string
		want string
	}{
		{`{"side":"obverse"}`, "coin id: can't be empty"},
		{`{"id":"   ","side":"obverse"}`, "coin id: can't be empty"},
		{`{"id":"a/b","side":"obverse"}`, "coin id: can't contain a slash or a backslash"},
		{`{"id":"a\\b","side":"obverse"}`, "coin id: can't contain a slash or a backslash"},
		{`{"id":"a..b","side":"obverse"}`, "coin id: can't contain two dots in a row"},
		{`{"id":"a\nb","side":"obverse"}`, "coin id: can't contain control characters"},
		{`{"id":"123"}`, `side must be obverse or reverse, not ""`},
		{`{"id":"123","side":"edge"}`, `side must be obverse or reverse, not "edge"`},
		{`{"id":"123","side":"Obverse"}`, `side must be obverse or reverse, not "Obverse"`},
		{`id=123&side=obverse`, "bad request: invalid character 'i' looking for beginning of value"},
		{``, "bad request: EOF"},
		{captureOf(longest+"x", "obverse", false), "coin id: too long"},
	} {
		t.Run(fmt.Sprintf("%.40s", tt.body), func(t *testing.T) {
			cam := newPhotoCamera()
			withCamera := startConnected(t, cam)
			release := make(chan struct{})
			// A try to connect that doesn't end.
			withoutCamera := startServer(t, func() (camera.Camera, error) {
				<-release
				return openFails()
			})
			// After startServer(), so it runs before the session's Close().
			t.Cleanup(func() { close(release) })
			for _, ts := range []*testServer{withCamera, withoutCamera} {
				a := ts.capture(t, tt.body)
				want := fmt.Sprintf(`{"error":%s}`, mustJSON(t, tt.want))
				if a.code != http.StatusBadRequest || a.body != want {
					t.Errorf("got %d %s, want 400 %s", a.code, a.body, want)
				}
				wantNoFolder(t, ts.dir)
			}
			cam.wantPhotos(t, 0)
		})
	}

	ts := startConnected(t, newPhotoCamera())
	ts.wantSaved(t, ts.capture(t, captureOf(longest, "obverse", false)), longest+"-obverse.dng", "photo 1")
}

func mustJSON(t *testing.T, v any) string {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestCaptureTrimsTheID(t *testing.T) {
	ts := startConnected(t, newPhotoCamera())
	ts.wantSaved(t, ts.capture(t, captureOf(" 123 ", "obverse", false)), "123-obverse.dng", "photo 1")
}

func TestCaptureCreatesTheFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "a", "b")
	ts := startServerIn(t, 0, dir, cameras(newPhotoCamera()))
	waitFor(t, "the camera", func() bool { return ts.session.Status().Connected })
	ts.wantSaved(t, ts.capture(t, captureOf("1", "obverse", false)), "1-obverse.dng", "photo 1")
}

func TestCaptureFolderNotWritable(t *testing.T) {
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	cam := newPhotoCamera()
	ts := startServerIn(t, 0, file, cameras(cam))
	waitFor(t, "the camera", func() bool { return ts.session.Status().Connected })
	a := ts.capture(t, captureOf("1", "obverse", false))
	if want := "can't save to " + file + ": "; a.code != http.StatusInternalServerError || !strings.HasPrefix(a.Error, want) {
		t.Errorf("into a file: got %d %s, want 500 %s...", a.code, a.body, want)
	}
	cam.wantPhotos(t, 0)

	t.Run("read-only", func(t *testing.T) {
		skipAsRoot(t)
		dir := t.TempDir()
		readOnly(t, dir)
		cam := newPhotoCamera()
		ts := startServerIn(t, 0, dir, cameras(cam))
		waitFor(t, "the camera", func() bool { return ts.session.Status().Connected })
		a := ts.capture(t, captureOf("1", "obverse", false))
		if want := "can't save to " + dir + ": "; a.code != http.StatusInternalServerError || !strings.HasPrefix(a.Error, want) {
			t.Errorf("got %d %s, want 500 %s...", a.code, a.body, want)
		}
		cam.wantPhotos(t, 0)
	})

	// writable() passes, existing() can't read the folder.
	t.Run("not listable", func(t *testing.T) {
		skipAsRoot(t)
		dir := t.TempDir()
		chmodUntilEnd(t, dir, 0o300)
		cam := newPhotoCamera()
		ts := startServerIn(t, 0, dir, cameras(cam))
		waitFor(t, "the camera", func() bool { return ts.session.Status().Connected })
		a := ts.capture(t, captureOf("1", "obverse", false))
		if want := "can't save to " + dir + ": "; a.code != http.StatusInternalServerError || !strings.HasPrefix(a.Error, want) {
			t.Errorf("got %d %s, want 500 %s...", a.code, a.body, want)
		}
		cam.wantPhotos(t, 0)
	})
}

func TestCaptureExisting(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	ts.wantSaved(t, ts.capture(t, captureOf("123", "obverse", false)), "123-obverse.dng", "photo 1")

	wantExists := func(a answer, file string) {
		t.Helper()
		want := fmt.Sprintf(`{"error":"%s is already there","exists":%q}`, file, file)
		if a.code != http.StatusConflict || a.body != want {
			t.Errorf("got %d %s, want 409 %s", a.code, a.body, want)
		}
	}
	wantExists(ts.capture(t, captureOf("123", "obverse", false)), "123-obverse.dng")
	cam.wantPhotos(t, 1)
	wantFile(t, filepath.Join(ts.dir, "123-obverse.dng"), "photo 1")

	// Another ending counts.
	if err := os.Rename(filepath.Join(ts.dir, "123-obverse.dng"), filepath.Join(ts.dir, "123-obverse.jpg")); err != nil {
		t.Fatal(err)
	}
	wantExists(ts.capture(t, captureOf("123", "obverse", false)), "123-obverse.jpg")
	cam.wantPhotos(t, 1)
	if err := os.Rename(filepath.Join(ts.dir, "123-obverse.jpg"), filepath.Join(ts.dir, "123-obverse.json")); err != nil {
		t.Fatal(err)
	}
	wantExists(ts.capture(t, captureOf("123", "obverse", false)), "123-obverse.json")
	cam.wantPhotos(t, 1)
	if err := os.Remove(filepath.Join(ts.dir, "123-obverse.json")); err != nil {
		t.Fatal(err)
	}

	for _, name := range []string{
		"1123-obverse.dng",
		"123-obverse-2.dng",
		"123-reverse.dng",
		"123-obverse.dng.xmp",
		"123-obverse.x-obverse.dng",
		"123-obverse.",
		"123-obverse",
	} {
		if err := os.WriteFile(filepath.Join(ts.dir, name), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ts.wantSaved(t, ts.capture(t, captureOf("123", "obverse", false)), "123-obverse.dng", "photo 2")

	ts.wantSaved(t, ts.capture(t, captureOf("123", "obverse", true)), "123-obverse.dng", "photo 3")

	if err := os.WriteFile(filepath.Join(ts.dir, "2026.002-obverse.jpg"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	ts.wantSaved(t, ts.capture(t, captureOf("2026.001", "obverse", false)), "2026.001-obverse.dng", "photo 4")
	if err := os.Rename(filepath.Join(ts.dir, "2026.001-obverse.dng"), filepath.Join(ts.dir, "2026.001-obverse.jpg")); err != nil {
		t.Fatal(err)
	}
	wantExists(ts.capture(t, captureOf("2026.001", "obverse", false)), "2026.001-obverse.jpg")
	cam.wantPhotos(t, 4)
}

func TestCaptureOntoAFolder(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	if err := os.MkdirAll(filepath.Join(ts.dir, "123-obverse.dng"), 0o755); err != nil {
		t.Fatal(err)
	}
	a := ts.capture(t, captureOf("123", "obverse", true))
	if want := "the photo was taken but not saved as 123-obverse.dng: "; a.code != http.StatusInternalServerError || !strings.HasPrefix(a.Error, want) {
		t.Errorf("got %d %s, want 500 %s...", a.code, a.body, want)
	}
	cam.wantPhotos(t, 1)
}

func TestCaptureFileAppears(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	path := filepath.Join(ts.dir, "123-obverse.dng")
	cam.setPhoto(func() {
		cam.during = func() {
			if err := os.WriteFile(path, []byte("other"), 0o644); err != nil {
				t.Error(err)
			}
		}
	})
	a := ts.capture(t, captureOf("123", "obverse", false))
	want := `{"error":"123-obverse.dng is already there","exists":"123-obverse.dng"}`
	if a.code != http.StatusConflict || a.body != want {
		t.Errorf("got %d %s, want 409 %s", a.code, a.body, want)
	}
	wantFile(t, path, "other")
}

func TestCaptureSaveFails(t *testing.T) {
	skipAsRoot(t)
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	cam.setPhoto(func() { cam.during = func() { readOnly(t, ts.dir) } })
	a := ts.capture(t, captureOf("123", "obverse", false))
	if want := "the photo was taken but not saved as 123-obverse.dng: "; a.code != http.StatusInternalServerError || !strings.HasPrefix(a.Error, want) {
		t.Errorf("got %d %s, want 500 %s...", a.code, a.body, want)
	}
	wantFiles(t, ts.dir)
}

func TestCaptureWhileOneRuns(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	letGo := cam.holdPhotos()
	defer letGo()
	first := make(chan answer, 1)
	go func() {
		resp, body := ts.send(t, "POST", "/api/captures", captureOf("1", "obverse", false), nil)
		first <- decodeAnswer(t, resp.StatusCode, body)
	}()
	cam.waitPhotos(t, 1)

	const running = `{"error":"a photo is being taken","running":"capture"}`
	for _, body := range []string{captureOf("1", "obverse", false), captureOf("2", "reverse", true)} {
		began := time.Now()
		if a := ts.capture(t, body); a.code != http.StatusConflict || a.body != running {
			t.Errorf("%s: got %d %s, want 409 %s", body, a.code, a.body, running)
		}
		if took := time.Since(began); took > time.Second {
			t.Errorf("%s was answered after %v, want at once", body, took)
		}
	}
	_, status := ts.do(t, "GET", "/api/status", nil)
	if want := `{"camera":{"connected":true,"model":"Fake camera"},"running":"capture"}`; strings.TrimSpace(status) != want {
		t.Errorf("the status is %s, want %s", status, want)
	}

	letGo()
	ts.wantSaved(t, <-first, "1-obverse.dng", "photo 1")
	cam.wantPhotos(t, 1)

	cam.setPhoto(func() { cam.failWith = camera.ErrNotManual })
	if a, want := ts.capture(t, captureOf("2", "obverse", false)), `{"error":"the mode dial is not on M"}`; a.code != http.StatusConflict || a.body != want {
		t.Errorf("off M: got %d %s, want 409 %s", a.code, a.body, want)
	}
}

func TestSlotIsFreeWithTheAnswer(t *testing.T) {
	ts := startConnected(t, newPhotoCamera())
	for i := range 20 {
		id := fmt.Sprint(i)
		ts.wantSaved(t, ts.capture(t, captureOf(id, "obverse", false)), id+"-obverse.dng", fmt.Sprintf("photo %d", i+1))
		if _, status := ts.do(t, "GET", "/api/status", nil); strings.TrimSpace(status) != connected {
			t.Errorf("after photo %d the status is %s, want %s", i+1, status, connected)
		}
	}
}

func TestSlotIsFreedAfterAFailure(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	n := 0
	next := func(after string) {
		t.Helper()
		n++
		cam.setPhoto(func() {
			cam.failWith = nil
			cam.during = nil
		})
		id := fmt.Sprintf("next%d", n)
		if a := ts.capture(t, captureOf(id, "obverse", false)); a.code != http.StatusCreated {
			t.Errorf("after %s: got %d %s, want 201", after, a.code, a.body)
		}
	}

	cam.setPhoto(func() { cam.failWith = errors.New("boom") })
	if a := ts.capture(t, captureOf("1", "obverse", false)); a.code != http.StatusInternalServerError {
		t.Errorf("a failed photo: got %d %s, want 500", a.code, a.body)
	}
	next("a failed photo")

	if a := ts.capture(t, captureOf("next1", "obverse", false)); a.code != http.StatusConflict || a.Exists == "" {
		t.Errorf("a photo that is there: got %d %s, want 409 with exists", a.code, a.body)
	}
	next("a photo that is there")

	t.Run("a failed save", func(t *testing.T) {
		skipAsRoot(t)
		cam.setPhoto(func() { cam.during = func() { readOnly(t, ts.dir) } })
		if a := ts.capture(t, captureOf("2", "obverse", false)); a.code != http.StatusInternalServerError {
			t.Errorf("got %d %s, want 500", a.code, a.body)
		}
		os.Chmod(ts.dir, 0o755)
		next("a failed save")
	})
}

func TestCaptureWhenTheCameraFails(t *testing.T) {
	for _, tt := range []struct {
		fail error
		want int
	}{
		{camera.ErrNotManual, http.StatusConflict},
		{errors.New("the camera said no"), http.StatusInternalServerError},
		{fmt.Errorf("the cable: %w", camera.ErrDisconnected), http.StatusServiceUnavailable},
		{fmt.Errorf("take a photo: %w: libgphoto2 error -110: I/O in progress", camera.ErrNotReady), http.StatusServiceUnavailable},
	} {
		cam := newPhotoCamera()
		cam.failWith = tt.fail
		ts := startConnected(t, cam)
		a := ts.capture(t, captureOf("1", "obverse", false))
		if want := fmt.Sprintf(`{"error":%q}`, tt.fail); a.code != tt.want || a.body != want {
			t.Errorf("got %d %s, want %d %s", a.code, a.body, tt.want, want)
		}
		cam.wantPhotos(t, 1)
		wantFiles(t, ts.dir)
	}

	t.Run("no camera", func(t *testing.T) {
		release := make(chan struct{})
		// A try to connect that doesn't end.
		stuck := func() (camera.Camera, error) {
			<-release
			return openFails()
		}
		free := sync.OnceFunc(func() { close(release) })
		const want = `{"error":"camera is not connected"}`
		ts := startServer(t, stuck)
		// After startServer(), so it runs before the session's Close().
		t.Cleanup(free)
		began := time.Now()
		if a := ts.capture(t, captureOf("1", "obverse", false)); a.code != http.StatusServiceUnavailable || a.body != want {
			t.Errorf("got %d %s, want 503 %s", a.code, a.body, want)
		}
		if took := time.Since(began); took > time.Second {
			t.Errorf("answered after %v, want at once", took)
		}
		wantNoFolder(t, ts.dir)

		// Not a question about a photo that can't be taken.
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "1-obverse.dng"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		ts = startServerIn(t, 0, dir, stuck)
		t.Cleanup(free)
		if a := ts.capture(t, captureOf("1", "obverse", false)); a.code != http.StatusServiceUnavailable || a.body != want {
			t.Errorf("with the photo there: got %d %s, want 503 %s", a.code, a.body, want)
		}
	})
}

func TestCaptureAF(t *testing.T) {
	fake := camera.NewFake()
	ts := startConnected(t, fake)
	fake.SetAF(true)
	a := ts.capture(t, captureOf("1", "obverse", false))
	if want := fmt.Sprintf(`{"file":"1-obverse.dng","folder":%q,"af":true,"jpeg":"1-obverse.jpg","whiteBalance":"camera"}`, ts.dir); a.code != http.StatusCreated || a.body != want {
		t.Errorf("on AF: got %d %s, want 201 %s", a.code, a.body, want)
	}
	fake.SetAF(false)
	a = ts.capture(t, captureOf("2", "obverse", false))
	if want := fmt.Sprintf(`{"file":"2-obverse.dng","folder":%q,"jpeg":"2-obverse.jpg","whiteBalance":"camera"}`, ts.dir); a.code != http.StatusCreated || a.body != want {
		t.Errorf("on MF: got %d %s, want 201 %s", a.code, a.body, want)
	}
}

func TestCaptureAfterTheBrowserLeft(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	letGo := cam.holdPhotos()
	defer letGo()
	ctx, leave := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, "POST", fmt.Sprintf("http://127.0.0.1:%d/api/captures", ts.port), strings.NewReader(captureOf("1", "obverse", false)))
	if err != nil {
		t.Fatal(err)
	}
	sent := make(chan error, 1)
	go func() {
		resp, err := ts.client.Do(req)
		if err == nil {
			resp.Body.Close()
		}
		sent <- err
	}()
	cam.waitPhotos(t, 1)
	leave()
	if err := <-sent; !errors.Is(err, context.Canceled) {
		t.Fatalf("the request ended with %v, want context.Canceled", err)
	}

	letGo()
	waitFor(t, "the slot to be free", func() bool { return ts.server.Running() == "" })
	wantFile(t, filepath.Join(ts.dir, "1-obverse.dng"), "photo 1")
}

// busyPhotoCamera takes as long for a frame as the test says.
type busyPhotoCamera struct {
	*photoCamera
	frameTime time.Duration
}

func (c busyPhotoCamera) LiveViewFrame() ([]byte, error) {
	time.Sleep(c.frameTime)
	return []byte("frame"), nil
}

// startBusy returns a server whose session is in the middle of its first
// frame. It needs a synctest bubble.
func startBusy(t *testing.T, frameTime time.Duration) (*photoCamera, *Server) {
	t.Helper()
	cam := newPhotoCamera()
	sess := newSession(t, func() (camera.Camera, error) {
		return busyPhotoCamera{
			photoCamera: cam,
			frameTime:   frameTime,
		}, nil
	})
	synctest.Wait()
	viewer, err := sess.Watch()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(viewer.Close)
	synctest.Wait()
	return cam, New(sess, t.TempDir(), profile.Store{}, nil)
}

func TestCaptureWhileTheCameraIsBusy(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cam, server := startBusy(t, 3001*time.Millisecond)
		// Without a network, as synctest's clock needs that.
		began := time.Now()
		w := httptest.NewRecorder()
		server.routes().ServeHTTP(w, httptest.NewRequest("POST", "/api/captures", strings.NewReader(captureOf("1", "obverse", false))))
		if want := `{"error":"the camera is busy"}` + "\n"; w.Code != http.StatusServiceUnavailable || w.Body.String() != want {
			t.Errorf("got %d %s, want 503 %s", w.Code, w.Body, want)
		}
		if waited := time.Since(began); waited != 3*time.Second {
			t.Errorf("the answer came after %v, want 3s", waited)
		}
		time.Sleep(10 * time.Second)
		cam.wantPhotos(t, 0)
		if job := server.Running(); job != "" {
			t.Errorf("%q still runs", job)
		}
	})
}

func TestNoPhotoAfterStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cam, server := startBusy(t, 2*time.Second)
		// The server's context, which ends on Ctrl-C.
		ctx, stop := context.WithCancel(t.Context())
		w := httptest.NewRecorder()
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			req := httptest.NewRequestWithContext(ctx, "POST", "/api/captures", strings.NewReader(captureOf("1", "obverse", false)))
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

func TestSettingsDuringALongPhoto(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cam := newPhotoCamera()
		started := make(chan time.Time, 1)
		cam.during = func() {
			started <- time.Now()
			time.Sleep(34 * time.Second)
		}
		sess := newSession(t, func() (camera.Camera, error) { return cam, nil })
		synctest.Wait()
		viewer, err := sess.Watch()
		if err != nil {
			t.Fatal(err)
		}
		defer viewer.Close()
		server := New(sess, t.TempDir(), profile.Store{}, nil)
		send := func(method, path, body string) *httptest.ResponseRecorder {
			w := httptest.NewRecorder()
			server.routes().ServeHTTP(w, httptest.NewRequest(method, path, strings.NewReader(body)))
			return w
		}

		photo := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			photo <- send("POST", "/api/captures", captureOf("1", "obverse", false))
		}()
		start := <-started
		time.Sleep(time.Second)

		const busy = `{"error":"the camera is busy"}` + "\n"
		for _, req := range []struct {
			method string
			path   string
			body   string
		}{
			{"GET", "/api/settings", ""},
			{"PUT", "/api/settings", change(camera.ISO, "400")},
			{"PUT", "/api/magnification", `{"zoom":5,"x":0.5,"y":0.5}`},
		} {
			began := time.Now()
			if status := send("GET", "/api/status", ""); time.Since(began) != 0 || !strings.Contains(status.Body.String(), `"running":"capture"`) {
				t.Errorf("the status after %v: %s, after waiting %v", time.Since(start), status.Body, time.Since(began))
			}
			w := send(req.method, req.path, req.body)
			if w.Code != http.StatusServiceUnavailable || w.Body.String() != busy {
				t.Errorf("%s %s: got %d %s, want 503 %s", req.method, req.path, w.Code, w.Body, busy)
			}
			if waited := time.Since(began); waited != 3*time.Second {
				t.Errorf("%s %s was answered after %v, want 3s", req.method, req.path, waited)
			}
		}

		// 2 s before the end of the photo.
		time.Sleep(time.Until(start.Add(32 * time.Second)))
		read := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			read <- send("GET", "/api/settings", "")
		}()
		changed := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			changed <- send("PUT", "/api/settings", change(camera.ISO, "400"))
		}()
		time.Sleep(time.Until(start.Add(34*time.Second - time.Millisecond)))
		cam.wantCalls(t, 0, "")

		if w := <-photo; w.Code != http.StatusCreated {
			t.Errorf("the photo: got %d %s", w.Code, w.Body)
		}
		if w := <-read; w.Code != http.StatusOK {
			t.Errorf("the read at the end: got %d %s", w.Code, w.Body)
		}
		if w := <-changed; w.Code != http.StatusNoContent {
			t.Errorf("the change at the end: got %d %s", w.Code, w.Body)
		}
		if took := time.Since(start); took != 34*time.Second {
			t.Errorf("they were answered after %v, want 34s", took)
		}
		cam.wantCalls(t, 3, "iso=400")
		if zoom, _ := cam.Magnification(); zoom != 1 {
			t.Errorf("the camera is at %vx, want the busy change never made", zoom)
		}
	})
}

func TestLiveDuringAPhoto(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	// Without the client's timeout, which would end the stream.
	req, err := http.NewRequestWithContext(t.Context(), "GET", fmt.Sprintf("http://127.0.0.1:%d/live.mjpg?id=s1", ts.port), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := (&http.Client{Transport: &http.Transport{}}).Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	parts := partReader(t, resp)
	readFrame(t, parts)
	frames := make(chan time.Time, 1000)
	go func() {
		defer close(frames)
		for {
			if _, err := parts.NextPart(); err != nil {
				return
			}
			frames <- time.Now()
		}
	}()

	letGo := cam.holdPhotos()
	defer letGo()
	photo := make(chan answer, 1)
	go func() {
		resp, body := ts.send(t, "POST", "/api/captures", captureOf("1", "obverse", false), nil)
		photo <- decodeAnswer(t, resp.StatusCode, body)
	}()
	cam.waitPhotos(t, 1)
	held := time.Now()
	// Longer than a frame's write deadline.
	time.Sleep(frameWriteTimeout + 500*time.Millisecond)
	ts.waitStatus(t, "?stream=s1", `{"camera":{"connected":true,"model":"Fake camera"},"streaming":true,"running":"capture"}`)
	// The frame that the session had before the photo can still come.
	for len(frames) > 0 {
		if at := <-frames; at.Sub(held) > 200*time.Millisecond {
			t.Errorf("a frame came %v into the photo", at.Sub(held))
		}
	}

	letGo()
	if a := <-photo; a.code != http.StatusCreated {
		t.Errorf("the photo: got %d %s", a.code, a.body)
	}
	for i := range 3 {
		select {
		case _, ok := <-frames:
			if !ok {
				t.Fatalf("the stream ended after the photo, before frame %d", i+1)
			}
		case <-time.After(clientTimeout):
			t.Fatalf("no frame %d after the photo", i+1)
		}
	}
}

func TestWait(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	ts.server.Wait(t.Context()) // nothing runs

	letGo := cam.holdPhotos()
	defer letGo()
	photo := make(chan answer, 1)
	go func() {
		resp, body := ts.send(t, "POST", "/api/captures", captureOf("1", "obverse", false), nil)
		photo <- decodeAnswer(t, resp.StatusCode, body)
	}()
	cam.waitPhotos(t, 1)

	short, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	began := time.Now()
	ts.server.Wait(short)
	if took := time.Since(began); took < 100*time.Millisecond || took > time.Second {
		t.Errorf("Wait() with a 100ms limit returned after %v", took)
	}
	if job := ts.server.Running(); job != "capture" {
		t.Errorf("after the limit %q runs, want the capture", job)
	}

	waited := make(chan struct{})
	go func() {
		defer close(waited)
		ts.server.Wait(t.Context())
	}()
	select {
	case <-waited:
		t.Fatal("Wait() returned during the photo")
	case <-time.After(100 * time.Millisecond):
	}
	letGo()
	select {
	case <-waited:
	case <-time.After(clientTimeout):
		t.Fatal("Wait() didn't return after the photo")
	}
	wantFile(t, filepath.Join(ts.dir, "1-obverse.dng"), "photo 1")
	<-photo
}
