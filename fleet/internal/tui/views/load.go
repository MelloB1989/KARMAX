package views

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// FileError is a spec file that did not load.
type FileError struct {
	Path string
	Err  error
}

func (e FileError) Error() string { return e.Err.Error() }

// Load reads every *.yaml, *.yml and *.json in dir, sorted by order and then
// name: the specs that parsed and an error for each file that did not. A
// missing dir has no views.
func Load(dir string) ([]*Spec, []FileError) {
	ents, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, []FileError{{Path: dir, Err: err}}
	}
	var specs []*Spec
	var errs []FileError
	for _, e := range ents {
		name := e.Name()
		ext := strings.ToLower(filepath.Ext(name))
		if e.IsDir() || strings.HasPrefix(name, ".") || ext != ".yaml" && ext != ".yml" && ext != ".json" {
			continue
		}
		path := filepath.Join(dir, name)
		if name == "schema.json" {
			continue
		}
		st, err := os.Stat(path)
		if err == nil && st.Size() > MaxSpecBytes {
			err = fmt.Errorf("%s: spec is larger than %d KiB", path, MaxSpecBytes>>10)
		}
		var data []byte
		if err == nil {
			data, err = os.ReadFile(path)
		}
		if err != nil {
			errs = append(errs, FileError{Path: path, Err: err})
			continue
		}
		s, err := Parse(path, data)
		if err != nil {
			errs = append(errs, FileError{Path: path, Err: err})
			continue
		}
		specs = append(specs, s)
	}
	sort.SliceStable(specs, func(i, j int) bool {
		if specs[i].Order != specs[j].Order {
			return specs[i].Order < specs[j].Order
		}
		if specs[i].Name != specs[j].Name {
			return specs[i].Name < specs[j].Name
		}
		return specs[i].Path < specs[j].Path
	})
	return specs, errs
}
