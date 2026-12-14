// Package profile keeps the saved settings and measurements of each setup.
package profile

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/jlegate/coinbench/internal/output"
)

// MinTolerance is the smallest tolerance calibration can reach, in stops.
const MinTolerance = 0.2

const extension = ".json"

// Linux file systems allow 255 bytes.
const maxFileName = 255

// Region is a rectangle in fractions of the frame. X and Y are the top left corner.
type Region struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	W float64 `json:"w"`
	H float64 `json:"h"`
}

// RB is a red and blue pair, relative to green.
type RB struct {
	R float64 `json:"r"`
	B float64 `json:"b"`
}

// Profile is the saved settings and measurements of one setup.
// SamplingRegion, Target, JPEGLevel, Tint and Reference are zero until they are set.
// A field added later has to accept zero, or older files stop loading.
type Profile struct {
	Name           string  `json:"name"`
	SamplingRegion Region  `json:"samplingRegion"`
	Target         float64 `json:"target"`
	JPEGLevel      float64 `json:"jpegLevel"`
	Tint           RB      `json:"tint"`
	Reference      RB      `json:"reference"`
	Tolerance      float64 `json:"tolerance"` // in stops
	ISO            string  `json:"iso"`
	Aperture       string  `json:"aperture"`
	Shutter        string  `json:"shutter"`
}

// Validate reports why p can't be saved. It doesn't check the camera settings,
// because only the camera knows its values.
func (p Profile) Validate() error {
	if _, err := fileName(p.Name); err != nil {
		return err
	}
	// Written so that NaN fails every check.
	switch {
	case !(p.SamplingRegion == Region{} || p.SamplingRegion.inFrame()):
		return errors.New("the sampling region is empty or outside the frame")
	case !(p.Target >= 0 && p.Target < 1):
		return errors.New("the target must be above 0 and below 1")
	case !(p.JPEGLevel >= 0 && p.JPEGLevel <= 1):
		return errors.New("the JPEG level must be above 0 and at most 1")
	case !(p.Tint == RB{} || p.Tint.positive()):
		return errors.New("the tint's red and blue must be above 0")
	case !(p.Reference == RB{} || p.Reference.positive()):
		return errors.New("the reference's red and blue must be above 0")
	case !(p.Tolerance >= MinTolerance && p.Tolerance <= 1):
		return fmt.Errorf("the tolerance must be from %v to 1 stop", MinTolerance)
	}
	return nil
}

// inFrame has the same limits as Measure() in internal/raw.
func (r Region) inFrame() bool {
	const end = 1 + 1e-9
	return r.X >= 0 && r.Y >= 0 && r.W > 0 && r.H > 0 && r.X+r.W <= end && r.Y+r.H <= end
}

func (c RB) positive() bool {
	return c.R > 0 && c.B > 0 && !math.IsInf(c.R, 0) && !math.IsInf(c.B, 0)
}

// fileName checks the whole file name, because "test." only gets its second
// dot from the extension.
func fileName(name string) (string, error) {
	if name == "" {
		return "", errors.New("the profile name can't be empty")
	}
	if !utf8.ValidString(name) {
		return "", errors.New("the profile name is not valid UTF-8")
	}
	file := name + extension
	if len(file) > maxFileName {
		return "", errors.New("the profile name is too long")
	}
	if err := output.CheckName(file); err != nil {
		return "", fmt.Errorf("the profile's file name %q %w", file, err)
	}
	return file, nil
}

// Store keeps profiles as JSON files in Dir, one for each profile.
type Store struct {
	Dir string
}

// DefaultDir returns the folder for profiles in the user's config folder.
func DefaultDir() (string, error) {
	config, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(config, "coinbench", "profiles"), nil
}

// Save writes p, and creates Dir if it is missing. Without replace it returns
// fs.ErrExist if there is a profile with that name.
func (s Store) Save(p Profile, replace bool) error {
	if err := p.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(p, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return err
	}
	return output.Save(s.Dir, p.Name+extension, append(data, '\n'), replace)
}

// Load returns fs.ErrNotExist if there is no profile with that name.
func (s Store) Load(name string) (Profile, error) {
	file, err := fileName(name)
	if err != nil {
		return Profile{}, err
	}
	data, err := os.ReadFile(filepath.Join(s.Dir, file))
	if err != nil {
		return Profile{}, err
	}
	var p Profile
	// A misspelled key would leave its field at zero without an error.
	if err := json.Unmarshal(data, &p, json.RejectUnknownMembers(true)); err != nil {
		return Profile{}, fmt.Errorf("%s: %w", file, err)
	}
	if p.Name != name {
		return Profile{}, fmt.Errorf("%s: the name in the file is %q", file, p.Name)
	}
	if err := p.Validate(); err != nil {
		return Profile{}, fmt.Errorf("%s: %w", file, err)
	}
	return p, nil
}

// List returns the names of the saved profiles, sorted. It doesn't open them,
// so a broken one is listed too and can be deleted.
func (s Store) List() ([]string, error) {
	entries, err := os.ReadDir(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		name, ok := strings.CutSuffix(entry.Name(), extension)
		if ok && !entry.IsDir() {
			names = append(names, name)
		}
	}
	// ReadDir() sorts with the extension, which puts "20mm tube" before "20mm".
	slices.Sort(names)
	return names, nil
}

// Delete returns fs.ErrNotExist if there is no profile with that name.
func (s Store) Delete(name string) error {
	file, err := fileName(name)
	if err != nil {
		return err
	}
	return os.Remove(filepath.Join(s.Dir, file))
}
