package screen

import (
	"fmt"
	"slices"
)

// Spec is a screen that this fleetctl has. It shows as a tab while the
// followed fleet has the extension for the person who looks.
type Spec struct {
	Name      string // the tab's: "Releases"
	Extension string // whose routes it reads: "releases"
	New       func() Screen
}

var specs []Spec

// Register adds a screen; call it from an init, or before fleetctl's Main.
func Register(s Spec) {
	if s.Name == "" || s.Extension == "" || s.New == nil {
		panic(fmt.Sprintf("screen.Register(%q): want a name, an extension and New", s.Name))
	}
	if slices.ContainsFunc(specs, func(x Spec) bool { return x.Name == s.Name }) {
		panic(fmt.Sprintf("screen.Register(%q): there is one of that name already", s.Name))
	}
	specs = append(specs, s)
}

// All are the registered screens, in the order they registered.
func All() []Spec { return slices.Clone(specs) }
