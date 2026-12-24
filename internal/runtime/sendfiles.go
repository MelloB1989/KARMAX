package runtime

import (
	"context"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/fsscope"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// sendRules is what this install's configuration adds to the check every file
// passes before it is sent (internal/fsscope/send.go).
func sendRules(cfg *config.KarmaxConfig) fsscope.SendRules {
	logs := cfg.CallArchive.Logs
	own := append(append(append([]string{}, logs.Karmax...), logs.Phone...), logs.WhatsApp...)
	// The database, when it is a file.
	db := cfg.DatabaseDSN()
	for _, scheme := range []string{"sqlite://", "sqlite3://", "file:"} {
		db = strings.TrimPrefix(db, scheme)
	}
	db, _, _ = strings.Cut(db, "?")
	if db != "" && !strings.Contains(db, "://") && !strings.ContainsAny(db, "@= ") {
		own = append(own, db, db+"-wal", db+"-shm", db+"-journal")
	}
	return fsscope.SendRules{DataDir: cfg.Karmax.DataDir, Generated: cfg.Harness.WorkdirRoot,
		Own: own, Never: cfg.Karmax.NeverSend}
}

// startedBy marks a run that somebody other than the operator set off, so that
// what it sends is held to their chat's files and its own.
func (k *loopKit) startedBy(ctx context.Context) context.Context {
	kind, _ := k.trigger.Payload["event_kind"].(string)
	switch {
	case k.trigger.Kind == loopkit.TriggerWebhook || kind == string(gchatMessageKind):
		return fsscope.WithOther(ctx, "", time.Now())
	case k.trigger.Kind != loopkit.TriggerEvent:
		return ctx
	}
	chat, other := agent.StartedByOther(kind, k.trigger.Payload, func(chat string) bool {
		return k.triggerFromOperator() || k.rt.agents == nil || k.rt.isOperatorChat(k.agentID, chat)
	})
	if !other {
		return ctx
	}
	return fsscope.WithOther(ctx, chat, time.Now())
}
