package devpods

import (
	"archive/tar"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
)

// Manifest is the first file of a backup.
type Manifest struct {
	V       int    `json:"v"`
	Chat    string `json:"chat"`
	Session string `json:"session"`
}

var plainSession = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// ReadManifest says what a file is a backup of. Nothing else in it is read
// here: it is laid out in the devpod, as the devpod's user.
func ReadManifest(r io.Reader) (Manifest, error) {
	var out Manifest
	z, err := gzip.NewReader(r)
	if err != nil {
		return out, errors.New("it is no .tar.gz")
	}
	t := tar.NewReader(z)
	h, err := t.Next()
	if err != nil || h.Name != "manifest.json" || h.Typeflag != tar.TypeReg {
		return out, errors.New("it does not begin with a manifest.json")
	}
	if err := json.NewDecoder(io.LimitReader(t, 1<<20)).Decode(&out); err != nil {
		return out, fmt.Errorf("its manifest.json: %w", err)
	}
	if out.V != 1 || !plainSession.MatchString(out.Session) {
		return out, errors.New("its manifest.json is none of a backup")
	}
	return out, nil
}
