package memory

import (
	"context"
	"errors"
	"os"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// FindRead is one question read with KARMAX_MEMORY_FIND off and on, for
// measuring what the switch adds. Nothing is written to memory.
type FindRead struct {
	Question string     `json:"question"`
	Off      FindResult `json:"off"`
	On       FindResult `json:"on"`
	// Added are the notes on added, in the order they came.
	Added []FindShown `json:"added"`
}

// FindResult is what one read showed.
type FindResult struct {
	Shown  []FindShown `json:"shown"`
	Tokens int         `json:"tokens"`
	Millis float64     `json:"ms"`
	Error  string      `json:"error,omitempty"`
}

// FindShown is one result as it was shown.
type FindShown struct {
	ID   string `json:"id"`
	Day  string `json:"day,omitempty"`
	Text string `json:"text"`
}

// FindMeasure reads each question twice through the one Reader, as who, with
// the switch off and on, against db (a copy of a store's database: the index
// is built in it) and the GitLoom namespace of cfg, which is only read.
// scopes is the rule of who may read what, as KARMAX_MEMORY_SCOPES gives it.
// The index is filled first, from the store, before any question.
func FindMeasure(ctx context.Context, db *store.Store, cfg GitLoomConfig, scopes Scoping, who Asker, questions []string, topK int, log *zap.Logger) ([]FindRead, error) {
	if log == nil {
		log = zap.NewNop()
	}
	// The managers' own files go in a directory of their own, removed after.
	dir, err := os.MkdirTemp("", "karmax-find-measure-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	build := func(on bool) (*Manager, error) {
		was, had := os.LookupEnv("KARMAX_MEMORY_FIND")
		if on {
			_ = os.Setenv("KARMAX_MEMORY_FIND", "1")
		} else {
			_ = os.Unsetenv("KARMAX_MEMORY_FIND")
		}
		defer func() {
			if had {
				_ = os.Setenv("KARMAX_MEMORY_FIND", was)
			} else {
				_ = os.Unsetenv("KARMAX_MEMORY_FIND")
			}
		}()
		m := NewManager("measure", cfg.Namespace, dir, db, log)
		m.UseGitLoom(cfg)
		m.scopes = scopes
		if on {
			if m.find == nil {
				m.Stop()
				return nil, errors.New("memory: find: the index cannot start without GitLoom and a database")
			}
			if err := m.find.fillNow(ctx, m.remote); err != nil {
				m.Stop()
				return nil, err
			}
		}
		return m, nil
	}
	off, err := build(false)
	if err != nil {
		return nil, err
	}
	defer off.Stop()
	on, err := build(true)
	if err != nil {
		return nil, err
	}
	defer on.Stop()

	read := func(m *Manager, q string) FindResult {
		start := time.Now()
		got, err := m.As(who).Search(ctx, Query{Text: q, TopK: topK})
		r := FindResult{Millis: float64(time.Since(start).Microseconds()) / 1000}
		if err != nil {
			r.Error = err.Error()
		}
		for _, x := range got {
			s := FindShown{ID: x.Entry.ID, Text: x.Entry.Content}
			if at := firstTime(x.Entry.OccurredAt, x.Entry.CreatedAt); !at.IsZero() {
				s.Day = at.In(OperatorLocation()).Format("2006-01-02 15:04")
			}
			r.Shown = append(r.Shown, s)
			r.Tokens += (len(x.Entry.Content) + tokenChars - 1) / tokenChars
		}
		return r
	}
	var out []FindRead
	for _, q := range questions {
		if err := ctx.Err(); err != nil {
			return out, err
		}
		x := FindRead{Question: q, Off: read(off, q), On: read(on, q)}
		if n := len(x.Off.Shown); len(x.On.Shown) > n {
			x.Added = x.On.Shown[n:]
		}
		out = append(out, x)
	}
	return out, nil
}

// fillNow loads the index and syncs it with the store at once, as the
// background does on its first pass.
func (f *finder) fillNow(ctx context.Context, g *gitloomBackend) error {
	if err := f.load(); err != nil {
		return err
	}
	return f.sync(ctx, g)
}
