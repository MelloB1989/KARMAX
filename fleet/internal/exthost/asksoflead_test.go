package exthost

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/MelloB1989/karmax/fleet/ext"
)

// Only a yes takes the question over: no function, an error, a panic and a no leave it to fleetd.
func TestOnlyAYesTakesTheQuestionOfALeadOver(t *testing.T) {
	l := &logs{}
	with := func(f func(context.Context, ext.Host, string) (bool, error)) *Hosts {
		return &Hosts{by: map[string]*host{
			"a": {ext: ext.Extension{Name: "a"}, open: make(chan struct{}, 1), log: l.add},
			"b": {ext: ext.Extension{Name: "b", AsksOfLead: f}, handlers: map[string]http.Handler{}, open: make(chan struct{}, 1), log: l.add},
		}}
	}
	for name, c := range map[string]struct {
		f            func(context.Context, ext.Host, string) (bool, error)
		want, notYet bool
	}{
		"none":  {nil, false, false},
		"yes":   {func(_ context.Context, _ ext.Host, p string) (bool, error) { return p == "shop", nil }, true, false},
		"no":    {func(context.Context, ext.Host, string) (bool, error) { return false, nil }, false, true},
		"error": {func(context.Context, ext.Host, string) (bool, error) { return true, errors.New("x") }, false, false},
		"panic": {func(context.Context, ext.Host, string) (bool, error) { panic("x") }, false, false},
	} {
		if got, notYet := with(c.f).AsksOfLead(t.Context(), "shop"); got != c.want || notYet != c.notYet {
			t.Errorf("%s: %v %v", name, got, notYet)
		}
	}
}
