package builtin

import (
	"encoding/json"
	"strings"
	"time"
)

// WatchStore keeps the watched-chat list; *store.Store satisfies it.
type WatchStore interface {
	KVGet(group, key string) (string, bool, error)
	KVSet(group, key, value string, ttl time.Duration) error
}

// The watched list outlives the webhook's chat list: a hook scoped to every unlocked chat has none.
const (
	watchGroup = "whatsapp-watch"
	watchKey   = "chats"
)

// scopeAllUnlocked is wacli's scope for a hook that delivers every unlocked chat.
const scopeAllUnlocked = "all_unlocked"

func loadWatch(s WatchStore) []string {
	if s == nil {
		return nil
	}
	raw, ok, err := s.KVGet(watchGroup, watchKey)
	if err != nil || !ok {
		return nil
	}
	var chats []string
	if json.Unmarshal([]byte(raw), &chats) != nil {
		return nil
	}
	return chats
}

func saveWatch(s WatchStore, chats []string) error {
	if s == nil {
		return nil
	}
	raw, err := json.Marshal(dedupeChats(chats))
	if err != nil {
		return err
	}
	return s.KVSet(watchGroup, watchKey, string(raw), 0)
}

func dedupeChats(chats []string) []string {
	seen := map[string]bool{}
	out := []string{}
	for _, c := range chats {
		c = strings.TrimSpace(c)
		k := normalizeMonitorID(c)
		if c == "" || seen[k] {
			continue
		}
		seen[k] = true
		out = append(out, c)
	}
	return out
}

// watchedChats is what whatsapp.monitored reports: selected hooks' chats and the watched list, minus the operator's.
func watchedChats(hookChats, watch []string, operator map[string]bool) []string {
	out := []string{}
	for _, c := range dedupeChats(append(append([]string{}, hookChats...), watch...)) {
		if !operator[NormalizeChatID(c)] {
			out = append(out, c)
		}
	}
	return out
}
