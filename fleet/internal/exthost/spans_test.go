package exthost

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
)

func TestTheSpansOfAnExtensionThatFailsAreMissingAndTheOthersCount(t *testing.T) {
	l := &logs{}
	by := map[string]*host{}
	for name, f := range map[string]func(context.Context, ext.Host, string) ([]ext.Span, error){
		"a": nil,
		"b": func(_ context.Context, _ ext.Host, p string) ([]ext.Span, error) {
			return []ext.Span{{Kind: "ci", Label: p, From: time.Unix(1, 0)}, {Kind: "Not a kind", From: time.Unix(1, 0)}, {Kind: "ci"}}, nil
		},
		"c": func(context.Context, ext.Host, string) ([]ext.Span, error) { return nil, errors.New("x") },
		"d": func(context.Context, ext.Host, string) ([]ext.Span, error) { panic("x") },
	} {
		by[name] = &host{ext: ext.Extension{Name: name, Spans: f}, handlers: map[string]http.Handler{}, open: make(chan struct{}, 1), log: l.add}
	}
	got, missing := (&Hosts{by: by}).Spans(t.Context(), "shop")
	if len(got) != 1 || got[0].Kind != "b.ci" || got[0].Label != "shop" || len(missing) != 2 || missing[0] != "c" || missing[1] != "d" {
		t.Errorf("%+v, missing %q", got, missing)
	}
}
