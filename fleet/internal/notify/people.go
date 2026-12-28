package notify

import (
	"slices"
	"strings"
	"unicode"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Person is somebody who may be told something.
type Person struct{ Login, Name, Email string }

// Find is who of people a word for a person means: their login or email, else their name, whole or in part ("Asha" for
// Asha Rao). More than one is no answer: whoever asked must say which.
func Find(people []Person, to string) []Person {
	to = strings.TrimSpace(to)
	if to == "" {
		return nil
	}
	pick := func(is func(p Person) bool) (out []Person) {
		for _, p := range people {
			if is(p) {
				out = append(out, p)
			}
		}
		return out
	}
	want := words(to)
	for _, is := range []func(Person) bool{
		func(p Person) bool { return strings.EqualFold(p.Login, to) },
		func(p Person) bool { return p.Email != "" && strings.EqualFold(p.Email, to) },
		func(p Person) bool {
			return len(want) > 0 && len(want) == len(words(p.Name)) && within(want, words(p.Name))
		},
		func(p Person) bool { return len(want) > 0 && within(want, words(p.Name)) },
	} {
		if out := pick(is); len(out) > 0 {
			return out
		}
	}
	return nil
}

func words(s string) []string {
	return strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.Is(unicode.M, r) })
}

func within(want, have []string) bool {
	return !slices.ContainsFunc(want, func(w string) bool { return !slices.Contains(have, w) })
}

// Shown is a person as the API has them.
func (p Person) Shown() fleetapi.Person { return fleetapi.Person{Login: p.Login, Name: p.Name} }
