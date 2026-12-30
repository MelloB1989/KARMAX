package access

import (
	"errors"
	"fmt"
	"io"
)

// Secret is one value. It says "hidden" wherever it is printed, logged or
// marshalled; append and conversion are the only ways to its bytes.
type Secret []byte

const hidden = "hidden"

func (Secret) String() string               { return hidden }
func (Secret) GoString() string             { return hidden }
func (Secret) Format(f fmt.State, _ rune)   { _, _ = io.WriteString(f, hidden) }
func (Secret) MarshalJSON() ([]byte, error) { return []byte(`"` + hidden + `"`), nil }
func (Secret) MarshalText() ([]byte, error) { return []byte(hidden), nil }

// UnmarshalJSON takes the value as it is on the wire: plain characters, no escapes.
func (s *Secret) UnmarshalJSON(b []byte) error {
	if len(b) < 2 || b[0] != '"' || b[len(b)-1] != '"' {
		return errors.New("a value is not a string")
	}
	b = b[1 : len(b)-1]
	for _, c := range b {
		if !plain(c) {
			return errors.New("a value has a character that no value has")
		}
	}
	*s = append(Secret(nil), b...)
	return nil
}

// plain says that c needs no escape in JSON and cannot end a line.
func plain(c byte) bool { return c > ' ' && c < 0x7f && c != '"' && c != '\\' }

// Values are the values of one answer, by name.
type Values map[string]Secret

// Wipe overwrites them.
func (v Values) Wipe() {
	for _, s := range v {
		clear(s)
	}
	clear(v)
}
