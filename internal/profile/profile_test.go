package profile

import (
	"errors"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The example in the design doc.
var good = Profile{
	Name:           "20mm tube, infinity",
	SamplingRegion: Region{X: 0.03, Y: 0.30, W: 0.10, H: 0.40},
	Target:         0.40,
	JPEGLevel:      0.80,
	Tint:           RB{R: 0.98, B: 1.04},
	Reference:      RB{R: 0.61, B: 0.59},
	Tolerance:      0.2,
	ISO:            "100",
	Aperture:       "8",
	Shutter:        "1/13",
}

const goodJSON = `{
  "name": "20mm tube, infinity",
  "samplingRegion": {
    "x": 0.03,
    "y": 0.3,
    "w": 0.1,
    "h": 0.4
  },
  "target": 0.4,
  "jpegLevel": 0.8,
  "tint": {
    "r": 0.98,
    "b": 1.04
  },
  "reference": {
    "r": 0.61,
    "b": 0.59
  },
  "tolerance": 0.2,
  "iso": "100",
  "aperture": "8",
  "shutter": "1/13"
}
`

func save(t *testing.T, s Store, p Profile) {
	t.Helper()
	if err := s.Save(p, false); err != nil {
		t.Fatalf("Save: %v", err)
	}
}

func wantProfile(t *testing.T, s Store, want Profile) {
	t.Helper()
	got, err := s.Load(want.Name)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got != want {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func wantNames(t *testing.T, s Store, want ...string) {
	t.Helper()
	got, err := s.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("List gives %q, want %q", got, want)
	}
}

// wantFiles checks everything that is in dir, hidden files too.
func wantFiles(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if !slices.Equal(got, want) {
		t.Errorf("the folder holds %q, want %q", got, want)
	}
}

func TestDefaultDir(t *testing.T) {
	config := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", config)
	want := filepath.Join(config, "coinbench", "profiles")
	if got, err := DefaultDir(); err != nil || got != want {
		t.Errorf("got %q, %v, want %q", got, err, want)
	}
	wantFiles(t, config)

	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("HOME", "")
	if got, err := DefaultDir(); err == nil {
		t.Errorf("without a home folder: got %q, want an error", got)
	}
}

func TestRoundTrip(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "coinbench", "profiles")}
	save(t, s, good)
	wantProfile(t, s, good)

	data, err := os.ReadFile(filepath.Join(s.Dir, good.Name+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != goodJSON {
		t.Errorf("the file holds %s, want %s", data, goodJSON)
	}
}

func TestUnfinished(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	p := Profile{
		Name:      "new",
		Tolerance: MinTolerance,
	}
	save(t, s, p)
	wantProfile(t, s, p)
}

func TestNames(t *testing.T) {
	for _, name := range []string{"a.b", ".a", "a.json", "Zürich <5> & \"6\"", strings.Repeat("a", 250)} {
		s := Store{Dir: t.TempDir()}
		p := good
		p.Name = name
		save(t, s, p)
		wantProfile(t, s, p)
		wantNames(t, s, name)
		if err := s.Delete(name); err != nil {
			t.Errorf("Delete: %v", err)
		}
		wantNames(t, s)
	}
}

func TestBadNames(t *testing.T) {
	parent := t.TempDir()
	s := Store{Dir: filepath.Join(parent, "profiles")}
	if err := os.Mkdir(s.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(parent, "x.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "a/b", "..", "../x", `a\b`, "a\nb", "test.", ".", "a\xff", strings.Repeat("a", 251)} {
		p := good
		p.Name = name
		if err := p.Validate(); err == nil {
			t.Errorf("Validate %q: got no error", name)
		}
		if err := s.Save(p, true); err == nil {
			t.Errorf("Save %q: got no error", name)
		}
		// Looking for the file would give fs.ErrNotExist.
		if _, err := s.Load(name); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Load %q: got %v, want the name refused", name, err)
		}
		if err := s.Delete(name); err == nil || errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Delete %q: got %v, want the name refused", name, err)
		}
	}
	wantFiles(t, s.Dir)
	wantFiles(t, parent, "profiles", "x.json")
}

func TestOutOfRange(t *testing.T) {
	nan, inf := math.NaN(), math.Inf(1)
	tests := []struct {
		name   string
		change func(p *Profile)
		want   string
	}{
		{"target 1", func(p *Profile) { p.Target = 1 }, "target"},
		{"negative target", func(p *Profile) { p.Target = -0.1 }, "target"},
		{"NaN target", func(p *Profile) { p.Target = nan }, "target"},
		{"JPEG level above 1", func(p *Profile) { p.JPEGLevel = 1.01 }, "JPEG level"},
		{"negative JPEG level", func(p *Profile) { p.JPEGLevel = -0.1 }, "JPEG level"},
		{"NaN JPEG level", func(p *Profile) { p.JPEGLevel = nan }, "JPEG level"},
		{"region too wide", func(p *Profile) { p.SamplingRegion.W = 0.98 }, "region"},
		{"region too high", func(p *Profile) { p.SamplingRegion.H = 0.71 }, "region"},
		{"region without width", func(p *Profile) { p.SamplingRegion.W = 0 }, "region"},
		{"region without height", func(p *Profile) { p.SamplingRegion.H = 0 }, "region"},
		{"negative x", func(p *Profile) { p.SamplingRegion.X = -0.01 }, "region"},
		{"negative y", func(p *Profile) { p.SamplingRegion.Y = -0.01 }, "region"},
		{"NaN x", func(p *Profile) { p.SamplingRegion.X = nan }, "region"},
		{"region with only a corner", func(p *Profile) { p.SamplingRegion = Region{X: 0.5} }, "region"},
		{"tint without red", func(p *Profile) { p.Tint.R = 0 }, "tint"},
		{"infinite red tint", func(p *Profile) { p.Tint.R = inf }, "tint"},
		{"infinite blue tint", func(p *Profile) { p.Tint.B = inf }, "tint"},
		{"NaN red tint", func(p *Profile) { p.Tint.R = nan }, "tint"},
		{"NaN blue tint", func(p *Profile) { p.Tint.B = nan }, "tint"},
		{"reference without blue", func(p *Profile) { p.Reference.B = 0 }, "reference"},
		{"tolerance too small", func(p *Profile) { p.Tolerance = 0.19 }, "tolerance"},
		{"no tolerance", func(p *Profile) { p.Tolerance = 0 }, "tolerance"},
		{"tolerance too large", func(p *Profile) { p.Tolerance = 1.01 }, "tolerance"},
		{"NaN tolerance", func(p *Profile) { p.Tolerance = nan }, "tolerance"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := Store{Dir: t.TempDir()}
			p := good
			tt.change(&p)
			if err := p.Validate(); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Validate: got %v, want an error about the %s", err, tt.want)
			}
			if err := s.Save(p, false); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Save: got %v, want an error about the %s", err, tt.want)
			}
			wantFiles(t, s.Dir)
		})
	}
}

func TestLimits(t *testing.T) {
	p := good
	p.SamplingRegion = Region{X: 0.7, Y: 0.1, W: 0.3 + 5e-10, H: 0.9 + 5e-10}
	p.JPEGLevel = 1
	p.Tolerance = 1
	if err := p.Validate(); err != nil {
		t.Error(err)
	}
}

func TestBrokenFiles(t *testing.T) {
	tests := []struct {
		name     string
		old, new string
		want     string
	}{
		{"cut short", "\"1/13\"\n}\n", "", "unexpected EOF"},
		{"a second bracket", "}\n", "}}\n", "after top-level value"},
		{"misspelled key", `"jpegLevel"`, `"jpeglevel"`, "jpeglevel"},
		{"the same key twice", `"iso": "100"`, `"iso": "100", "iso": "200"`, `"iso"`},
		{"another name", good.Name, "20mm tube", "name in the file"},
		{"no tolerance", `"tolerance": 0.2,`, "", "the tolerance must"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := Store{Dir: t.TempDir()}
			// The last one, because brackets are in there more than once.
			i := strings.LastIndex(goodJSON, tt.old)
			if i < 0 {
				t.Fatalf("%q is not in the file", tt.old)
			}
			data := goodJSON[:i] + tt.new + goodJSON[i+len(tt.old):]
			if err := os.WriteFile(filepath.Join(s.Dir, good.Name+".json"), []byte(data), 0o644); err != nil {
				t.Fatal(err)
			}

			got, err := s.Load(good.Name)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("got %v, want an error with %q", err, tt.want)
			}
			if got != (Profile{}) {
				t.Errorf("got %+v with the error, want nothing", got)
			}
			wantNames(t, s, good.Name)
			if err := s.Delete(good.Name); err != nil {
				t.Errorf("Delete: %v", err)
			}
		})
	}
}

func TestMissing(t *testing.T) {
	for _, dir := range []string{t.TempDir(), filepath.Join(t.TempDir(), "missing")} {
		s := Store{Dir: dir}
		if _, err := s.Load("a"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Load: got %v, want fs.ErrNotExist", err)
		}
		if err := s.Delete("a"); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Delete: got %v, want fs.ErrNotExist", err)
		}
		wantNames(t, s)
	}
}

// A file where the folder should be.
func TestBadFolder(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "profiles")}
	if err := os.WriteFile(s.Dir, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if got, err := s.List(); err == nil {
		t.Errorf("List: got %q, want an error", got)
	}
}

func TestSaveKeepsOld(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	save(t, s, good)
	changed := good
	changed.Target = 0.5

	if err := s.Save(changed, false); !errors.Is(err, fs.ErrExist) {
		t.Errorf("got %v, want fs.ErrExist", err)
	}
	wantProfile(t, s, good)

	if err := s.Save(changed, true); err != nil {
		t.Errorf("replacing: %v", err)
	}
	wantProfile(t, s, changed)
}

func TestFailedSaveKeepsOld(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("root can write to any folder")
	}
	s := Store{Dir: t.TempDir()}
	save(t, s, good)
	// Writing straight into the old file would still work.
	if err := os.Chmod(s.Dir, 0o555); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(s.Dir, 0o755) // or the folder can't be removed
	changed := good
	changed.Target = 0.5
	if err := s.Save(changed, true); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("got %v, want fs.ErrPermission", err)
	}
	wantProfile(t, s, good)
}

func TestListAndDelete(t *testing.T) {
	s := Store{Dir: t.TempDir()}
	for _, name := range []string{"b", "a tube", "c", "a"} {
		p := good
		p.Name = name
		save(t, s, p)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, "notes.txt"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(s.Dir, "folder.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantNames(t, s, "a", "a tube", "b", "c")

	if err := s.Delete("b"); err != nil {
		t.Errorf("Delete: %v", err)
	}
	wantNames(t, s, "a", "a tube", "c")
}
