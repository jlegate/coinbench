package output

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
)

func save(t *testing.T, dir, name, data string, replace bool) {
	t.Helper()
	if err := Save(dir, name, []byte(data), replace); err != nil {
		t.Fatalf("Save: %v", err)
	}
}

func wantContent(t *testing.T, path, want string) {
	t.Helper()
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Errorf("%s holds %q, want %q", filepath.Base(path), got, want)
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

func TestBase(t *testing.T) {
	for _, tt := range []struct {
		id   string
		side Side
		want string
	}{
		{"123", Obverse, "123-obverse"},
		{"123", Reverse, "123-reverse"},
		{"RIC 12a", Obverse, "RIC 12a-obverse"},
		{"2026.001", Reverse, "2026.001-reverse"},
		{"Zürich 5", Obverse, "Zürich 5-obverse"},
	} {
		got, err := Base(tt.id, tt.side)
		if err != nil || got != tt.want {
			t.Errorf("Base(%q, %q): got %q, %v, want %q", tt.id, tt.side, got, err, tt.want)
		}
	}

	for _, id := range []string{"", "a/b", `a\b`, "..", "a..b", "../x", "a\nb", "a\tb", "a\x00b", "a\x7fb"} {
		got, err := Base(id, Obverse)
		if err == nil {
			t.Errorf("id %q: got %q, want an error", id, got)
		} else if !strings.HasPrefix(err.Error(), "coin id: ") {
			t.Errorf("id %q: the error doesn't name the coin id: %v", id, err)
		}
	}
	for _, side := range []Side{"", "edge", "Obverse"} {
		if got, err := Base("123", side); err == nil {
			t.Errorf("side %q: got %q, want an error", side, got)
		}
	}
}

func TestExists(t *testing.T) {
	dir := t.TempDir()
	save(t, dir, "a.cr2", "photo", false)
	// It leads nowhere, but saving would replace it.
	if err := os.Symlink("nowhere", filepath.Join(dir, "link.cr2")); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		dir  string
		name string
		want bool
	}{
		{dir, "a.cr2", true},
		{dir, "link.cr2", true},
		{dir, "a.jpg", false},
		{filepath.Join(dir, "missing"), "a.cr2", false},
	} {
		got, err := Exists(tt.dir, tt.name)
		if err != nil || got != tt.want {
			t.Errorf("%s in %s: got %v, %v, want %v", tt.name, tt.dir, got, err, tt.want)
		}
	}

	if _, err := Exists(dir, strings.Repeat("a", 256)); err == nil {
		t.Error("a name that is too long gave no error")
	}
}

func TestSave(t *testing.T) {
	// The second name is as long as Linux allows.
	for _, name := range []string{"123-obverse.cr2", strings.Repeat("a", 251) + ".cr2"} {
		dir := t.TempDir()
		// /tmp can be another file system, so the temporary file can't go there.
		t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
		if exists, err := Exists(dir, name); exists || err != nil {
			t.Errorf("Exists before saving: got %v, %v", exists, err)
		}
		save(t, dir, name, "photo", false)
		path := filepath.Join(dir, name)
		wantContent(t, path, "photo")
		wantFiles(t, dir, name)
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := info.Mode(); got != 0o644 {
			t.Errorf("the mode is %v, want 0644", got)
		}
	}
}

func TestSaveInCurrentFolder(t *testing.T) {
	dir := t.TempDir()
	t.Chdir(dir)
	t.Setenv("TMPDIR", filepath.Join(dir, "missing"))
	save(t, "", "a.cr2", "photo", false)
	wantContent(t, "a.cr2", "photo")
	wantFiles(t, dir, "a.cr2")
}

func TestSaveKeepsExisting(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "a.cr2")
	save(t, dir, "a.cr2", "old", false)

	if err := Save(dir, "a.cr2", []byte("new"), false); !errors.Is(err, fs.ErrExist) {
		t.Errorf("got %v, want fs.ErrExist", err)
	}
	wantContent(t, path, "old")
	wantFiles(t, dir, "a.cr2")

	save(t, dir, "a.cr2", "new", true)
	wantContent(t, path, "new")
	wantFiles(t, dir, "a.cr2")
}

// Writing into the old file would change what its other name holds too.
func TestReplaceSwapsFiles(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	save(t, dir, "a.cr2", "old", false)
	if err := os.Link(filepath.Join(dir, "a.cr2"), link); err != nil {
		t.Fatal(err)
	}
	save(t, dir, "a.cr2", "new", true)
	wantContent(t, filepath.Join(dir, "a.cr2"), "new")
	wantContent(t, link, "old")
}

func TestSaveBadFolder(t *testing.T) {
	parent := t.TempDir()
	if err := Save(filepath.Join(parent, "missing"), "a.cr2", []byte("photo"), false); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("missing folder: got %v, want fs.ErrNotExist", err)
	}
	wantFiles(t, parent)

	if os.Getuid() == 0 {
		t.Skip("root can write to any folder")
	}
	readOnly := t.TempDir()
	if err := os.Chmod(readOnly, 0o555); err != nil {
		t.Fatal(err)
	}
	if err := Save(readOnly, "a.cr2", []byte("photo"), false); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("read-only folder: got %v, want fs.ErrPermission", err)
	}
}

func TestFailedWrite(t *testing.T) {
	dir := t.TempDir()
	save(t, dir, "a.cr2", "old", false)

	// Stands in for a full disk: no file can grow past 4 bytes.
	var limit syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}
	small := limit
	small.Cur = 4
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &small); err != nil {
		t.Fatal(err)
	}
	err := Save(dir, "a.cr2", []byte("new photo"), true)
	if err := syscall.Setrlimit(syscall.RLIMIT_FSIZE, &limit); err != nil {
		t.Fatal(err)
	}

	if !errors.Is(err, syscall.EFBIG) {
		t.Errorf("got %v, want EFBIG", err)
	}
	wantContent(t, filepath.Join(dir, "a.cr2"), "old")
	wantFiles(t, dir, "a.cr2")
}

func TestFailedRename(t *testing.T) {
	dir := t.TempDir()
	// A file can't replace a folder.
	if err := os.Mkdir(filepath.Join(dir, "a.cr2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, "a.cr2", []byte("photo"), true); err == nil {
		t.Error("got no error")
	}
	wantFiles(t, dir, "a.cr2")
}

func TestSaveStaysInFolder(t *testing.T) {
	parent := t.TempDir()
	dir := filepath.Join(parent, "photos")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"", "../a.cr2", "x/../../a.cr2", "a\nb.cr2"} {
		if err := Save(dir, name, []byte("photo"), false); err == nil {
			t.Errorf("%q: got no error", name)
		}
	}
	wantFiles(t, dir)
	wantFiles(t, parent, "photos")
}
