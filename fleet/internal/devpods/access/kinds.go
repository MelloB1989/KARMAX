package access

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext/devpods"
)

// Kind is one kind of access. Another kind is one more entry in Kinds: a
// command in the devpod gets its values with `devpod-link get <kind> [name]`.
type Kind struct {
	Values  []string // the names of its values: an answer has these and no others
	Named   bool     // there are several, told apart by name
	Expires bool     // an answer must say when its values expire
	Set     []string // what an offer may tell the devpod about it
	SetTo   []string // the only values that Set's keys may have; nil: any
	SetSome bool     // every offer of it sets one key at least
	Shown   bool     // its settings say what it opens, and so are part of its name to the model
	Own     bool     // never shared: each chat asks for its own, by what it is offered itself
}

// Kinds is every kind there is.
var Kinds = map[string]Kind{
	devpods.GitHub: {Values: []string{"token"}},
	devpods.AWS: {
		Values:  []string{"access_key_id", "secret_access_key", "session_token"},
		Named:   true,
		Expires: true,
		Set:     []string{"region", "output"},
	},
	// A service more is one more key in Set, and its scope in the client.
	devpods.Google: {Values: []string{"token"}, Expires: true, Set: googleKeys(), SetTo: []string{"read"}, SetSome: true, Shown: true, Own: true},
}

const (
	mostOffered = 200
	mostRefuse  = 200 // bytes
	// A shorter value could not be masked without hiding ordinary words too.
	leastValue = 16
	mostValue  = 8 << 10
)

// Names and settings are written into configuration files and command lines in
// the devpod, so they have no space, quote or line end, and no leading dash.
var (
	nameRule = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.@/+-]{0,127}$`)
	setRule  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
)

// googleKeys are the services of devpods.GoogleServices, in its order, which
// is the order in which `devpod-link access` shows them.
func googleKeys() (keys []string) {
	for _, s := range devpods.GoogleServices {
		keys = append(keys, s.Key)
	}
	return keys
}

// CanBe says that there may be such an access at all, offered or not.
func CanBe(kind, name string) bool {
	_, ok := Kinds[kind]
	return ok && (name == "" || nameRule.MatchString(name))
}

func checkOffer(offer []devpods.Offered) error {
	if len(offer) > mostOffered {
		return fmt.Errorf("%w: more than %d are offered", ErrBad, mostOffered)
	}
	seen := map[[2]string]bool{}
	for i, o := range offer {
		k, ok := Kinds[o.Kind]
		if !ok {
			return fmt.Errorf("%w: entry %d is of no known kind", ErrBad, i+1)
		}
		if k.Named != (o.Name != "") || k.Named && !nameRule.MatchString(o.Name) {
			return fmt.Errorf("%w: entry %d (%s) has a name that cannot be used", ErrBad, i+1, o.Kind)
		}
		if seen[[2]string{o.Kind, o.Name}] {
			return fmt.Errorf("%w: entry %d is there twice", ErrBad, i+1)
		}
		seen[[2]string{o.Kind, o.Name}] = true
		if k.SetSome && len(o.Set) == 0 {
			return fmt.Errorf("%w: entry %d (%s) sets nothing", ErrBad, i+1, o.Kind)
		}
		for key, v := range o.Set {
			if !slices.Contains(k.Set, key) || !setRule.MatchString(v) || k.SetTo != nil && !slices.Contains(k.SetTo, v) {
				return fmt.Errorf("%w: entry %d (%s) sets what cannot be set", ErrBad, i+1, o.Kind)
			}
		}
	}
	return nil
}

// checkAnswer gives the values of an answer as bytes that can be overwritten,
// and until when they may be used. Its errors never have a part of a value, nor
// a name that the client made up.
func checkAnswer(kind string, a devpods.Answer, now time.Time) (Values, time.Time, error) {
	k := Kinds[kind]
	if len(a.Values) != len(k.Values) {
		return nil, time.Time{}, fmt.Errorf("%w: %s has the values %v and no others", ErrBad, kind, k.Values)
	}
	for _, name := range k.Values {
		v := a.Values[name]
		if len(v) < leastValue || len(v) > mostValue {
			return nil, time.Time{}, fmt.Errorf("%w: %s is missing, or not of %d to %d bytes", ErrBad, name, leastValue, mostValue)
		}
		for i := range len(v) {
			if !plain(v[i]) {
				return nil, time.Time{}, fmt.Errorf("%w: %s has a character that no such value has", ErrBad, name)
			}
		}
	}
	until := now.Add(devpods.MostHeld)
	switch {
	case a.Expires == nil && k.Expires:
		return nil, time.Time{}, fmt.Errorf("%w: %s needs expires", ErrBad, kind)
	case a.Expires != nil && !a.Expires.After(now):
		return nil, time.Time{}, fmt.Errorf("%w: expires has passed", ErrBad)
	case a.Expires != nil && a.Expires.Before(until):
		until = *a.Expires
	}
	values := Values{}
	for _, name := range k.Values {
		values[name] = Secret(a.Values[name])
	}
	return values, until, nil
}

func checkRefusal(a devpods.Answer) error {
	if len(a.Values) > 0 {
		return fmt.Errorf("%w: an answer has values or refuse, not both", ErrBad)
	}
	if len(a.Refuse) > mostRefuse {
		return fmt.Errorf("%w: refuse is longer than %d bytes", ErrBad, mostRefuse)
	}
	for _, r := range a.Refuse {
		if r < ' ' || r == 0x7f {
			return fmt.Errorf("%w: refuse is not one line", ErrBad)
		}
	}
	return nil
}

// What the callers map to a status.
var (
	ErrNoClient = errors.New("this login has no stream with access=1 open on this chat")       // 409 to an offer, 403 to an answer
	ErrOver     = errors.New("it was answered already, is too late, or is not asked any more") // 409
	ErrBad      = errors.New("not taken")                                                      // 400
)

var chatRule = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

// IsChat says that a text can be a chat's id.
func IsChat(id string) bool { return chatRule.MatchString(id) }

// Refusal is why the devpod does not get what it asked for: what the model reads.
type Refusal struct{ Reason string }

func (r *Refusal) Error() string { return r.Reason }
