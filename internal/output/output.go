// Package output names photos and saves files without ever leaving half of one.
package output

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"unicode"
)

// Side is the side of the coin that a photo shows.
type Side string

const (
	Obverse Side = "obverse"
	Reverse Side = "reverse"
)

// CheckName reports why s can't be part of a file name.
func CheckName(s string) error {
	switch {
	case s == "":
		return errors.New("can't be empty")
	case strings.ContainsAny(s, `/\`):
		return errors.New("can't contain a slash or a backslash")
	case strings.Contains(s, ".."):
		return errors.New("can't contain two dots in a row")
	case strings.ContainsFunc(s, unicode.IsControl):
		return errors.New("can't contain control characters")
	}
	return nil
}

// Base returns the file name of a photo without the extension, such as
// "123-obverse".
func Base(id string, side Side) (string, error) {
	if err := CheckName(id); err != nil {
		return "", fmt.Errorf("coin id: %w", err)
	}
	if side != Obverse && side != Reverse {
		return "", fmt.Errorf("side must be %s or %s, not %q", Obverse, Reverse, side)
	}
	return id + "-" + string(side), nil
}

// Exists reports whether dir has a file called name. A missing dir has none.
func Exists(dir, name string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dir, name))
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

// Save writes data to name in dir, which has to exist. The file appears
// complete or not at all. Without replace, Save() leaves an existing file alone
// and returns fs.ErrExist.
func Save(dir, name string, data []byte, replace bool) error {
	if err := CheckName(name); err != nil {
		return fmt.Errorf("file name %q: %w", name, err)
	}
	path := filepath.Join(dir, name)
	if !replace {
		exists, err := Exists(dir, name)
		if err != nil {
			return err
		}
		if exists {
			return &fs.PathError{Op: "save", Path: path, Err: fs.ErrExist}
		}
	}

	// Without name in it, this is never too long when name isn't.
	f, err := os.CreateTemp(filepath.Dir(path), ".coinbench-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name()) // does nothing after the rename
	defer f.Close()           // for the early returns, a second Close() does no harm
	if _, err := f.Write(data); err != nil {
		return err
	}
	if err := f.Chmod(0o644); err != nil { // CreateTemp() makes it 0600
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
