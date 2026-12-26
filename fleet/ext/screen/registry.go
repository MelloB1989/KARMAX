package screen

import (
	"fmt"
	"slices"
	"strings"
)

// Spec is a screen that this fleetctl has. It shows as a tab while the
// followed fleet has the extension for the person who looks.
type Spec struct {
	Name      string // the tab's: "Releases"
	Extension string // whose routes it reads: "releases"
	// Key opens the tab from every other one: a capital letter that no tab
	// uses, such as I. Without one the tab has its number.
	Key string
	New func() Screen
}

// taken are the capitals that fleetctl or one of its own tabs uses.
const taken = "DFGJKLNPRSTWXY"

var specs []Spec

// Register adds a screen; call it from an init, or before fleetctl's Main.
func Register(s Spec) {
	if s.Name == "" || s.Extension == "" || s.New == nil {
		panic(fmt.Sprintf("screen.Register(%q): want a name, an extension and New", s.Name))
	}
	if slices.ContainsFunc(specs, func(x Spec) bool { return x.Name == s.Name }) {
		panic(fmt.Sprintf("screen.Register(%q): there is one of that name already", s.Name))
	}
	if s.Key != "" {
		if len(s.Key) != 1 || s.Key < "A" || s.Key > "Z" || strings.Contains(taken, s.Key) {
			panic(fmt.Sprintf("screen.Register(%q): the key %q is not a free capital letter", s.Name, s.Key))
		}
		if slices.ContainsFunc(specs, func(x Spec) bool { return x.Key == s.Key }) {
			panic(fmt.Sprintf("screen.Register(%q): another screen has the key %q", s.Name, s.Key))
		}
	}
	specs = append(specs, s)
}

// All are the registered screens, in the order they registered.
func All() []Spec { return slices.Clone(specs) }
