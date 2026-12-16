// Package record keeps what each corrected JPEG was made with, in a file beside
// the photo.
package record

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"fmt"
	"os"
	"path/filepath"

	"github.com/jlegate/coinbench/internal/output"
	"github.com/jlegate/coinbench/internal/profile"
)

// Record is what a JPEG was corrected with.
type Record struct {
	// Profile is a copy, so a later change to the profile doesn't change it.
	Profile profile.Profile `json:"profile"`
	Adjust  float64         `json:"adjust"` // in stops
}

// FileName returns the name of a photo's record. base is the photo's name
// without its extension.
func FileName(base string) string {
	return base + ".json"
}

// Save writes r to dir, which has to exist. Without replace it returns
// fs.ErrExist if there is a file with that name.
func Save(dir, base string, r Record, replace bool) error {
	if err := r.Profile.Validate(); err != nil {
		return err
	}
	data, err := json.Marshal(r, jsontext.WithIndent("  "))
	if err != nil {
		return err
	}
	return output.Save(dir, FileName(base), append(data, '\n'), replace)
}

// Load returns fs.ErrNotExist if the photo has no record.
func Load(dir, base string) (Record, error) {
	file := FileName(base)
	data, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		return Record{}, err
	}
	var r Record
	// A misspelled key would leave its field at zero without an error.
	if err := json.Unmarshal(data, &r, json.RejectUnknownMembers(true)); err != nil {
		return Record{}, fmt.Errorf("%s: %w", file, err)
	}
	if err := r.Profile.Validate(); err != nil {
		return Record{}, fmt.Errorf("%s: %w", file, err)
	}
	return r, nil
}
