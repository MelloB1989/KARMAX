package exthost

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
)

func init() {
	ext.Register(ext.Extension{Name: "rights", APIs: route("rights"),
		Start: func(context.Context, ext.Host) (map[string]http.Handler, error) {
			h := http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})
			return map[string]http.Handler{"GET it": h, "POST echo": h}, nil
		},
		MayRead: func(ctx context.Context, _ ext.Host, who ext.Person, repos []string) (map[string]bool, error) {
			switch who.Login {
			case "panic":
				panic("on this one")
			case "wait":
				<-ctx.Done()
				return map[string]bool{"api": true}, nil
			case "error":
				return map[string]bool{"api": true}, errors.New("no route")
			}
			repos[0] = "changed"
			return map[string]bool{"api": true}, nil
		}})
}

func TestWhoMayReadIsANoWhenNobodyAnswers(t *testing.T) {
	old := askTime
	askTime = 300 * time.Millisecond
	defer func() { askTime = old }()
	l := &logs{}
	hs := Start(t.Context(), parse(t, "extensions:\n  rights: {}\n  forgets: {}\n"), fakeFleet{}, t.TempDir(), l.add)
	if err := started(t, hs, "rights"); err != nil {
		t.Fatal(err)
	}
	_ = started(t, hs, "forgets")
	ask := func(name, login string) (map[string]bool, error) {
		return hs.MayRead(t.Context(), name, ext.Person{Login: login}, []string{"api"})
	}
	for login, want := range map[string]error{"panic": ErrPanicked, "wait": ErrSlow} {
		if may, err := ask("rights", login); !errors.Is(err, want) || may != nil {
			t.Errorf("%s: %v %v", login, may, err)
		}
	}
	if may, err := ask("rights", "error"); err == nil || may != nil {
		t.Errorf("error: %v %v", may, err)
	}
	for _, name := range []string{"forgets", "off", "good"} {
		if may, err := ask(name, "ada"); err == nil || may != nil {
			t.Errorf("%s: %v %v", name, may, err)
		}
	}
	for name, want := range map[string]error{"rights": nil, "forgets": ErrFailed, "off": ErrOff} {
		if err := hs.Runs(name); !errors.Is(err, want) {
			t.Errorf("%s runs: %v, want %v", name, err, want)
		}
	}
	repos := []string{"api"}
	if may, err := hs.MayRead(t.Context(), "rights", ext.Person{Login: "ada"}, repos); err != nil || !may["api"] || repos[0] != "api" {
		t.Errorf("%v %v %v", may, err, repos)
	}
	if !l.has("panic in MayRead") {
		t.Error(l.all)
	}
	if err := Check(parse(t, "extensions:\n  good: {dir: x}\nrepo_rights: good\n")); err == nil || err.Error() != "line 3: repo_rights: the extension good does not say who may read a repo" {
		t.Errorf("%v", err)
	}
	if err := Check(parse(t, "extensions:\n  rights: {}\nrepo_rights: rights\n")); err != nil {
		t.Error(err)
	}
}
