package custom

import (
	"bytes"
	"fmt"
	"maps"
	"reflect"
	"slices"

	"gopkg.in/yaml.v3"
)

// HasExtension says the file has an extension's name under extensions:.
func (c Config) HasExtension(name string) bool { _, ok := c.Extensions[name]; return ok }

// Extension reads the settings of one extension into a pointer. A key that
// into does not have is an error, with its line in the file.
func (c Config) Extension(name string, into any) error {
	v := reflect.ValueOf(into)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return fmt.Errorf("extensions.%s: its settings want a pointer, not %T", name, into)
	}
	if n, ok := c.Extensions[name]; !ok || n.Tag == "!!null" {
		return nil
	}
	// The whole file is read again, so that a line in an error is the file's;
	// what is not this extension's goes into the inline maps.
	rest := reflect.TypeFor[map[string]any]()
	section := reflect.StructOf([]reflect.StructField{
		{Name: "It", Type: v.Type().Elem(), Tag: reflect.StructTag(fmt.Sprintf("yaml:%q", name))},
		{Name: "Rest", Type: rest, Tag: `yaml:",inline"`},
	})
	file := reflect.New(reflect.StructOf([]reflect.StructField{
		{Name: "Extensions", Type: section, Tag: `yaml:"extensions"`},
		{Name: "Rest", Type: rest, Tag: `yaml:",inline"`},
	}))
	it := file.Elem().Field(0).Field(0)
	it.Set(v.Elem()) // its defaults
	dec := yaml.NewDecoder(bytes.NewReader(c.raw))
	dec.KnownFields(true)
	if err := dec.Decode(file.Interface()); err != nil {
		return fmt.Errorf("extensions.%s: %w", name, err)
	}
	v.Elem().Set(it)
	return nil
}

// ExtensionNames are those under extensions:, sorted.
func (c Config) ExtensionNames() []string { return slices.Sorted(maps.Keys(c.Extensions)) }

// ExtensionLine says where in the file an extension is, as errors begin.
func (c Config) ExtensionLine(name string) string { return c.line("extensions." + name) }

// Line says where in the file a key is, as errors begin.
func (c Config) Line(at string) string { return c.line(at) }
