package memory

import "github.com/MelloB1989/karmax/internal/store"

// BareName is a folded name (store.AliasKey) without the honorifics said with
// it, as the folders of people compare names.
func BareName(key string) string { return bareName(key) }

// String is the switch's value as it is set.
func (m PeopleDirsMode) String() string {
	switch m {
	case PeopleDirsShadow:
		return "shadow"
	case PeopleDirsOn:
		return "on"
	}
	return "off"
}

// namesOnly is a register that knows names and nothing else.
type namesOnly struct {
	Register
	names, aliases map[string][]string
	x              nameIndex
}

func (n namesOnly) Names() map[string][]string   { return n.names }
func (n namesOnly) Aliases() map[string][]string { return n.aliases }
func (n namesOnly) index() nameIndex             { return n.x }
func (n namesOnly) Named(name string) []string {
	key := store.AliasKey(name)
	return peopleNamed(key, n.aliases, n.names[key])
}

// WhoIs is how the folders of people would find somebody by name in a directory
// with these names. Both maps go by folded name (store.AliasKey) to whose it
// is: names has every full name and alias, aliases the aliases alone.
func WhoIs(names, aliases map[string][]string) func(name string) (id string, ok bool) {
	p := &peopleDirs{reg: namesOnly{names: names, aliases: aliases, x: indexNames(names, aliases)}}
	return func(name string) (string, bool) { return p.named(name, "", "") }
}
