package agentwatch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

type still struct{ text string }

func (s still) Follow(ctx context.Context, _ string, from, _ int64, w io.Writer) error {
	fmt.Fprintf(w, "\n%d %d\n%s", max(from, 0), len(s.text), s.text[max(from, 0):])
	<-ctx.Done()
	return ctx.Err()
}
func (s still) Range(context.Context, string, int64, int) ([]byte, error) {
	return nil, errors.New("not here")
}

func TestReadersAreBounded(t *testing.T) {
	t.Parallel()
	m := &Manager{Log: t.Logf, Linger: time.Hour, Source: func(slot string) (Source, string) { return still{"x\n"}, slot[:1] },
		Mask: func() (func(string) string, error) { return nil, errors.New("one is not to be opened") }}
	op := Watcher{Login: "op", Steers: true}
	var leaves []func()
	for i := range maxHost {
		_, leave, err := m.Watch(fmt.Sprintf("a%d", i), "s", op)
		if err != nil {
			t.Fatal(err)
		}
		leaves = append(leaves, leave)
	}
	if _, _, err := m.Watch("a9", "s", op); !errors.Is(err, ErrBusy) {
		t.Errorf("one more on that host: %v", err)
	}
	if _, _, err := m.Watch("a0", "s", op); err != nil || m.Open() != maxHost {
		t.Errorf("one that is open: %v", err)
	}
	leaves[1]()
	leaves[1]()
	r, _, err := m.Watch("a9", "s", op) // in the place of one nobody watches
	if err != nil || m.Open() != maxHost {
		t.Errorf("%d open: %v", m.Open(), err)
	}
	if _, err := r.Mask(); err == nil {
		t.Error("shown with a secret that could not be opened")
	}
	for i := 0; m.Open() < maxOpen; i++ {
		if _, _, err := m.Watch(fmt.Sprintf("%c%d", 'b'+i/maxHost, i), "s", op); err != nil {
			t.Fatal(err)
		}
	}
	if _, _, err := m.Watch("z1", "s", op); !errors.Is(err, ErrBusy) {
		t.Errorf("one more of all: %v", err)
	}
}

func TestMemoryIsBounded(t *testing.T) {
	t.Parallel()
	r := &Reader{m: &Manager{}, grew: make(chan struct{})}
	w := &intake{r: r}
	if _, err := io.WriteString(w, "a-key-of-the-box\n\n100 200\n"+strings.Repeat("a", 50)); err != nil {
		t.Fatal(err)
	}
	if ready, _, _ := r.Now(); ready {
		t.Error("ready with a half")
	}
	b, _ := r.Held()
	piece := strings.Repeat("b", 1<<20)
	for range 20 {
		_, _ = io.WriteString(w, piece)
	}
	if h, start := r.Held(); len(h) > keep || start+int64(len(h)) != 150+20<<20 && start+int64(len(h)) != 150+(20<<20) {
		t.Errorf("%d bytes from %d", len(h), start)
	}
	if ready, _, _ := r.Now(); !ready || string(b) != strings.Repeat("a", 50) {
		t.Errorf("what was read of it changed: %.20q", b)
	}
	for _, bad := range []string{"\nx 5\n", "\n5\n", "\n9 3\n", "\n-1 3\n", strings.Repeat("k", maxHeader+1)} {
		if _, err := io.WriteString(&intake{r: &Reader{grew: make(chan struct{})}}, bad); err == nil {
			t.Errorf("%.20q is taken", bad)
		}
	}
}

func TestThoseWhoOnlyWatchLeaveAPlace(t *testing.T) {
	t.Parallel()
	m := &Manager{Log: t.Logf, Linger: time.Hour, Source: func(slot string) (Source, string) { return still{"x\n"}, slot[:1] }}
	watch := func(slot, login string, steers, ok bool) func() {
		t.Helper()
		_, leave, err := m.Watch(slot, "s", Watcher{Login: login, Steers: steers})
		if (err == nil) != ok || err != nil && !errors.Is(err, ErrBusy) {
			t.Fatalf("%s on %s: %v", login, slot, err)
		}
		return leave
	}
	watch("a1", "bob", false, true)
	watch("a1", "bob", false, true) // the same reader twice is one
	two := watch("a2", "bob", false, true)
	watch("a3", "bob", false, false)
	watch("b1", "bob", false, true) // another host
	watch("a3", "cat", false, true)
	watch("a4", "cat", false, false) // the last one is kept
	watch("a2", "cat", false, true)
	op := watch("a4", "ada", true, true)
	watch("a4", "dan", false, false) // and not to be had by joining
	op()
	two()
	watch("a3", "bob", false, true)
	watch("a2", "bob", false, false)
}
