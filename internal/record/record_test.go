package record

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jlegate/coinbench/internal/profile"
)

// full has every field set.
var full = Record{
	Profile: profile.Profile{
		Name:           "20mm tube, infinity",
		SamplingRegion: profile.Region{X: 0.03, Y: 0.30, W: 0.10, H: 0.40},
		Target:         0.40,
		JPEGLevel:      0.80,
		Tint:           profile.RB{R: 0.98, B: 1.04},
		Reference:      profile.RB{R: 0.61, B: 0.59},
		Tolerance:      0.2,
		ISO:            "100",
		Aperture:       "8",
		Shutter:        "1/13",
	},
	Adjust: -1,
}

const base = "1-obverse"

func save(t *testing.T, dir string, r Record, replace bool) {
	t.Helper()
	if err := Save(dir, base, r, replace); err != nil {
		t.Fatal(err)
	}
}

func wantRecord(t *testing.T, dir string, want Record) {
	t.Helper()
	got, err := Load(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func wantEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Errorf("%s holds %v, %v, want nothing", dir, entries, err)
	}
}

func write(t *testing.T, dir, data string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, FileName(base)), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	save(t, dir, full, false)
	wantRecord(t, dir, full)

	path := filepath.Join(dir, "1-obverse.json")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode() != 0o644 {
		t.Errorf("the mode is %v, want 0644", info.Mode())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(string(data), "{\n  \"profile\": {\n    \"name\"") || !strings.HasSuffix(string(data), "\n  \"adjust\": -1\n}\n") {
		t.Errorf("the file is not indented or has no newline at the end:\n%s", data)
	}
}

func TestZeroFields(t *testing.T) {
	dir := t.TempDir()
	r := full
	r.Profile.Tint = profile.RB{}
	r.Profile.Reference = profile.RB{}
	r.Adjust = 0
	save(t, dir, r, false)
	wantRecord(t, dir, r)
	data, err := os.ReadFile(filepath.Join(dir, FileName(base)))
	if err != nil || !strings.Contains(string(data), `"adjust": 0`) {
		t.Errorf("got %s, %v, want an adjust of 0 in it", data, err)
	}
}

func TestSaveReplace(t *testing.T) {
	dir := t.TempDir()
	save(t, dir, full, false)
	other := full
	other.Profile.Name = "macro"
	if err := Save(dir, base, other, false); !errors.Is(err, fs.ErrExist) {
		t.Errorf("without replace: got %v, want fs.ErrExist", err)
	}
	wantRecord(t, dir, full)
	save(t, dir, other, true)
	wantRecord(t, dir, other)
}

func TestSaveErrors(t *testing.T) {
	t.Run("a bad profile", func(t *testing.T) {
		dir := t.TempDir()
		r := full
		r.Profile.Tolerance = 0
		if err := Save(dir, base, r, false); err == nil || !strings.Contains(err.Error(), "tolerance") {
			t.Errorf("got %v, want an error about the tolerance", err)
		}
		wantEmpty(t, dir)
	})
	t.Run("a missing folder", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "missing")
		if err := Save(dir, base, full, false); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("got %v, want fs.ErrNotExist", err)
		}
	})
	t.Run("onto a folder", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, FileName(base))
		if err := os.Mkdir(path, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, replace := range []bool{false, true} {
			if err := Save(dir, base, full, replace); err == nil {
				t.Errorf("with replace %v: got no error", replace)
			}
		}
		wantEmpty(t, path)
	})
}

func TestLoadErrors(t *testing.T) {
	dir := t.TempDir()
	if _, err := Load(dir, base); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing file: got %v, want fs.ErrNotExist", err)
	}

	for _, tt := range []struct {
		name string
		data string
		want string // part of the error
	}{
		{"empty", "", "EOF"},
		{"broken", `{"profile":`, "EOF"},
		{"no fields", "{}", "name can't be empty"},
		{"null", "null", "name can't be empty"},
		{"another kind", `{"lens": "macro"}`, "unknown"},
		{"an unknown key", `{"profile": {"name": "macro", "tolerance": 0.2}, "ajust": -1}`, "ajust"},
		{"an unknown key in the profile", `{"profile": {"name": "macro", "tolerance": 0.2, "colour": 1}, "adjust": 0}`, "colour"},
		{"a bad tolerance", `{"profile": {"name": "macro", "tolerance": 2}, "adjust": 0}`, "tolerance"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			write(t, dir, tt.data)
			r, err := Load(dir, base)
			if err == nil || !strings.HasPrefix(err.Error(), "1-obverse.json: ") || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error with the file name and %q", err, tt.want)
			}
			if r != (Record{}) {
				t.Errorf("got %+v with the error", r)
			}
		})
	}
}

func TestLoadWithoutAdjust(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, `{"profile": {"name": "macro", "tolerance": 0.2}}`)
	wantRecord(t, dir, Record{Profile: profile.Profile{
		Name:      "macro",
		Tolerance: 0.2,
	}})
}
