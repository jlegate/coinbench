package web

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jlegate/coinbench/internal/calibrate"
	"github.com/jlegate/coinbench/internal/profile"
	"github.com/jlegate/coinbench/internal/raw/rawtest"
	"github.com/jlegate/coinbench/internal/record"
)

// testPhoto is a dark coin on a background of these levels.
func testPhoto(red, green, blue float64) rawtest.Photo {
	return rawtest.Photo{
		Width:      128,
		Height:     96,
		Background: [3]float64{red, green, blue},
		Coin:       [3]float64{0.05, 0.04, 0.03},
	}
}

// noBalancePhoto has a white balance that is out of range.
func noBalancePhoto(red, green, blue float64) rawtest.Photo {
	photo := testPhoto(red, green, blue)
	photo.WhiteBalance = [3]float64{200, 1, 1}
	return photo
}

func captureWith(id, profile string, replace bool) string {
	return fmt.Sprintf(`{"id":%q,"side":"obverse","profile":%q,"replace":%v}`, id, profile, replace)
}

// srgb returns a linear level as a value of an 8 bit JPEG.
func srgb(v float64) float64 {
	return 255 * (1.055*math.Pow(v, 1/2.4) - 0.055)
}

// wantBackground checks the size of a JPEG of a testPhoto, and the linear levels
// of its background.
func wantBackground(t *testing.T, data []byte, red, green, blue float64) {
	t.Helper()
	img, err := jpeg.Decode(bytes.NewReader(data))
	if err != nil {
		t.Error(err)
		return
	}
	if size := image.Rect(0, 0, 128, 96); img.Bounds() != size {
		t.Errorf("the JPEG is %v, want %v", img.Bounds(), size)
		return
	}
	var sums [3]float64
	n := 0.0
	for y := 30; y < 66; y++ {
		for x := 5; x < 16; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			sums[0] += float64(r >> 8)
			sums[1] += float64(g >> 8)
			sums[2] += float64(b >> 8)
			n++
		}
	}
	for i, level := range []float64{red, green, blue} {
		if got, want := sums[i]/n, srgb(level); math.Abs(got-want) > 3 {
			t.Errorf("the background's %s is %.1f, want %.1f", []string{"red", "green", "blue"}[i], got, want)
		}
	}
}

func wantJPEGFile(t *testing.T, path string, red, green, blue float64) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
		return
	}
	wantBackground(t, data, red, green, blue)
}

func TestMakeJPEG(t *testing.T) {
	tinted := testProfile()
	tinted.Tint = profile.RB{R: 0.9, B: 1.1}
	for _, tt := range []struct {
		name    string
		photo   rawtest.Photo
		profile profile.Profile
		want    [3]float64
		stops   float64
	}{
		{"on target", testPhoto(0.4, 0.4, 0.4), testProfile(), [3]float64{0.8, 0.8, 0.8}, 0},
		{"a color cast", testPhoto(0.3, 0.4, 0.2), testProfile(), [3]float64{0.8, 0.8, 0.8}, 0},
		{"a tint", testPhoto(0.3, 0.4, 0.2), tinted, [3]float64{0.72, 0.8, 0.88}, 0},
		{"too dark", testPhoto(0.1, 0.1, 0.1), testProfile(), [3]float64{0.8, 0.8, 0.8}, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			made, err := makeJPEG(tt.photo.DNG(), &tt.profile, 0)
			if err != nil {
				t.Fatal(err)
			}
			wantBackground(t, made.data, tt.want[0], tt.want[1], tt.want[2])
			if made.correction == nil || math.Abs(made.correction.Error-tt.stops) > 0.001 {
				t.Errorf("the correction is %+v, want an error of %v", made.correction, tt.stops)
			}
			if made.whiteBalance != "" {
				t.Errorf("the white balance is from %q, want none named", made.whiteBalance)
			}
			again, err := makeJPEG(tt.photo.DNG(), &tt.profile, 0)
			if err != nil || !bytes.Equal(again.data, made.data) {
				t.Errorf("a second JPEG differs, %v", err)
			}
		})
	}
}

func TestMakePlainJPEG(t *testing.T) {
	balanced := testPhoto(0.2, 0.4, 0.25)
	balanced.WhiteBalance = [3]float64{2, 1, 1.6}
	for _, tt := range []struct {
		name    string
		photo   rawtest.Photo
		want    [3]float64
		balance string
	}{
		{"the camera's white balance", balanced, [3]float64{0.648, 0.648, 0.648}, "camera"},
		{"0.7 stop brighter", testPhoto(0.2, 0.2, 0.2), [3]float64{0.324, 0.324, 0.324}, "camera"},
		{"no white balance", noBalancePhoto(0.2, 0.4, 0.25), [3]float64{0.324, 0.648, 0.405}, "none"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			made, err := makeJPEG(tt.photo.DNG(), nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			wantBackground(t, made.data, tt.want[0], tt.want[1], tt.want[2])
			if made.whiteBalance != tt.balance || made.correction != nil {
				t.Errorf("got the white balance %q and the correction %+v, want %q and none", made.whiteBalance, made.correction, tt.balance)
			}
		})
	}
}

// hugeGainProfile measures a photo of 0.002, one stop too bright, but needs a
// gain of 400 for it, which JPEG() refuses.
func hugeGainProfile() profile.Profile {
	p := testProfile()
	p.Target = 0.001
	return p
}

func TestMakeJPEGErrors(t *testing.T) {
	clipped := testPhoto(0.4, 1, 0.4).DNG()
	black := testPhoto(0, 0, 0).DNG()
	tiny := testProfile()
	tiny.SamplingRegion.W = 0.001
	tiny.SamplingRegion.H = 0.001
	far := hugeGainProfile()
	macro := testProfile()
	for _, tt := range []struct {
		name    string
		data    []byte
		profile *profile.Profile
		is      error  // or nil
		want    string // part of the error
		correct bool   // whether there is a correction all the same
	}{
		{"not a RAW file", []byte("photo"), &macro, nil, notRAW, false},
		{"not a RAW file, plain", []byte("photo"), nil, nil, notRAW, false},
		{"clipped", clipped, &macro, calibrate.ErrClipped, "", false},
		{"black", black, &macro, calibrate.ErrTooDark, "", false},
		{"a tiny region", testPhoto(0.4, 0.4, 0.4).DNG(), &tiny, nil, "too small", false},
		{"a huge gain", testPhoto(0.002, 0.002, 0.002).DNG(), &far, nil, "from 0.01 to 100", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			made, err := makeJPEG(tt.data, tt.profile, 0)
			if err == nil {
				t.Fatal("got no error")
			}
			if made.data != nil {
				t.Errorf("got %d bytes with the error", len(made.data))
			}
			if got := made.correction != nil; got != tt.correct {
				t.Errorf("got a correction: %v, want %v", got, tt.correct)
			}
			if tt.is != nil && !errors.Is(err, tt.is) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %q, want %v %q", err, tt.is, tt.want)
			}
		})
	}
	for name, data := range map[string][]byte{"clipped": clipped, "black": black} {
		if made, err := makeJPEG(data, nil, 0); err != nil || len(made.data) == 0 {
			t.Errorf("plain and %s: got %d bytes, %v, want a JPEG", name, len(made.data), err)
		}
	}
}

// startWithProfile returns a server with the profile macro and a camera that
// takes photo.
func startWithProfile(t *testing.T, photo rawtest.Photo) (*testServer, *photoCamera) {
	t.Helper()
	cam := newPhotoCamera()
	cam.data = photo.DNG()
	ts := startConnected(t, cam)
	ts.saveProfile(t, testProfile())
	return ts, cam
}

// wantRecord checks the record of the photo base, which was not adjusted.
func wantRecord(t *testing.T, dir, base string, p profile.Profile) {
	t.Helper()
	got, err := record.Load(dir, base)
	if err != nil {
		t.Error(err)
		return
	}
	if want := (record.Record{Profile: p}); got != want {
		t.Errorf("the record of %s is %+v, want %+v", base, got, want)
	}
}

func TestCaptureWithProfile(t *testing.T) {
	ts, cam := startWithProfile(t, testPhoto(0.3, 0.4, 0.2))
	a := ts.capture(t, captureWith("1", "macro", false))
	if a.code != http.StatusCreated || a.File != "1-obverse.dng" || a.Profile != "macro" || a.JPEG != "1-obverse.jpg" {
		t.Errorf("got %d %s, want 201 with both files and the profile", a.code, a.body)
	}
	if a.ExposureError == nil || math.Abs(*a.ExposureError) > 0.001 {
		t.Errorf("got %s, want an exposure error near 0", a.body)
	}
	if a.Large || a.Clipped || a.JPEGError != "" || a.WhiteBalance != "" || strings.Contains(a.body, "recordError") {
		t.Errorf("got %s, want no warning and no white balance", a.body)
	}
	wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.jpg", "1-obverse.json")
	wantRecord(t, ts.dir, "1-obverse", testProfile())
	wantFile(t, filepath.Join(ts.dir, "1-obverse.dng"), string(cam.data))
	wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 0.8, 0.8, 0.8)
}

func TestRecordIsACopyOfTheProfile(t *testing.T) {
	ts, _ := startWithProfile(t, testPhoto(0.4, 0.4, 0.4))
	ts.capture(t, captureWith("1", "macro", false))
	changed := testProfile()
	changed.JPEGLevel = 0.7
	ts.saveProfile(t, changed)
	wantRecord(t, ts.dir, "1-obverse", testProfile())

	ts.capture(t, captureWith("2", "macro", false))
	wantRecord(t, ts.dir, "2-obverse", changed)
	wantRecord(t, ts.dir, "1-obverse", testProfile())
}

func TestAnswerSendsAZeroError(t *testing.T) {
	zero := 0.0
	for _, tt := range []struct {
		stops *float64
		want  string
	}{
		{&zero, `{"file":"a","folder":"b","exposureError":0}`},
		{nil, `{"file":"a","folder":"b"}`},
	} {
		got, err := json.Marshal(captureResponse{
			File:          "a",
			Folder:        "b",
			ExposureError: tt.stops,
		})
		if err != nil || string(got) != tt.want {
			t.Errorf("got %s, %v, want %s", got, err, tt.want)
		}
	}
}

func TestCaptureWithoutProfile(t *testing.T) {
	for _, tt := range []struct {
		photo   rawtest.Photo
		balance string
	}{
		{testPhoto(0.2, 0.2, 0.2), "camera"},
		{noBalancePhoto(0.2, 0.2, 0.2), "none"},
	} {
		t.Run(tt.balance, func(t *testing.T) {
			ts, _ := startWithProfile(t, tt.photo)
			a := ts.capture(t, captureOf("1", "obverse", false))
			want := fmt.Sprintf(`{"file":"1-obverse.dng","folder":%q,"jpeg":"1-obverse.jpg","whiteBalance":%q}`, ts.dir, tt.balance)
			if a.code != http.StatusCreated || a.body != want {
				t.Errorf("got %d %s, want 201 %s", a.code, a.body, want)
			}
			wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.jpg")
			wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 0.324, 0.324, 0.324)
		})
	}
}

func TestCaptureExposureError(t *testing.T) {
	for _, tt := range []struct {
		stops     float64 // over 0 is too dark
		tolerance float64
		large     bool
	}{
		{1, 0.2, true},
		{-1, 0.2, true},
		{0.35, 0.2, true},
		{-0.35, 0.2, true},
		{0.25, 0.2, false},
		{-0.25, 0.2, false},
		{0.35, 0.5, false},
	} {
		t.Run(fmt.Sprintf("%v with %v", tt.stops, tt.tolerance), func(t *testing.T) {
			level := 0.4 * math.Exp2(-tt.stops)
			ts, _ := startWithProfile(t, testPhoto(level, level, level))
			p := testProfile()
			p.Tolerance = tt.tolerance
			ts.saveProfile(t, p)
			a := ts.capture(t, captureWith("1", "macro", false))
			if a.code != http.StatusCreated || a.ExposureError == nil || math.Abs(*a.ExposureError-tt.stops) > 0.01 || a.Large != tt.large {
				t.Errorf("got %d %s, want an error of %v and large %v", a.code, a.body, tt.stops, tt.large)
			}
			wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 0.8, 0.8, 0.8)
		})
	}
}

func TestCaptureClipped(t *testing.T) {
	ts, cam := startWithProfile(t, testPhoto(1, 1, 1))
	a := ts.capture(t, captureWith("1", "macro", false))
	want := fmt.Sprintf(`{"file":"1-obverse.dng","folder":%q,"profile":"macro","clipped":true,"jpegError":"the sampling region is clipped"}`, ts.dir)
	if a.code != http.StatusCreated || a.body != want {
		t.Errorf("got %d %s, want 201 %s", a.code, a.body, want)
	}
	wantFiles(t, ts.dir, "1-obverse.dng")
	wantFile(t, filepath.Join(ts.dir, "1-obverse.dng"), string(cam.data))
}

// Whatever happens to the JPEG, the photo is saved and the answer is 201.
func TestCaptureJPEGFails(t *testing.T) {
	t.Run("not a RAW file", func(t *testing.T) {
		ts := startConnected(t, newPhotoCamera())
		ts.saveProfile(t, testProfile())
		a := ts.capture(t, captureWith("1", "macro", false))
		want := fmt.Sprintf(`{"file":"1-obverse.dng","folder":%q,"profile":"macro","jpegError":%q}`, ts.dir, notRAW)
		if a.code != http.StatusCreated || a.body != want {
			t.Errorf("got %d %s, want 201 %s", a.code, a.body, want)
		}
		wantFiles(t, ts.dir, "1-obverse.dng")
		wantFile(t, filepath.Join(ts.dir, "1-obverse.dng"), "photo 1")

		ts.wantSaved(t, ts.capture(t, captureOf("2", "obverse", false)), "2-obverse.dng", "photo 2")
		wantFiles(t, ts.dir, "1-obverse.dng", "2-obverse.dng")
	})

	// The exposure error is known by then.
	t.Run("not rendered", func(t *testing.T) {
		ts, _ := startWithProfile(t, testPhoto(0.002, 0.002, 0.002))
		ts.saveProfile(t, hugeGainProfile())
		a := ts.capture(t, captureWith("1", "macro", false))
		if a.code != http.StatusCreated || a.ExposureError == nil || math.Abs(*a.ExposureError+1) > 0.1 || !a.Large {
			t.Errorf("got %d %s, want 201 and a large exposure error near -1", a.code, a.body)
		}
		if !strings.Contains(a.JPEGError, "from 0.01 to 100") || a.JPEG != "" {
			t.Errorf("got %s, want why there is no JPEG", a.body)
		}
		wantFiles(t, ts.dir, "1-obverse.dng")
	})

	for _, tt := range []struct {
		name string
		make func(path string) error
	}{
		{"an empty folder", func(path string) error { return os.MkdirAll(path, 0o755) }},
		{"a full folder", func(path string) error { return os.MkdirAll(filepath.Join(path, "x"), 0o755) }},
		{"a link", func(path string) error { return os.Symlink("elsewhere", path) }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts, cam := startWithProfile(t, testPhoto(0.4, 0.4, 0.4))
			if err := os.MkdirAll(ts.dir, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := tt.make(filepath.Join(ts.dir, "1-obverse.jpg")); err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"macro", ""} {
				a := ts.capture(t, captureWith("1", name, true))
				want := "the old 1-obverse.jpg could not be removed: it is not a regular file"
				if a.code != http.StatusCreated || a.JPEGError != want || a.JPEG != "" || a.WhiteBalance != "" {
					t.Errorf("with the profile %q: got %d %s, want 201 and %q", name, a.code, a.body, want)
				}
			}
			wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.jpg")
			wantFile(t, filepath.Join(ts.dir, "1-obverse.dng"), string(cam.data))
		})
	}

	// The name is taken during the photo.
	t.Run("not saved", func(t *testing.T) {
		ts, cam := startWithProfile(t, testPhoto(0.4, 0.4, 0.4))
		cam.setPhoto(func() {
			cam.during = func() {
				for _, name := range []string{"1-obverse.jpg", "2-obverse.jpg"} {
					if err := os.WriteFile(filepath.Join(ts.dir, name), []byte("other"), 0o644); err != nil {
						t.Error(err)
					}
				}
			}
		})
		const want = "there already is a 1-obverse.jpg"
		a := ts.capture(t, captureWith("1", "macro", false))
		if a.code != http.StatusCreated || a.JPEGError != want || a.JPEG != "" || a.ExposureError == nil || a.RecordError != "" {
			t.Errorf("got %d %s, want 201, %q and the exposure error", a.code, a.body, want)
		}
		wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.jpg", "2-obverse.jpg")
		wantFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), "other")
		wantFile(t, filepath.Join(ts.dir, "1-obverse.dng"), string(cam.data))

		if err := os.Remove(filepath.Join(ts.dir, "2-obverse.jpg")); err != nil {
			t.Fatal(err)
		}
		a = ts.capture(t, captureOf("2", "obverse", false))
		if a.code != http.StatusCreated || a.JPEGError == "" || a.JPEG != "" || a.WhiteBalance != "" {
			t.Errorf("plain: got %d %s, want 201 and only why there is no JPEG", a.code, a.body)
		}
		wantFile(t, filepath.Join(ts.dir, "2-obverse.jpg"), "other")
	})
}

func TestReplaceWithoutANewJPEG(t *testing.T) {
	for _, tt := range []struct {
		name string
		ext  string
	}{
		{"not a RAW file", "dng"},
		{"a JPEG", "jpg"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts, cam := startWithProfile(t, testPhoto(0.4, 0.4, 0.4))
			ts.capture(t, captureWith("1", "macro", false))
			wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.jpg", "1-obverse.json")
			if err := os.Remove(filepath.Join(ts.dir, "1-obverse.dng")); err != nil {
				t.Fatal(err)
			}

			cam.setPhoto(func() {
				cam.data = nil
				cam.ext = tt.ext
			})
			a := ts.capture(t, captureWith("1", "macro", true))
			if a.code != http.StatusCreated || a.JPEG != "" || a.JPEGError == "" || a.RecordError != "" {
				t.Errorf("got %d %s, want 201 and why there is no JPEG", a.code, a.body)
			}
			wantFiles(t, ts.dir, "1-obverse."+tt.ext)
			wantFile(t, filepath.Join(ts.dir, "1-obverse."+tt.ext), "photo 2")
		})
	}
}

// Something that can't be removed, such as a folder, under the record's name.
func TestReplaceWithoutRemovingTheRecord(t *testing.T) {
	for _, tt := range []struct {
		name string
		make func(path string) error
		mode os.FileMode
	}{
		{"a folder", func(path string) error { return os.Mkdir(path, 0o755) }, os.ModeDir},
		{"a link", func(path string) error { return os.Symlink("elsewhere", path) }, os.ModeSymlink},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts, cam := startWithProfile(t, testPhoto(0.4, 0.4, 0.4))
			if a := ts.capture(t, captureWith("1", "", false)); a.JPEG == "" {
				t.Fatalf("got %d %s, want a JPEG", a.code, a.body)
			}
			path := filepath.Join(ts.dir, "1-obverse.json")
			if err := tt.make(path); err != nil {
				t.Fatal(err)
			}
			data := testPhoto(0.3, 0.3, 0.3).DNG()
			cam.setPhoto(func() { cam.data = data })

			a := ts.capture(t, captureWith("1", "macro", true))
			want := "the old 1-obverse.json could not be removed: it is not a regular file"
			if a.code != http.StatusCreated || a.JPEGError != want || a.JPEG != "" || a.RecordError != "" {
				t.Errorf("got %d %s, want 201 and %q", a.code, a.body, want)
			}
			wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.json")
			wantFile(t, filepath.Join(ts.dir, "1-obverse.dng"), string(data))
			info, err := os.Lstat(path)
			if err != nil || info.Mode().Type() != tt.mode {
				t.Errorf("%s is now %v, %v", path, info, err)
			}

			// The message names the record when neither can be removed.
			if err := os.Mkdir(filepath.Join(ts.dir, "1-obverse.jpg"), 0o755); err != nil {
				t.Fatal(err)
			}
			if a := ts.capture(t, captureWith("1", "macro", true)); a.JPEGError != want {
				t.Errorf("with a folder for the JPEG too: got %s, want %q", a.body, want)
			}
		})
	}
}

// The record's name is taken during the photo.
func TestCaptureRecordFails(t *testing.T) {
	for _, tt := range []struct {
		name  string
		make  func(path string) error
		check func(t *testing.T, path string)
	}{
		{
			"a file",
			func(path string) error { return os.WriteFile(path, []byte("other"), 0o644) },
			func(t *testing.T, path string) { wantFile(t, path, "other") },
		},
		{
			"a folder",
			func(path string) error { return os.Mkdir(path, 0o755) },
			func(t *testing.T, path string) { wantFiles(t, path) },
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ts, cam := startWithProfile(t, testPhoto(0.4, 0.4, 0.4))
			path := filepath.Join(ts.dir, "1-obverse.json")
			cam.setPhoto(func() {
				cam.during = func() {
					if err := tt.make(path); err != nil {
						t.Error(err)
					}
				}
			})
			a := ts.capture(t, captureWith("1", "macro", false))
			want := "there already is a 1-obverse.json"
			if a.code != http.StatusCreated || a.JPEG != "1-obverse.jpg" || a.JPEGError != "" || a.RecordError != want {
				t.Errorf("got %d %s, want 201, a JPEG and %q", a.code, a.body, want)
			}
			wantFile(t, filepath.Join(ts.dir, "1-obverse.dng"), string(cam.data))
			wantJPEGFile(t, filepath.Join(ts.dir, "1-obverse.jpg"), 0.8, 0.8, 0.8)
			tt.check(t, path)
		})
	}
}

func TestReplaceALoneRecord(t *testing.T) {
	ts, cam := startWithProfile(t, testPhoto(0.4, 0.4, 0.4))
	if err := os.MkdirAll(ts.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ts.dir, "1-obverse.json"), []byte("other"), 0o644); err != nil {
		t.Fatal(err)
	}
	if a := ts.capture(t, captureOf("1", "obverse", false)); a.code != http.StatusConflict || a.Exists != "1-obverse.json" {
		t.Errorf("without replace: got %d %s, want 409 with exists", a.code, a.body)
	}
	cam.wantPhotos(t, 0)
	if a := ts.capture(t, captureOf("1", "obverse", true)); a.JPEG == "" {
		t.Errorf("with replace: got %d %s, want a JPEG", a.code, a.body)
	}
	wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.jpg")
}

func TestReplaceAndTheOldJPEG(t *testing.T) {
	ts, cam := startWithProfile(t, testPhoto(0.4, 0.4, 0.4))
	path := filepath.Join(ts.dir, "1-obverse.jpg")
	if a := ts.capture(t, captureWith("1", "macro", false)); a.JPEG == "" {
		t.Fatalf("got %d %s, want a JPEG", a.code, a.body)
	}
	wantJPEGFile(t, path, 0.8, 0.8, 0.8)
	wantRecord(t, ts.dir, "1-obverse", testProfile())

	if a := ts.capture(t, captureWith("1", "", true)); a.JPEG == "" || a.WhiteBalance != "camera" {
		t.Errorf("without a profile: got %d %s, want a plain JPEG", a.code, a.body)
	}
	wantJPEGFile(t, path, 0.648, 0.648, 0.648)
	wantFiles(t, ts.dir, "1-obverse.dng", "1-obverse.jpg")

	if a := ts.capture(t, captureWith("1", "macro", true)); a.JPEG == "" {
		t.Errorf("with the profile: got %d %s, want a JPEG", a.code, a.body)
	}
	wantJPEGFile(t, path, 0.8, 0.8, 0.8)

	other := testProfile()
	other.Name = "tube"
	other.JPEGLevel = 0.7
	ts.saveProfile(t, other)
	if a := ts.capture(t, captureWith("1", "tube", true)); a.JPEG == "" || a.RecordError != "" {
		t.Errorf("with another profile: got %d %s, want a JPEG and a record", a.code, a.body)
	}
	wantJPEGFile(t, path, 0.7, 0.7, 0.7)
	wantRecord(t, ts.dir, "1-obverse", other)

	cam.setPhoto(func() { cam.data = testPhoto(1, 1, 1).DNG() })
	if a := ts.capture(t, captureWith("1", "macro", true)); a.code != http.StatusCreated || !a.Clipped {
		t.Errorf("clipped: got %d %s, want 201 and clipped", a.code, a.body)
	}
	wantFiles(t, ts.dir, "1-obverse.dng")
	cam.wantPhotos(t, 5)

	// Only an old JPEG there.
	if err := os.Rename(filepath.Join(ts.dir, "1-obverse.dng"), path); err != nil {
		t.Fatal(err)
	}
	if a := ts.capture(t, captureWith("1", "macro", false)); a.code != http.StatusConflict || a.Exists != "1-obverse.jpg" {
		t.Errorf("without replace: got %d %s, want 409 with exists", a.code, a.body)
	}
	cam.wantPhotos(t, 5)
}

// A camera that is set to JPEG only, or that names its file like a record. Some
// folders ignore case.
func TestCaptureOfAJPEG(t *testing.T) {
	for _, ext := range []string{"jpg", "JPG", "json", "JSON"} {
		t.Run(ext, func(t *testing.T) {
			ts, cam := startWithProfile(t, testPhoto(0.4, 0.4, 0.4))
			cam.setPhoto(func() {
				cam.data = nil
				cam.ext = ext
			})
			file := "1-obverse." + ext
			for i, name := range []string{"macro", ""} {
				a := ts.capture(t, captureWith("1", name, true))
				if a.code != http.StatusCreated || a.File != file || a.JPEG != "" || a.JPEGError != "the photo is not a RAW file" {
					t.Errorf("with the profile %q: got %d %s, want 201 and why there is no JPEG", name, a.code, a.body)
				}
				wantFiles(t, ts.dir, file)
				wantFile(t, filepath.Join(ts.dir, file), fmt.Sprintf("photo %d", i+1))
			}
		})
	}
}
