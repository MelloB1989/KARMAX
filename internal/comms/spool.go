package comms

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"go.uber.org/zap"
)

// spooled is one outcome the ledger would not take, as kept in a file.
type spooled struct {
	Key    string
	Record SendRecord
	TTL    time.Duration
	Clear  bool
}

const spoolPrefix = "unsettled-sends-"

// SetSpool names the directory where outcomes the ledger would not take are
// kept, and takes over those earlier runs left there; the next sweep writes
// them down. Without it a restart finds such a send still at the provider and
// tells the operator its outcome is unknown, even when it was known.
func (m *Manager) SetSpool(dir string) {
	if m == nil || m.store == nil || !SendOnce() {
		return
	}
	m.unsettledMu.Lock()
	defer m.unsettledMu.Unlock()
	m.spool = filepath.Join(dir, spoolPrefix+newID()+".json")
	// A file cut short holds nothing that can be read, but people's words.
	parts, _ := filepath.Glob(filepath.Join(dir, spoolPrefix+"*.part"))
	for _, part := range parts {
		if err := os.Remove(part); err != nil {
			m.log.Warn("could not remove a half-written file of send outcomes", zap.Error(err))
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		m.log.Warn("could not look for send outcomes an earlier run kept", zap.Error(err))
		return
	}
	if m.unsettled == nil {
		m.unsettled = map[string]unsettled{}
	}
	var read []string
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), spoolPrefix) || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		path := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(path)
		var kept []spooled
		if err == nil {
			err = json.Unmarshal(raw, &kept)
		}
		if err != nil {
			m.log.Warn("could not read send outcomes an earlier run kept", zap.String("file", path), zap.Error(err))
			continue
		}
		for _, k := range kept {
			if _, have := m.unsettled[k.Key]; !have && time.Since(k.Record.At) < unsettledKept {
				m.unsettled[k.Key] = unsettled{record: k.Record, ttl: k.TTL, clear: k.Clear}
			}
		}
		read = append(read, path)
	}
	if !m.spoolUnsettled() {
		return // the earlier files stay
	}
	for _, path := range read {
		_ = os.Remove(path)
	}
}

// spoolUnsettled writes what is kept in memory to this run's file, or removes
// the file when nothing is; unsettledMu is held.
func (m *Manager) spoolUnsettled() bool {
	if m.spool == "" {
		return true
	}
	if len(m.unsettled) == 0 {
		_ = os.Remove(m.spool)
		return true
	}
	kept := make([]spooled, 0, len(m.unsettled))
	for key, u := range m.unsettled {
		kept = append(kept, spooled{Key: key, Record: u.record, TTL: u.ttl, Clear: u.clear})
	}
	raw, _ := json.Marshal(kept)
	part := m.spool + ".part"
	err := os.WriteFile(part, raw, 0o600)
	if err == nil {
		err = os.Rename(part, m.spool)
	}
	if err != nil {
		m.log.Warn("could not keep a send's outcome in a file either; a restart finds it as unknown", zap.Error(err))
	}
	return err == nil
}
