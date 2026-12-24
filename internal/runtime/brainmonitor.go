package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/whatsapp"
	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// brainMonitorSender is the minimal harness surface the health check needs —
// a plain ping-and-reply, not the whole Supervisor — so a test can fake it
// without a real CLI process. *harness.Supervisor satisfies this directly.
type brainMonitorSender interface {
	Send(ctx context.Context, key, kind, text string) (harness.Turn, error)
}

// brainMonitorKey and brainMonitorKind name the session the health check
// rides. The kind is deliberately the cheapest background tier — see the
// tier table in docs/CLAUDE-ONLY-ORCHESTRATOR.md — never an operator-
// priority kind ("chat"/"agent"/"task"), which would spend a share of the
// account's own quota on a call nobody asked for.
const (
	brainMonitorKey  = "brain-monitor"
	brainMonitorKind = "classify"
)

const brainMonitorPrompt = "Reply with the single word OK."

// An outage is this many failed turns in a row, the first at least brainDownSpan ago.
const (
	brainDownAfter = 3
	brainDownSpan  = time.Minute
)

// brainOutageStore keeps an outage across restarts: the attention health row,
// written directly so the attention engine never pages it a second time.
type brainOutageStore interface {
	AttentionHealthDown() ([]store.AttentionHealth, error)
	PutAttentionHealth(store.AttentionHealth) error
	DeleteAttentionHealth(component string) error
}

// brainWatchItem marks the health row as this watch's, so the attention sweep leaves it alone.
const brainWatchItem = "brain-watch"

// brainWatch decides from every harness turn — real traffic and the monitor's
// ping — whether the brain is out, and tells the operator once per outage and
// once when it is back, each confirmed by WhatsApp's message id.
type brainWatch struct {
	mu     sync.Mutex
	now    func() time.Time
	loaded bool
	streak int
	first  time.Time
	reason string
	down   bool
	since  time.Time
	told   bool // the down alert was confirmed sent
	owedUp bool // a recovery message is owed
	upFor  time.Duration

	sendMu sync.Mutex
	// send delivers to the operator's WhatsApp and returns the sent message's id.
	send  func(ctx context.Context, text string) (string, error)
	store brainOutageStore
	app   func(kind, title, body string)
	log   *zap.Logger
	// kick runs flush after a change; tests run it inline.
	kick func()
	// covered reports that an agent has told the operator of the outage itself,
	// with what waits for it; quiet that this one was left to it.
	covered func() bool
	quiet   bool
	// onBack hears of the first turn that works after one that failed.
	onBack func()
}

func newBrainWatch(st brainOutageStore, send func(context.Context, string) (string, error), app func(kind, title, body string), log *zap.Logger) *brainWatch {
	if log == nil {
		log = zap.NewNop()
	}
	w := &brainWatch{now: time.Now, store: st, send: send, app: app, log: log}
	w.kick = func() {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
			defer cancel()
			w.flush(ctx)
		}()
	}
	return w
}

// onTurn is the supervisor's OnTurn: every turn but the monitor's own ping, which probe observes.
func (w *brainWatch) onTurn(key, kind string, err error) {
	if w == nil || key == brainMonitorKey {
		return
	}
	w.observe(err)
}

// probe pings the harness on the cheapest kind, for when nothing else is talking to it.
func (w *brainWatch) probe(ctx context.Context, h brainMonitorSender) {
	turn, err := h.Send(circle.Own(ctx, circle.ByUpkeep), brainMonitorKey, brainMonitorKind, brainMonitorPrompt)
	if err == nil && strings.TrimSpace(turn.Text) == "" {
		err = errors.New("the harness returned an empty reply")
	}
	w.observe(err)
}

// counts says whether a turn's ending says anything about the brain: a busy
// session, a turn never written or a caller that left are not failures.
func brainCounts(err error) bool {
	return !(errors.Is(err, harness.ErrSessionBusy) || errors.Is(err, harness.ErrTurnNotSent) || errors.Is(err, context.Canceled))
}

func brainReason(err error) string {
	var open harness.ErrBreakerOpen
	if errors.As(err, &open) {
		return "Claude Code is refusing turns (" + open.Reason + ")"
	}
	return clip(strings.Join(strings.Fields(err.Error()), " "), 240)
}

func (w *brainWatch) observe(err error) {
	if w == nil || !brainCounts(err) {
		return
	}
	w.mu.Lock()
	w.load()
	now := w.now()
	changed := false
	if err == nil {
		if w.streak > 0 && w.onBack != nil {
			go w.onBack()
		}
		w.streak = 0
		if w.down {
			w.down, w.owedUp, w.upFor = false, w.told && !w.quiet && !w.isCovered(), now.Sub(w.since)
			w.told, w.quiet = false, false
			changed = true
			if e := w.store.DeleteAttentionHealth(brainComponent); e != nil {
				w.log.Warn("brain watch: could not record the brain back up", zap.Error(e))
			}
		}
	} else {
		if w.streak == 0 {
			w.first = now
		}
		w.streak++
		w.reason = brainReason(err)
		if !w.down && w.streak >= brainDownAfter && now.Sub(w.first) >= brainDownSpan {
			w.down, w.since, w.told, w.owedUp = true, w.first, false, false
			changed = true
			if e := w.store.PutAttentionHealth(store.AttentionHealth{Component: brainComponent,
				DownSince: w.since, Text: w.reason, ItemID: brainWatchItem}); e != nil {
				w.log.Warn("brain watch: could not record the brain down", zap.Error(e))
			}
		}
	}
	w.mu.Unlock()
	if changed {
		w.kick()
	}
}

func (w *brainWatch) isCovered() bool { return w.covered != nil && w.covered() }

// load picks up an outage recorded before a restart, once.
func (w *brainWatch) load() {
	if w.loaded {
		return
	}
	w.loaded = true
	rows, err := w.store.AttentionHealthDown()
	if err != nil {
		return
	}
	for _, r := range rows {
		if r.Component == brainComponent {
			w.down, w.since, w.reason, w.told = true, r.DownSince, r.Text, r.Paged
			w.streak, w.first = brainDownAfter, r.DownSince
		}
	}
}

// flush sends what is owed: the down alert until it is confirmed, then the
// recovery if the alert went out. Called on every change and every monitor tick.
func (w *brainWatch) flush(ctx context.Context) {
	if w == nil {
		return
	}
	w.sendMu.Lock()
	defer w.sendMu.Unlock()

	w.mu.Lock()
	w.load()
	down, told, since, reason := w.down, w.told, w.since, w.reason
	owedUp, upFor := w.owedUp, w.upFor
	w.mu.Unlock()

	if down && !told && w.isCovered() {
		w.mu.Lock()
		if w.down && w.since.Equal(since) {
			w.told, w.quiet = true, true
			if e := w.store.PutAttentionHealth(store.AttentionHealth{Component: brainComponent,
				DownSince: since, Text: reason, Paged: true, ItemID: brainWatchItem}); e != nil {
				w.log.Warn("brain watch: could not record that the outage is told", zap.Error(e))
			}
		}
		w.mu.Unlock()
		return
	}
	switch {
	case down && !told:
		text := fmt.Sprintf("⚠️ KARMAX's brain (Claude Code) has been failing since %s: %s. "+
			"Messages to me may go unanswered until it is back; I will tell you when it is.", since.Format("15:04"), reason)
		id, err := w.send(ctx, text)
		if err != nil {
			w.log.Warn("brain watch: the down alert did not go out; trying again on the next tick", zap.Error(err))
			return
		}
		w.mu.Lock()
		switch {
		case w.down && w.since.Equal(since):
			w.told = true
			if e := w.store.PutAttentionHealth(store.AttentionHealth{Component: brainComponent,
				DownSince: since, Text: reason, Paged: true, ItemID: brainWatchItem}); e != nil {
				w.log.Warn("brain watch: could not record the alert sent", zap.Error(e))
			}
		case !w.down:
			w.owedUp = true // it came back while the alert was going out
		}
		w.mu.Unlock()
		w.log.Warn("brain watch: told the operator the brain is down", zap.String("reason", reason), zap.String("message_id", id))
		if w.app != nil {
			w.app("alert", "⚠️ KARMAX brain is down", text)
		}
	case !down && owedUp:
		text := fmt.Sprintf("✅ KARMAX's brain (Claude Code) is answering again, after %s down.", roundDown(upFor))
		id, err := w.send(ctx, text)
		if err != nil {
			w.log.Warn("brain watch: the recovery message did not go out; trying again on the next tick", zap.Error(err))
			return
		}
		w.mu.Lock()
		if !w.down {
			w.owedUp = false
		}
		w.mu.Unlock()
		w.log.Info("brain watch: told the operator the brain is back", zap.String("message_id", id))
		if w.app != nil {
			w.app("update", "✅ KARMAX brain recovered", text)
		}
	}
}

func roundDown(d time.Duration) string {
	if d < time.Minute {
		return "under a minute"
	}
	return d.Round(time.Minute).String()
}

// sentMessageID is the id in wacli's answer to a send; no id means it was not confirmed.
func sentMessageID(answer []byte) (string, error) {
	var a struct {
		OK      *bool  `json:"ok"`
		Error   string `json:"error"`
		Message struct {
			ID string `json:"id"`
		} `json:"message"`
	}
	if err := json.Unmarshal(answer, &a); err != nil {
		return "", fmt.Errorf("wacli gave no answer to the send: %w", err)
	}
	if a.OK != nil && !*a.OK {
		return "", fmt.Errorf("wacli refused the send: %s", a.Error)
	}
	if strings.TrimSpace(a.Message.ID) == "" {
		return "", errors.New("wacli did not confirm the send with a message id")
	}
	return a.Message.ID, nil
}

// operatorWhatsAppConfirmed sends to the operator's own chat and returns the
// sent message's id; a send wacli does not confirm is an error.
func operatorWhatsAppConfirmed(ch *whatsapp.WhatsAppChannel, target string) func(context.Context, string) (string, error) {
	return func(ctx context.Context, text string) (string, error) {
		if ch == nil || strings.TrimSpace(target) == "" {
			return "", errors.New("there is no WhatsApp chat to the operator")
		}
		var answer []byte
		err := comms.Guarded(ctx, comms.Outgoing{Service: "whatsapp", Account: ch.ID(), Target: target, Text: text,
			Producer: comms.ProducerNotice}, func(ctx context.Context) (err error) {
			answer, err = ch.SendReplying(ctx, target, text, "")
			return err
		})
		if err != nil {
			return "", err
		}
		return sentMessageID(answer)
	}
}
