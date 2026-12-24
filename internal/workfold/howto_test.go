package workfold

import (
	"context"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/work"
)

type howtoMem struct {
	*fakeMem
	howtos []memory.Howto
	from   []memory.Source
}

func (m *howtoMem) SaveHowto(_ context.Context, h memory.Howto, e memory.MemoryEntry) (memory.Saved, error) {
	m.howtos, m.from = append(m.howtos, h), append(m.from, e.Source)
	return memory.Saved{State: memory.SaveQueued}, nil
}

type howtoJudge struct{ step string }

func (j howtoJudge) Lasts(context.Context, work.Item, []work.EventLine) (Verdict, error) {
	return Verdict{Howto: &memory.Howto{Name: "Deploy Kestrel", When: "a change is ready", Steps: []string{j.step},
		Examples: []string{"ship kestrel", "put the build live", "release the new version"}}}, nil
}

func TestAFinishedItemMayTeachOneHowto(t *testing.T) {
	for name, c := range map[string]struct {
		on, step string
		want     int
	}{
		"on":       {"1", "Run make deploy", 1},
		"off":      {"", "Run make deploy", 0},
		"a secret": {"1", "Log in with AKIAIOSFODNN7EXAMPLE", 0},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KARMAX_MEMORY_SKILLS", c.on)
			r := newRig(t)
			mem := &howtoMem{fakeMem: r.mem}
			r.f = New(Config{Now: r.c.Now}, r.e, howtoJudge{c.step}, mem, nil)
			it := r.done("e1", "ship kestrel")
			r.c.Add(11 * time.Minute)
			r.step()
			if len(mem.howtos) != c.want {
				t.Fatalf("%d how-tos, want %d", len(mem.howtos), c.want)
			}
			if c.want == 1 && mem.from[0].Item != it.ID {
				t.Errorf("source %+v", mem.from[0])
			}
			if got := r.status(it.ID); got != work.Folded {
				t.Errorf("status %s, want folded", got)
			}
		})
	}
}
