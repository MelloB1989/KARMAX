package workfold

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/howto"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/pkg/loopkit"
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

func (j howtoJudge) Lasts(context.Context, work.Item, []work.EventLine, string) (Verdict, error) {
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

func TestTheLiveJudgeReadsAHowtoOnlyWithTheSwitchOn(t *testing.T) {
	form := `{"name":"Deploy Kestrel","when":"a change is ready","steps":["Run make deploy"],"examples":["ship kestrel","put the build live","release the new version"]}`
	for name, c := range map[string]struct {
		on, kind, form string
		want           bool
	}{
		"on":                 {"1", string(howto.Procedure), form, true},
		"off":                {"", string(howto.Procedure), form, false},
		"no procedure":       {"1", string(howto.Story), form, false},
		"an unreadable form": {"1", string(howto.Procedure), "no idea", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("KARMAX_MEMORY_SKILLS", c.on)
			decided := 0
			decide := func(_ context.Context, _ any, qs loopkit.Questions) (*loopkit.Decision, error) {
				decided++
				out := map[string]loopkit.Answer{}
				for id := range qs {
					out[id] = loopkit.Answer{Choice: c.kind}
					if id == "lasts" {
						out[id] = loopkit.Answer{Choice: lasts}
					}
				}
				return &loopkit.Decision{Answers: out}, nil
			}
			ask := func(_ context.Context, p string) (string, error) {
				if strings.Contains(p, "finished. Write the one thing") {
					return "Kestrel is deployed with make.", nil
				}
				return c.form, nil
			}
			v, err := NewJudge(ask, decide).Lasts(context.Background(), work.Item{Title: "ship kestrel"}, nil, "")
			if err != nil || !v.Lasts || v.Fact != "Kestrel is deployed with make." {
				t.Fatalf("the fact was lost: %+v %v", v, err)
			}
			if (v.Howto != nil) != c.want {
				t.Errorf("how-to %+v, want one: %v", v.Howto, c.want)
			}
			if c.on == "" && decided != 1 {
				t.Errorf("%d decisions while off, want 1", decided)
			}
		})
	}
}
