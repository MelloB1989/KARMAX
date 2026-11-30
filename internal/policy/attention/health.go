package attention

import (
	"fmt"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Health chatter.
//
// A component that goes down and comes back used to page twice, every time:
// nine "brain down" / "brain recovered" pages in a week, most for outages
// over before anyone could act. Now a component that goes down pages once,
// only if it is still down after the policy's grace period; its recovery
// pages only if the outage did, and is otherwise a digest line.

// Health reports a component's state as just observed. Report every
// reading, not only changes: the record of an outage is kept in the store
// and outlives a restart, and the first reading after one is what reconciles
// it — a component found up closes an outage that ended while the daemon was
// away, and one recorded down by an earlier process is not paged about until
// it is seen down again. text says what is wrong (down) or what came back
// (up), in words for the operator.
func (e *Engine) Health(component string, up bool, text string) {
	component = strings.TrimSpace(component)
	if component == "" {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.observed[component] = true
	now := e.now()
	down, err := e.store.AttentionHealthDown()
	if err != nil {
		e.log.Warn("attention: could not read component health", zap.Error(err))
		return
	}
	var cur *store.AttentionHealth
	for i := range down {
		if down[i].Component == component {
			cur = &down[i]
		}
	}
	if !up {
		if cur == nil {
			if err := e.store.PutAttentionHealth(store.AttentionHealth{Component: component, DownSince: now, Text: text}); err != nil {
				e.log.Warn("attention: could not record a component down", zap.Error(err))
			}
		}
		return
	}
	if cur == nil {
		return // never known to be down: nothing to say
	}
	if err := e.store.DeleteAttentionHealth(component); err != nil {
		e.log.Warn("attention: could not record a component up", zap.Error(err))
	}
	thread := "health:" + component
	// Whatever is still waiting about the outage is over.
	e.Resolve(thread)
	it := Item{
		ID:     fmt.Sprintf("health:%s:%d:up", component, cur.DownSince.Unix()),
		Source: "health", Type: "recovered", Subjects: map[string]string{"component": component},
		Thread: thread, At: now,
		Title: fmt.Sprintf("%s was down %s and is back", component, roundDuration(now.Sub(cur.DownSince))),
		Body:  text,
	}
	if cur.Paged {
		// The operator was told it went down: they are told it is back, as
		// urgently as they were told it went.
		it.SourceUrgent = true
	} else {
		it.Notable = true // a line in the digest
	}
	if strings.TrimSpace(it.Body) == "" {
		it.Body = it.Title
	}
	if _, err := e.Deliver(it); err != nil {
		e.log.Warn("attention: could not tell the operator a component recovered", zap.Error(err))
	}
}

// sweepHealth pages a component seen down past the grace period, once. A
// page that cannot be sent is held, and the digest retries it.
func (e *Engine) sweepHealth(now time.Time) {
	down, err := e.store.AttentionHealthDown()
	if err != nil {
		return
	}
	for _, h := range down {
		if h.ItemID != "" || !e.observed[h.Component] || now.Sub(h.DownSince) < e.policy.HealthGrace() {
			continue
		}
		it := Item{
			ID:     fmt.Sprintf("health:%s:%d:down", h.Component, h.DownSince.Unix()),
			Source: "health", Type: "down", Subjects: map[string]string{"component": h.Component},
			Thread: "health:" + h.Component, At: now, SourceUrgent: true, NeedsYou: true,
			Title: fmt.Sprintf("%s has been down since %s", h.Component, h.DownSince.In(e.policy.Location()).Format("15:04")),
			Body:  h.Text,
		}
		if strings.TrimSpace(it.Body) == "" {
			it.Body = it.Title
		}
		r, err := e.Deliver(it)
		if err != nil {
			e.log.Warn("attention: could not page a component down; the digest retries it", zap.Error(err))
		}
		h.ItemID, h.Paged = it.ID, r.Page && err == nil
		if err := e.store.PutAttentionHealth(h); err != nil {
			e.log.Warn("attention: could not record a component paged", zap.Error(err))
		}
	}
}

func roundDuration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return d.Round(time.Minute).String()
}
