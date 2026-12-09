package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/internal/chatmemory"
	"go.uber.org/zap"
)

// WhatsApp accounts KARMAX only listens to.
//
// The operator may have more WhatsApp accounts than the one KARMAX speaks
// through. Each of the others is linked to a wacli daemon of its own, and
// named here with that daemon's address:
//
//	KARMAX_WA_LISTEN   name=url[,name=url]   personal=http://127.0.0.1:8766
//
// Such an account is read into memory by a chat-memory loop of its own,
// "wa-memory-<name>", with the settings every chat-memory loop has
// (KARMAX_WA_MEMORY_<NAME>, _SINCE, _BATCHES, _DENY_FILE). That loop is all
// KARMAX builds for it: no channel and no tool is pointed at the account, so
// nothing said on it starts a turn and nothing can be sent from it. Its
// daemon may tell KARMAX that a message arrived, which only makes the loop
// read sooner (listenhook.go). The daemon should refuse to send as well
// (wacli's WACLI_LISTEN_ONLY).

// listenAccount is one account KARMAX reads and never speaks through.
type listenAccount struct {
	// Name is the operator's name for the account: "personal".
	Name string
	// API is the address of the wacli daemon linked to it.
	API string
}

var listenName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,30}$`)

// listenAccounts reads KARMAX_WA_LISTEN. An entry with no usable name or
// address is left out, and so is a second one of the same name or address.
func listenAccounts(getenv func(string) string, log *zap.Logger) []listenAccount {
	var out []listenAccount
	seen := map[string]bool{}
	for _, entry := range strings.Split(getenv("KARMAX_WA_LISTEN"), ",") {
		if entry = strings.TrimSpace(entry); entry == "" {
			continue
		}
		name, api, _ := strings.Cut(entry, "=")
		name, api = strings.ToLower(strings.TrimSpace(name)), strings.TrimRight(strings.TrimSpace(api), "/")
		if !listenName.MatchString(name) || !(strings.HasPrefix(api, "http://") || strings.HasPrefix(api, "https://")) {
			log.Warn("KARMAX_WA_LISTEN: an entry is not name=url and is left out", zap.String("name", name))
			continue
		}
		if seen[name] || seen[api] {
			log.Warn("KARMAX_WA_LISTEN: an account is named twice and read once", zap.String("name", name))
			continue
		}
		seen[name], seen[api] = true, true
		out = append(out, listenAccount{Name: name, API: api})
	}
	return out
}

// memory is the loop that reads the account into memory.
func (a listenAccount) memory() chatMemory {
	return chatMemory{Loop: "wa-memory-" + a.Name, Service: "WhatsApp", Tag: "whatsapp", Every: "20m",
		Description: "Reads the operator's " + a.Name + " WhatsApp account, which KARMAX listens to and never speaks through, and keeps long-term memory in step with its chats: durable facts added under their person or project, outdated ones corrected, finished ones retired."}
}

// listenSource reads a listen-only account, leaving out the conversations
// the account KARMAX speaks through is in as well.
//
// Those are read by that account's own loop, and from this side they would be
// read wrongly as well as twice: what KARMAX said there arrives here as
// someone else's words. They are a group both accounts are in, and the chat
// between the two accounts.
type listenSource struct {
	chatmemory.Source
	name string
	// spoken lists the chats of the account KARMAX speaks through, and self
	// names that account.
	spoken func(ctx context.Context) ([]chatmemory.Chat, error)
	self   func(ctx context.Context) ([]string, error)
	// arrived is when the account's daemon last received history from the
	// phone; the zero time when it never has.
	arrived func(ctx context.Context) (time.Time, error)
	now     func() time.Time
	log     *zap.Logger
	// hook, when set, is the webhook the account's daemon is asked to post to.
	hook *listenHook
}

// listenSettle is how long an account's history must have stopped arriving
// before it is read. A newly linked account receives its past in pieces, the
// newest first, and a chat's cursor only moves forward: read while the pieces
// are still coming, a chat would be passed before its older messages exist.
const listenSettle = 15 * time.Minute

// Chats lists the account's own conversations. An account whose daemon is not
// running has none: it is not linked yet, or was stopped, and neither is a
// failure of the loop.
func (l *listenSource) Chats(ctx context.Context) ([]chatmemory.Chat, error) {
	chats, err := l.Source.Chats(ctx)
	if errors.Is(err, syscall.ECONNREFUSED) {
		l.log.Info("a listen-only account's daemon is not running; nothing is read from it", zap.String("account", l.name))
		return nil, nil
	}
	if err == nil && l.hook != nil {
		// The daemon is up: have it say when a message arrives. Not being
		// able to only leaves the loop to its ticks.
		if herr := l.hook.ensure(ctx); herr != nil {
			l.log.Warn("a listen-only account's daemon could not be asked to say when a message arrives",
				zap.String("account", l.name), zap.Error(herr))
		}
	}
	if err != nil || len(chats) == 0 {
		return nil, err
	}
	if l.arrived != nil {
		at, err := l.arrived(ctx)
		if err != nil {
			return nil, err
		}
		if since := l.now().Sub(at); !at.IsZero() && since < listenSettle {
			l.log.Info("a listen-only account's history is still arriving; it is read once that has stopped",
				zap.String("account", l.name), zap.Duration("last_piece_ago", since.Round(time.Second)))
			return nil, nil
		}
	}
	// Without knowing what the other account reads, nothing is read: the
	// next tick asks again.
	shared, err := l.spoken(ctx)
	if err != nil {
		return nil, err
	}
	self, err := l.self(ctx)
	if err != nil {
		return nil, err
	}
	covered := map[string]time.Time{}
	for _, c := range shared {
		if c.IsGroup {
			covered[c.ID] = c.LastMessageAt
		}
	}
	own := map[string]bool{}
	for _, id := range self {
		own[bareID(id)] = true
	}
	out := chats[:0:0]
	for _, c := range chats {
		if at, shared := covered[c.ID]; (shared && !at.Before(c.LastMessageAt.Add(-listenBehind))) || (!c.IsGroup && own[bareID(c.ID)]) {
			continue
		}
		out = append(out, c)
	}
	return out, nil
}

// listenBehind is how far the spoken account's copy of a shared group may
// trail this account's and still be the one that is read. A group the spoken
// account has stopped receiving is read here instead.
const listenBehind = time.Hour

// historyArrivedAt asks a wacli daemon when it last received history.
func historyArrivedAt(ctx context.Context, base string) (time.Time, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(base, "/")+"/status", nil)
	if err != nil {
		return time.Time{}, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return time.Time{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return time.Time{}, fmt.Errorf("bridge status: %s", resp.Status)
	}
	var st struct {
		LastHistorySync *time.Time `json:"last_history_sync"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&st); err != nil || st.LastHistorySync == nil {
		return time.Time{}, err
	}
	return *st.LastHistorySync, nil
}

// bareID is an id without its device or server.
func bareID(id string) string {
	user, _, _ := strings.Cut(id, "@")
	user, _, _ = strings.Cut(user, ":")
	return user
}

// startListenAccounts starts one memory loop per listen-only account and
// returns how many are on. tune sets who the operator is, as for the account
// KARMAX speaks through; nothing on these accounts was sent by KARMAX.
//
// hooks, when it names KARMAX's own webhook address and how a loop is run,
// also gives each account a webhook for its daemon to post to; they are
// returned for the caller to mount.
func startListenAccounts(d chatMemoryDeps, spoken chatmemory.Source, spokenAPI string, tune func(*chatmemory.Config), hooks listenHooks) (int, []*listenHook) {
	on := 0
	var mounted []*listenHook
	for _, a := range listenAccounts(d.Getenv, d.Log) {
		src := &listenSource{Source: chatmemory.NewWacli(a.API), name: a.Name, spoken: spoken.Chats, log: d.Log, now: time.Now,
			self:    func(ctx context.Context) ([]string, error) { return linkedAccount(ctx, spokenAPI) },
			arrived: func(ctx context.Context) (time.Time, error) { return historyArrivedAt(ctx, a.API) }}
		if !a.memory().start(d, src, tune, nil) {
			continue
		}
		d.Log.Info("a WhatsApp account is listened to and never spoken through", zap.String("account", a.Name), zap.String("loop", a.memory().Loop))
		on++
		if hooks.Base == "" || hooks.Run == nil || d.Store == nil {
			continue
		}
		secret, err := listenSecret(d.Store.KVGet, d.Store.KVSet, a.Name)
		if err != nil {
			d.Log.Warn("a listen-only account gets no webhook: its secret could not be kept", zap.String("account", a.Name), zap.Error(err))
			continue
		}
		loop := a.memory().Loop
		src.hook = newListenHook(a, hooks.Base, secret, func() { hooks.Run(loop) }, d.Log)
		mounted = append(mounted, src.hook)
	}
	return on, mounted
}

// listenHooks is what a listen-only account's webhook is built from: Base is
// KARMAX's own webhook address as a daemon on this machine reaches it, and
// Run runs a loop by name. The zero value builds none.
type listenHooks struct {
	Base string
	Run  func(loop string)
}
