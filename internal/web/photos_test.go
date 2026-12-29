package web

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/record"
)

// photoFolder returns a server without a camera, the profile macro, and the
// photo 1-obverse.dng of a background at 0.4.
func photoFolder(t *testing.T) *testServer {
	t.Helper()
	ts := startServer(t, openFails)
	if err := os.MkdirAll(ts.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ts.saveProfile(t, testProfile())
	writeFile(t, ts.dir, "1-obverse.dng", string(testPhoto(0.4, 0.4, 0.4).DNG()))
	return ts
}

func writeFile(t *testing.T, dir, name, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func saveRecord(t *testing.T, dir, base string, r record.Record) {
	t.Helper()
	if err := record.Save(dir, base, r, true); err != nil {
		t.Fatal(err)
	}
}

// levelProfile is the profile macro with another JPEG level.
func levelProfile(level float64) profile.Profile {
	p := testProfile()
	p.JPEGLevel = level
	return p
}

// folderState returns what dir holds: each file's bytes and time, and what
// else is there.
func folderState(t *testing.T, dir string) map[string]string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	state := make(map[string]string)
	for _, entry := range entries {
		info, err := entry.Info()
		if err != nil {
			t.Fatal(err)
		}
		if !entry.Type().IsRegular() {
			state[entry.Name()] = info.Mode().Type().String()
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		state[entry.Name()] = fmt.Sprintf("%s at %v", data, info.ModTime())
	}
	return state
}

func wantState(t *testing.T, dir string, want map[string]string) {
	t.Helper()
	got := folderState(t, dir)
	if !maps.Equal(got, want) {
		t.Errorf("%s holds %q, want it unchanged", dir, slices.Sorted(maps.Keys(got)))
		for name, data := range want {
			if got[name] != data {
				t.Errorf("%s changed", name)
			}
		}
	}
}

// jpegAnswer is a decoded answer to POST /api/jpegs.
type jpegAnswer struct {
	answer
	JPEGLevel float64  `json:"jpegLevel"`
	SameName  []string `json:"sameName"`
}

func (ts *testServer) makeJPEG(t *testing.T, body string) jpegAnswer {
	t.Helper()
	resp, got := ts.send(t, "POST", "/api/jpegs", body, nil)
	a := jpegAnswer{answer: answer{
		code: resp.StatusCode,
		body: strings.TrimSpace(got),
	}}
	if err := json.Unmarshal([]byte(got), &a); err != nil {
		t.Fatalf("the answer %d %q is not JSON: %v", resp.StatusCode, got, err)
	}
	return a
}

func jpegOf(file, profile string, replace bool) string {
	return fmt.Sprintf(`{"file":%q,"profile":%q,"replace":%v}`, file, profile, replace)
}

func (ts *testServer) wantPhotoList(t *testing.T, photos string) {
	t.Helper()
	resp, body := ts.do(t, "GET", "/api/photos", nil)
	want := fmt.Sprintf(`{"folder":%q,"photos":%s}`, ts.dir, photos)
	if got := strings.TrimSpace(body); resp.StatusCode != http.StatusOK || got != want {
		t.Errorf("got %d %s,\nwant 200 %s", resp.StatusCode, got, want)
	}
}

func TestPhotoBase(t *testing.T) {
	tests := []struct {
		name string
		base string // "" if name is not a saved photo
	}{
		{"1-obverse.dng", "1-obverse"},
		{"2019.00178-reverse.cr2", "2019.00178-reverse"},
		{"x-obverse.CR2", "x-obverse"},
		{"x-obverse", ""},
		{"x-obverse.", ""},
		{"x-obverse.jpg", ""},
		{"x-obverse.JPEG", ""},
		{"x-obverse.json", ""},
		{"x.cr2", ""},
		{"x-side.cr2", ""},
		{"-obverse.cr2", ""},
		{"x-obverse.cr2.jpg", ""},
		{"../x-obverse.cr2", ""},
		{"a/b-obverse.cr2", ""},
		{"", ""},
	}
	for _, tt := range tests {
		base, ok := photoBase(tt.name)
		if base != tt.base || ok != (tt.base != "") {
			t.Errorf("photoBase(%q) = %q, %v, want %q, %v", tt.name, base, ok, tt.base, tt.base != "")
		}
	}
}

func TestPhotoList(t *testing.T) {
	ts := photoFolder(t)
	dir := ts.dir
	writeFile(t, dir, "1-obverse.jpg", "old JPEG")
	saveRecord(t, dir, "1-obverse", record.Record{Profile: levelProfile(0.45)})
	writeFile(t, dir, "2-reverse.cr2", "photo")
	writeFile(t, dir, "2020.00027-obverse.dng", "photo")
	writeFile(t, dir, "3-obverse.dng", "photo")
	writeFile(t, dir, "3-obverse.json", "{")
	_, broken := record.Load(dir, "3-obverse")
	writeFile(t, dir, "4-reverse.dng", "photo")
	writeFile(t, dir, "4-reverse.png", "photo")
	for _, name := range []string{
		"5-obverse.JPG",
		"5-obverse.jpeg",
		"5-obverse.JSON",
		"6-obverse-white.jpg",
		"7.dng",
		"7-front.dng",
		"-obverse.dng",
		"8-obverse",
		"8-reverse.",
		".coinbench-123.tmp",
		"a..b-obverse.cr2",
	} {
		writeFile(t, dir, name, "photo")
	}
	if err := os.Mkdir(filepath.Join(dir, "9-obverse.dng"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("1-obverse.dng", filepath.Join(dir, "10-obverse.dng")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "11-obverse.dng", "photo")
	if err := os.Symlink("1-obverse.json", filepath.Join(dir, "11-obverse.json")); err != nil {
		t.Fatal(err)
	}

	ts.wantPhotoList(t, `[`+
		`{"file":"1-obverse.dng","jpeg":true,"profile":"macro","jpegLevel":0.45},`+
		`{"file":"11-obverse.dng","recordError":"11-obverse.json: it is not a regular file"},`+
		`{"file":"2-reverse.cr2"},`+
		`{"file":"2020.00027-obverse.dng"},`+
		fmt.Sprintf(`{"file":"3-obverse.dng","recordError":%q},`, broken)+
		`{"file":"4-reverse.dng","sameName":["4-reverse.png"]},`+
		`{"file":"4-reverse.png","sameName":["4-reverse.dng"]}]`)
}

func TestPhotoListWithoutAFolder(t *testing.T) {
	ts := startServer(t, openFails)
	ts.wantPhotoList(t, `[]`)
	wantNoFolder(t, ts.dir)
}

func TestPhotoListFails(t *testing.T) {
	skipAsRoot(t)
	ts := photoFolder(t)
	chmodUntilEnd(t, ts.dir, 0o300)
	resp, body := ts.do(t, "GET", "/api/photos", nil)
	if resp.StatusCode != http.StatusInternalServerError || !strings.Contains(body, "can't read "+ts.dir) {
		t.Errorf("got %d %s, want 500 and the reason", resp.StatusCode, body)
	}
}

func TestPhotoListDuringAPhoto(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	letGo := hold(t, cam)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ts.capture(t, captureOf("1", "obverse", false))
	}()
	cam.waitPhotos(t, 1)
	ts.wantPhotoList(t, `[]`)
	letGo()
	<-done
	ts.wantPhotoList(t, `[{"file":"1-obverse.dng"}]`)
}

// From the issue: with a record, the JPEG is made with the copy in it.
func TestJPEGWithTheRecord(t *testing.T) {
	ts := photoFolder(t)
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	old := record.Record{Profile: levelProfile(0.6)}
	saveRecord(t, ts.dir, "1-obverse", old)
	ts.saveProfile(t, levelProfile(0.3))

	a := ts.makeJPEG(t, `{"file":"1-obverse.dng","replace":true}`)
	if a.code != http.StatusCreated || a.File != "1-obverse.dng" || a.JPEG != "1-obverse.jpg" || a.Folder != ts.dir || a.Profile != "macro" || a.JPEGLevel != 0.6 {
		t.Errorf("got %d %s, want 201 with the record's profile", a.code, a.body)
	}
	if a.ExposureError == nil || math.Abs(*a.ExposureError) > 0.001 || a.Large || a.RecordError != "" {
		t.Errorf("got %s, want an exposure error near 0 and no warning", a.body)
	}
	wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 0.6, 0.6, 0.6)
	wantRecord(t, ts.dir, "1-obverse", old.Profile)
	wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.jpg", "1-obverse.json")
}

func TestJPEGWithAProfile(t *testing.T) {
	ts := photoFolder(t)
	saveRecord(t, ts.dir, "1-obverse", record.Record{Profile: levelProfile(0.6)})
	tinted := testProfile()
	tinted.Name = "tinted"
	tinted.Tint = profile.RB{R: 0.9, B: 1.1}
	ts.saveProfile(t, tinted)

	a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "tinted", true))
	if a.code != http.StatusCreated || a.Profile != "tinted" || a.JPEGLevel != 0.8 || a.RecordError != "" {
		t.Errorf("got %d %s, want 201 with the profile tinted", a.code, a.body)
	}
	wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 0.72, 0.8, 0.88)
	wantRecord(t, ts.dir, "1-obverse", tinted)
}

// From the issue.
func TestJPEGWithoutARecordOrAProfile(t *testing.T) {
	ts := photoFolder(t)
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	before := folderState(t, ts.dir)
	for _, body := range []string{`{"file":"1-obverse.dng"}`, jpegOf("1-obverse.dng", "", true)} {
		a := ts.makeJPEG(t, body)
		if want := `{"error":"this photo has no photo record, so choose a profile"}`; a.code != http.StatusBadRequest || a.body != want {
			t.Errorf("%s: got %d %s, want 400 %s", body, a.code, a.body, want)
		}
	}
	wantState(t, ts.dir, before)
}

// From the issue: an existing JPEG is kept until the request says to replace it.
func TestJPEGThatExists(t *testing.T) {
	ts := photoFolder(t)
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	saveRecord(t, ts.dir, "1-obverse", record.Record{Profile: levelProfile(0.6)})
	before := folderState(t, ts.dir)
	for _, body := range []string{jpegOf("1-obverse.dng", "macro", false), `{"file":"1-obverse.dng"}`} {
		a := ts.makeJPEG(t, body)
		if want := `{"error":"1-obverse.jpg is already there","exists":"1-obverse.jpg"}`; a.code != http.StatusConflict || a.body != want {
			t.Errorf("%s: got %d %s, want 409 %s", body, a.code, a.body, want)
		}
	}
	wantState(t, ts.dir, before)

	if a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", true)); a.code != http.StatusCreated {
		t.Errorf("with replace: got %d %s, want 201", a.code, a.body)
	}
	wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 0.8, 0.8, 0.8)
	wantRecord(t, ts.dir, "1-obverse", testProfile())
}

func TestJPEGOntoAFolder(t *testing.T) {
	ts := photoFolder(t)
	if err := os.Mkdir(filepath.Join(ts.dir, "1-obverse.jpg"), 0o755); err != nil {
		t.Fatal(err)
	}
	before := folderState(t, ts.dir)
	if a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", false)); a.code != http.StatusConflict || a.Exists != "1-obverse.jpg" {
		t.Errorf("got %d %s, want 409 with exists", a.code, a.body)
	}
	wantState(t, ts.dir, before)
}

func TestJPEGLoneRecord(t *testing.T) {
	ts := photoFolder(t)
	saveRecord(t, ts.dir, "1-obverse", record.Record{Profile: levelProfile(0.6)})
	before := folderState(t, ts.dir)
	a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", false))
	if want := `{"error":"1-obverse.json is already there","exists":"1-obverse.json"}`; a.code != http.StatusConflict || a.body != want {
		t.Errorf("got %d %s, want 409 %s", a.code, a.body, want)
	}
	wantState(t, ts.dir, before)

	if a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", true)); a.code != http.StatusCreated {
		t.Errorf("with replace: got %d %s, want 201", a.code, a.body)
	}
	wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.jpg", "1-obverse.json")
	wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 0.8, 0.8, 0.8)
	wantRecord(t, ts.dir, "1-obverse", testProfile())
}

// From the issue: a name can't reach outside the folder.
func TestJPEGNameOutsideTheFolder(t *testing.T) {
	ts := photoFolder(t)
	parent := filepath.Dir(ts.dir)
	outside := t.TempDir()
	dng := string(testPhoto(0.4, 0.4, 0.4).DNG())
	writeFile(t, parent, "x-obverse.cr2", dng)
	writeFile(t, outside, "2-obverse.dng", dng)
	if err := os.Symlink(filepath.Join(outside, "2-obverse.dng"), filepath.Join(ts.dir, "2-obverse.dng")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(ts.dir, "a"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(ts.dir, "a"), "b-obverse.cr2", dng)
	before := folderState(t, ts.dir)
	beforeParent := folderState(t, parent)
	beforeOutside := folderState(t, outside)

	for _, tt := range []struct {
		file   string
		want   int
		reason string // part of the error
	}{
		{"../x-obverse.cr2", http.StatusBadRequest, "file: can't contain a slash"},
		{"a/b-obverse.cr2", http.StatusBadRequest, "file: can't contain a slash"},
		{`a\b-obverse.cr2`, http.StatusBadRequest, ""},
		{filepath.Join(ts.dir, "1-obverse.dng"), http.StatusBadRequest, ""},
		{"1\x01-obverse.dng", http.StatusBadRequest, ""},
		{"1-obverse.dng\n", http.StatusBadRequest, ""},
		{"", http.StatusBadRequest, ""},
		{"1-obverse.jpg", http.StatusBadRequest, ""},
		{"1-obverse.JSON", http.StatusBadRequest, ""},
		{"1-front.dng", http.StatusBadRequest, "1-front.dng is not a saved photo"},
		{"2-obverse.dng", http.StatusNotFound, "there is no photo 2-obverse.dng in " + ts.dir},
		{"3-obverse.dng", http.StatusNotFound, "there is no photo 3-obverse.dng"},
	} {
		if a := ts.makeJPEG(t, jpegOf(tt.file, "macro", true)); a.code != tt.want || a.Error == "" || !strings.Contains(a.Error, tt.reason) {
			t.Errorf("%q: got %d %s, want %d and the reason %q", tt.file, a.code, a.body, tt.want, tt.reason)
		}
	}
	wantState(t, ts.dir, before)
	wantState(t, parent, beforeParent)
	wantState(t, outside, beforeOutside)
}

// From the issue: the RAW file is never changed.
func TestJPEGLeavesTheRAWFile(t *testing.T) {
	ts := photoFolder(t)
	path := filepath.Join(ts.dir, "1-obverse.dng")
	long := time.Now().Add(-time.Hour)
	if err := os.Chtimes(path, long, long); err != nil {
		t.Fatal(err)
	}
	tiny := testProfile()
	tiny.Name = "tiny"
	tiny.SamplingRegion.W = 0.001
	tiny.SamplingRegion.H = 0.001
	ts.saveProfile(t, tiny)
	photo := folderState(t, ts.dir)["1-obverse.dng"]

	for _, tt := range []struct {
		name string
		body string
		want int
	}{
		{"made", jpegOf("1-obverse.dng", "macro", false), http.StatusCreated},
		{"refused", jpegOf("1-obverse.dng", "macro", false), http.StatusConflict},
		{"failed", jpegOf("1-obverse.dng", "tiny", true), http.StatusUnprocessableEntity},
		{"replaced", jpegOf("1-obverse.dng", "macro", true), http.StatusCreated},
	} {
		if a := ts.makeJPEG(t, tt.body); a.code != tt.want {
			t.Errorf("%s: got %d %s, want %d", tt.name, a.code, a.body, tt.want)
		}
		if got := folderState(t, ts.dir)["1-obverse.dng"]; got != photo {
			t.Errorf("%s: the RAW file changed", tt.name)
		}
	}
}

// From the issue: the same record gives the same JPEG.
func TestSameRecordSameJPEG(t *testing.T) {
	ts := photoFolder(t)
	saveRecord(t, ts.dir, "1-obverse", record.Record{Profile: levelProfile(0.6)})
	var jpegs, records []string
	for range 2 {
		if a := ts.makeJPEG(t, `{"file":"1-obverse.dng","replace":true}`); a.code != http.StatusCreated {
			t.Fatalf("got %d %s, want 201", a.code, a.body)
		}
		jpeg, err := os.ReadFile(filepath.Join(ts.dir, "1-obverse.jpg"))
		if err != nil {
			t.Fatal(err)
		}
		rec, err := os.ReadFile(filepath.Join(ts.dir, "1-obverse.json"))
		if err != nil {
			t.Fatal(err)
		}
		jpegs = append(jpegs, string(jpeg))
		records = append(records, string(rec))
	}
	if jpegs[0] != jpegs[1] {
		t.Error("the second JPEG differs from the first")
	}
	if records[0] != records[1] {
		t.Errorf("the second record is %s, want %s", records[1], records[0])
	}
}

func TestJPEGLevel(t *testing.T) {
	ts := photoFolder(t)
	before := folderState(t, ts.profiles.Dir)
	a := ts.makeJPEG(t, `{"file":"1-obverse.dng","profile":"macro","jpegLevel":0.5}`)
	if a.code != http.StatusCreated || a.JPEGLevel != 0.5 {
		t.Errorf("got %d %s, want 201 at 0.5", a.code, a.body)
	}
	wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 0.5, 0.5, 0.5)
	wantRecord(t, ts.dir, "1-obverse", levelProfile(0.5))
	wantState(t, ts.profiles.Dir, before)

	// Without a profile, it replaces the record's.
	if a := ts.makeJPEG(t, `{"file":"1-obverse.dng","jpegLevel":1,"replace":true}`); a.code != http.StatusCreated || a.JPEGLevel != 1 {
		t.Errorf("at 1: got %d %s, want 201 at 1", a.code, a.body)
	}
	wantRecord(t, ts.dir, "1-obverse", levelProfile(1))

	photos := folderState(t, ts.dir)
	for _, level := range []string{"0", "-0.1", "1.01", `"abc"`} {
		body := fmt.Sprintf(`{"file":"1-obverse.dng","profile":"macro","jpegLevel":%s,"replace":true}`, level)
		if a := ts.makeJPEG(t, body); a.code != http.StatusBadRequest || a.Error == "" {
			t.Errorf("%s: got %d %s, want 400 and the reason", level, a.code, a.body)
		}
	}
	wantState(t, ts.dir, photos)

	if a := ts.makeJPEG(t, `{"file":"1-obverse.dng","profile":"macro","jpegLevel":null,"replace":true}`); a.code != http.StatusCreated || a.JPEGLevel != 0.8 {
		t.Errorf("null: got %d %s, want 201 at the profile's level", a.code, a.body)
	}
	wantState(t, ts.profiles.Dir, before)
}

// The record's adjustment belongs to the photo, whichever profile is used.
func TestJPEGKeepsTheAdjustment(t *testing.T) {
	ts := photoFolder(t)
	dim := levelProfile(0.3)
	dim.Name = "dim"
	ts.saveProfile(t, dim)
	adjusted := record.Record{
		Profile: levelProfile(0.4),
		Adjust:  1,
	}
	for _, tt := range []struct {
		name    string
		profile string
		level   float64
		want    record.Record
	}{
		{"the record", "", 0.8, adjusted},
		{"a profile", "dim", 0.6, record.Record{Profile: dim, Adjust: 1}},
	} {
		saveRecord(t, ts.dir, "1-obverse", adjusted)
		a := ts.makeJPEG(t, jpegOf("1-obverse.dng", tt.profile, true))
		if a.code != http.StatusCreated || a.ExposureError == nil || math.Abs(*a.ExposureError-1) > 0.001 || !a.Large {
			t.Errorf("%s: got %d %s, want 201, 1 stop and large", tt.name, a.code, a.body)
		}
		wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), tt.level, tt.level, tt.level)
		if got, err := record.Load(ts.dir, "1-obverse"); err != nil || got != tt.want {
			t.Errorf("%s: the record is %+v, %v, want %+v", tt.name, got, err, tt.want)
		}
	}
}

// A clipped photo with a brighter adjustment gets the color saved with the
// profile, and the exposure error is taken as 0.
func TestJPEGClippedWithReference(t *testing.T) {
	ts := photoFolder(t)
	writeFile(t, ts.dir, "1-obverse.dng", string(testPhoto(1, 1, 1).DNG()))
	adjusted := record.Record{
		Profile: adjustProfile(),
		Adjust:  1,
	}
	saveRecord(t, ts.dir, "1-obverse", adjusted)
	a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "", true))
	if a.code != http.StatusCreated || !a.Clipped || a.ExposureError == nil || *a.ExposureError != 0 || a.Large {
		t.Errorf("got %d %s, want 201, clipped and an error of 0", a.code, a.body)
	}
	wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 1, 1, 1)
	if got, err := record.Load(ts.dir, "1-obverse"); err != nil || got != adjusted {
		t.Errorf("the record is %+v, %v, want %+v", got, err, adjusted)
	}

	// The saved profile macro has no saved color.
	before := folderState(t, ts.dir)
	a = ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", true))
	want := `{"error":"the sampling region is clipped, and the profile has no saved background color to use instead","clipped":true}`
	if a.code != http.StatusUnprocessableEntity || a.body != want {
		t.Errorf("without a saved color: got %d %s, want 422 %s", a.code, a.body, want)
	}
	wantState(t, ts.dir, before)
}

// Without the fallback, a JPEG's answer has no "clipped".
func TestJPEGNotClipped(t *testing.T) {
	ts := photoFolder(t)
	saveRecord(t, ts.dir, "1-obverse", record.Record{
		Profile: adjustProfile(),
		Adjust:  1,
	})
	if a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "", true)); a.code != http.StatusCreated || strings.Contains(a.body, "clipped") {
		t.Errorf("got %d %s, want 201 without clipped", a.code, a.body)
	}
}

func TestJPEGAdjustmentOutOfRange(t *testing.T) {
	ts := photoFolder(t)
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	saveRecord(t, ts.dir, "1-obverse", record.Record{
		Profile: testProfile(),
		Adjust:  5,
	})
	before := folderState(t, ts.dir)
	for _, name := range []string{"", "macro"} {
		a := ts.makeJPEG(t, jpegOf("1-obverse.dng", name, true))
		if want := `{"error":"the adjustment must be from -3 to 3 stops"}`; a.code != http.StatusUnprocessableEntity || a.body != want {
			t.Errorf("with the profile %q: got %d %s, want 422 %s", name, a.code, a.body, want)
		}
	}
	wantState(t, ts.dir, before)
}

func TestJPEGRecordThatCantBeUsed(t *testing.T) {
	notReady := testProfile()
	notReady.Target = 0
	for _, tt := range []struct {
		name  string
		write func(t *testing.T, dir string)
		want  string // part of the error
	}{
		{
			"not ready",
			func(t *testing.T, dir string) { saveRecord(t, dir, "1-obverse", record.Record{Profile: notReady}) },
			"1-obverse.json: the profile has no target yet",
		},
		{
			"broken",
			func(t *testing.T, dir string) { writeFile(t, dir, "1-obverse.json", "{") },
			"1-obverse.json: ",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := photoFolder(t)
			writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
			tt.write(t, ts.dir)
			before := folderState(t, ts.dir)
			a := ts.makeJPEG(t, `{"file":"1-obverse.dng","replace":true}`)
			if a.code != http.StatusBadRequest || !strings.HasPrefix(a.Error, tt.want) {
				t.Errorf("without a profile: got %d %s, want 400 %q", a.code, a.body, tt.want)
			}
			wantState(t, ts.dir, before)

			if a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", true)); a.code != http.StatusCreated {
				t.Errorf("with a profile: got %d %s, want 201", a.code, a.body)
			}
			wantRecord(t, ts.dir, "1-obverse", testProfile())
		})
	}
}

func TestJPEGBadProfile(t *testing.T) {
	ts := photoFolder(t)
	notReady := testProfile()
	notReady.Name = "new"
	notReady.Target = 0
	ts.saveProfile(t, notReady)
	writeFile(t, ts.profiles.Dir, "broken.json", "{")
	before := folderState(t, ts.dir)
	for _, tt := range []struct {
		profile string
		want    string // part of the error
	}{
		{"nope", `unknown profile "nope"`},
		{"broken", "broken.json"},
		{"new", "no target"},
		{"a/b", "slash"},
	} {
		if a := ts.makeJPEG(t, jpegOf("1-obverse.dng", tt.profile, true)); a.code != http.StatusBadRequest || !strings.Contains(a.Error, tt.want) {
			t.Errorf("%s: got %d %s, want 400 %q", tt.profile, a.code, a.body, tt.want)
		}
	}
	wantState(t, ts.dir, before)
}

func TestJPEGWithoutAProfileFolder(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "1-obverse.dng", string(testPhoto(0.4, 0.4, 0.4).DNG()))
	routes := New(newSession(t, openFails), dir, profile.Store{}, errors.New("no home")).routes()
	w := httptest.NewRecorder()
	routes.ServeHTTP(w, httptest.NewRequest("POST", "/api/jpegs", strings.NewReader(jpegOf("1-obverse.dng", "macro", true))))
	if want := `{"error":"no home"}`; w.Code != http.StatusInternalServerError || strings.TrimSpace(w.Body.String()) != want {
		t.Errorf("got %d %s, want 500 %s", w.Code, w.Body, want)
	}
	wantFiles(t, dir, "1-obverse.dng")
}

func TestJPEGBadRequest(t *testing.T) {
	ts := photoFolder(t)
	for _, body := range []string{"", "{", `{"file":1}`, `{"replace":"yes"}`} {
		if a := ts.makeJPEG(t, body); a.code != http.StatusBadRequest || !strings.HasPrefix(a.Error, "bad request: ") {
			t.Errorf("%q: got %d %s, want 400", body, a.code, a.body)
		}
	}
	wantFiles(t, ts.dir, "1-obverse.dng")
}

func TestJPEGTwoFilesWithOneName(t *testing.T) {
	ts := photoFolder(t)
	writeFile(t, ts.dir, "1-obverse.png", "photo")
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	before := folderState(t, ts.dir)
	const reason = "1-obverse.dng and 1-obverse.png have the same name. Move one away."
	for file, other := range map[string]string{"1-obverse.dng": "1-obverse.png", "1-obverse.png": "1-obverse.dng"} {
		a := ts.makeJPEG(t, jpegOf(file, "macro", true))
		if a.code != http.StatusConflict || a.Error != reason || !slices.Equal(a.SameName, []string{other}) {
			t.Errorf("%s: got %d %s, want 409, %q and %s", file, a.code, a.body, reason, other)
		}
	}
	wantState(t, ts.dir, before)

	writeFile(t, ts.dir, "1-obverse.cr2", "photo")
	const three = "1-obverse.cr2, 1-obverse.dng and 1-obverse.png have the same name. Move one away."
	if a := ts.makeJPEG(t, jpegOf("1-obverse.png", "macro", true)); a.code != http.StatusConflict || a.Error != three {
		t.Errorf("three: got %d %s, want 409 %q", a.code, a.body, three)
	}
}

func TestJPEGFails(t *testing.T) {
	for _, tt := range []struct {
		name    string
		data    string
		file    string
		want    string
		clipped bool
	}{
		{"clipped", string(testPhoto(0.4, 1, 0.4).DNG()), "1-obverse.dng", "the sampling region is clipped", true},
		{"not a RAW file", "text", "1-obverse.txt", notRAW, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := photoFolder(t)
			writeFile(t, ts.dir, tt.file, tt.data)
			writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
			saveRecord(t, ts.dir, "1-obverse", record.Record{Profile: levelProfile(0.6)})
			if tt.file != "1-obverse.dng" {
				if err := os.Remove(filepath.Join(ts.dir, "1-obverse.dng")); err != nil {
					t.Fatal(err)
				}
			}
			before := folderState(t, ts.dir)
			for _, name := range []string{"", "macro"} {
				a := ts.makeJPEG(t, jpegOf(tt.file, name, true))
				if a.code != http.StatusUnprocessableEntity || a.Error != tt.want || a.Clipped != tt.clipped || a.ExposureError != nil {
					t.Errorf("with the profile %q: got %d %s, want 422 %q", name, a.code, a.body, tt.want)
				}
			}
			wantState(t, ts.dir, before)
		})
	}
}

// JPEG() refuses the gain, after the correction is known.
func TestJPEGFailsWithAnExposureError(t *testing.T) {
	ts := photoFolder(t)
	writeFile(t, ts.dir, "1-obverse.dng", string(testPhoto(0.002, 0.002, 0.002).DNG()))
	far := hugeGainProfile()
	far.Name = "far"
	ts.saveProfile(t, far)
	a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "far", false))
	if a.code != http.StatusUnprocessableEntity || a.ExposureError == nil || math.Abs(*a.ExposureError+1) > 0.01 || a.Clipped {
		t.Errorf("got %d %s, want 422 and an exposure error of -1", a.code, a.body)
	}
	wantFiles(t, ts.dir, "1-obverse.dng")
}

func TestJPEGOldRecordCantBeRemoved(t *testing.T) {
	for _, tt := range []struct {
		name string
		make func(t *testing.T, path string) error
		want string
	}{
		{
			"a folder",
			func(t *testing.T, path string) error { return os.Mkdir(path, 0o755) },
			"the old 1-obverse.json can't be read: ",
		},
		{
			"a link",
			func(t *testing.T, path string) error {
				target := filepath.Join(t.TempDir(), "record.json")
				saveRecord(t, filepath.Dir(target), "record", record.Record{Profile: testProfile()})
				return os.Symlink(target, path)
			},
			"the old 1-obverse.json can't be removed: it is not a regular file",
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := photoFolder(t)
			writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
			if err := tt.make(t, filepath.Join(ts.dir, "1-obverse.json")); err != nil {
				t.Fatal(err)
			}
			before := folderState(t, ts.dir)
			a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", true))
			if a.code != http.StatusInternalServerError || !strings.HasPrefix(a.Error, tt.want) {
				t.Errorf("got %d %s, want 500 %q", a.code, a.body, tt.want)
			}
			wantState(t, ts.dir, before)
		})
	}
}

// A record that is a link is not read, even when it leads to a good one.
func TestJPEGLinkedRecord(t *testing.T) {
	ts := photoFolder(t)
	target := filepath.Join(t.TempDir(), "record.json")
	saveRecord(t, filepath.Dir(target), "record", record.Record{Profile: testProfile()})
	if err := os.Symlink(target, filepath.Join(ts.dir, "1-obverse.json")); err != nil {
		t.Fatal(err)
	}
	before := folderState(t, ts.dir)
	a := ts.makeJPEG(t, `{"file":"1-obverse.dng","replace":true}`)
	if want := "1-obverse.json: it is not a regular file"; a.code != http.StatusBadRequest || a.Error != want {
		t.Errorf("got %d %s, want 400 %q", a.code, a.body, want)
	}
	wantState(t, ts.dir, before)
}

// A folder in the JPEG's place.
func TestJPEGCantBeSaved(t *testing.T) {
	good, err := json.Marshal(record.Record{Profile: levelProfile(0.6)})
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name   string
		record string // "" for none
		want   string // the end of the error
	}{
		{"a record", string(good), ": file exists; the photo record is still there"},
		{"a broken record", "{", ": file exists; the photo record is still there"},
		{"no record", "", ": file exists"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts := photoFolder(t)
			if err := os.Mkdir(filepath.Join(ts.dir, "1-obverse.jpg"), 0o755); err != nil {
				t.Fatal(err)
			}
			files := []string{"1-obverse.dng", "1-obverse.jpg"}
			if tt.record != "" {
				writeFile(t, ts.dir, "1-obverse.json", tt.record)
				files = append(files, "1-obverse.json")
			}
			a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", true))
			if a.code != http.StatusInternalServerError || !strings.HasPrefix(a.Error, "1-obverse.jpg could not be saved: ") || !strings.HasSuffix(a.Error, tt.want) || strings.Contains(a.Error, "old JPEG") {
				t.Errorf("got %d %s, want 500 ending in %q", a.code, a.body, tt.want)
			}
			wantFiles(t, ts.dir, files...)
			wantFiles(t, filepath.Join(ts.dir, "1-obverse.jpg"))
			if tt.record != "" {
				wantFile(t, filepath.Join(ts.dir, "1-obverse.json"), tt.record)
			}
		})
	}
}

func TestJPEGCantBeSavedBesideTheOldOne(t *testing.T) {
	skipAsRoot(t)
	ts := photoFolder(t)
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	before := folderState(t, ts.dir)
	readOnly(t, ts.dir)
	a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", true))
	if a.code != http.StatusInternalServerError || !strings.HasSuffix(a.Error, "; the old JPEG is still there") {
		t.Errorf("got %d %s, want 500 and that the old JPEG is there", a.code, a.body)
	}
	wantState(t, ts.dir, before)
}

// The wordings of notSaved() that a request can't reach without a hook.
func TestJPEGNotSaved(t *testing.T) {
	saveErr := errors.New("disk full")

	ts := photoFolder(t)
	writeFile(t, ts.dir, "1-obverse.jpg", "old JPEG")
	err := ts.server.notSaved("1-obverse", saveErr, []byte("old record"))
	if want := "1-obverse.jpg could not be saved: disk full; the old JPEG and its photo record are still there"; err == nil || err.Error() != want {
		t.Errorf("with the old JPEG: got %v, want %q", err, want)
	}
	wantFile(t, filepath.Join(ts.dir, "1-obverse.json"), "old record")

	ts = photoFolder(t)
	if err := os.Mkdir(filepath.Join(ts.dir, "1-obverse.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	err = ts.server.notSaved("1-obverse", saveErr, []byte("old record"))
	want := "1-obverse.jpg could not be saved: disk full; the photo record 1-obverse.json is lost: "
	if err == nil || !strings.HasPrefix(err.Error(), want) || strings.Contains(err.Error(), "still there") {
		t.Errorf("with the record lost: got %v, want %q and the reason", err, want)
	}
}

func TestBusyNamesTheJob(t *testing.T) {
	if got, want := busy("calibrate").Error, "a calibrate job is running"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

func TestJPEGDuringAPhoto(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	if err := os.MkdirAll(ts.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	ts.saveProfile(t, testProfile())
	writeFile(t, ts.dir, "1-obverse.dng", string(testPhoto(0.4, 0.4, 0.4).DNG()))
	before := folderState(t, ts.dir)
	letGo := hold(t, cam)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ts.capture(t, captureOf("2", "obverse", false))
	}()
	cam.waitPhotos(t, 1)

	a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", true))
	if want := `{"error":"a photo is being taken","running":"capture"}`; a.code != http.StatusConflict || a.body != want {
		t.Errorf("got %d %s, want 409 %s", a.code, a.body, want)
	}
	wantState(t, ts.dir, before)
	letGo()
	<-done
	wantFiles(t, ts.dir, "1-obverse.dng", "2-obverse.dng")
}

func TestCaptureDuringAJPEG(t *testing.T) {
	cam := newPhotoCamera()
	ts := startConnected(t, cam)
	if _, ok := ts.server.begin(jpegJob); !ok {
		t.Fatal("the slot is taken")
	}
	const running = `{"error":"a JPEG is being made","running":"jpeg"}`
	if a := ts.capture(t, captureOf("1", "obverse", false)); a.code != http.StatusConflict || a.body != running {
		t.Errorf("a capture: got %d %s, want 409 %s", a.code, a.body, running)
	}
	if a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", true)); a.code != http.StatusConflict || a.body != running {
		t.Errorf("a JPEG: got %d %s, want 409 %s", a.code, a.body, running)
	}
	_, status := ts.do(t, "GET", "/api/status", nil)
	if want := `{"camera":{"connected":true,"model":"Fake camera"},"running":"jpeg"}`; strings.TrimSpace(status) != want {
		t.Errorf("the status is %s, want %s", status, want)
	}
	cam.wantPhotos(t, 0)
	ts.server.end()
}

func TestJPEGSlotIsFreeWithTheAnswer(t *testing.T) {
	ts := photoFolder(t)
	wantFree := func(after string) {
		t.Helper()
		if _, status := ts.do(t, "GET", "/api/status", nil); strings.Contains(status, "running") {
			t.Errorf("after %s the status is %s, want nothing running", after, status)
		}
	}
	for i := range 20 {
		if a := ts.makeJPEG(t, jpegOf("1-obverse.dng", "macro", true)); a.code != http.StatusCreated {
			t.Errorf("JPEG %d: got %d %s, want 201", i+1, a.code, a.body)
		}
		wantFree(fmt.Sprintf("JPEG %d", i+1))
	}
	writeFile(t, ts.dir, "2-obverse.dng", string(testPhoto(0.4, 1, 0.4).DNG()))
	for _, tt := range []struct {
		body string
		want int
	}{
		{`{"file":"2-obverse.dng"}`, http.StatusBadRequest},
		{jpegOf("1-obverse.dng", "macro", false), http.StatusConflict},
		{jpegOf("2-obverse.dng", "macro", false), http.StatusUnprocessableEntity},
	} {
		if a := ts.makeJPEG(t, tt.body); a.code != tt.want {
			t.Errorf("%s: got %d %s, want %d", tt.body, a.code, a.body, tt.want)
		}
		wantFree(fmt.Sprint(tt.want))
	}
}

func TestTwoJPEGsAtOnce(t *testing.T) {
	ts := photoFolder(t)
	saveRecord(t, ts.dir, "1-obverse", record.Record{Profile: levelProfile(0.6)})
	codes := make([]int, 2)
	var wg sync.WaitGroup
	for i := range codes {
		wg.Go(func() {
			resp, body := ts.send(t, "POST", "/api/jpegs", jpegOf("1-obverse.dng", "macro", true), nil)
			codes[i] = resp.StatusCode
			const running = `{"error":"a JPEG is being made","running":"jpeg"}`
			if got := strings.TrimSpace(body); resp.StatusCode == http.StatusConflict && got != running {
				t.Errorf("got 409 %s, want %s", got, running)
			}
		})
	}
	wg.Wait()
	slices.Sort(codes)
	if codes[0] != http.StatusCreated || codes[1] != http.StatusCreated && codes[1] != http.StatusConflict {
		t.Errorf("got %v, want 201 and 409 or 201", codes)
	}
	wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.jpg", "1-obverse.json")
	wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 0.8, 0.8, 0.8)
	wantRecord(t, ts.dir, "1-obverse", testProfile())
}
