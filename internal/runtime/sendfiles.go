package runtime

import (
	"strings"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/fsscope"
	"github.com/MelloB1989/karmax/internal/store"
)

// sendRules is what this install's configuration adds to the check every file
// passes before it is sent (internal/fsscope/send.go).
func sendRules(cfg *config.KarmaxConfig) fsscope.SendRules {
	logs := cfg.CallArchive.Logs
	own := append(append(append([]string{}, logs.Karmax...), logs.Phone...), logs.WhatsApp...)
	if db, err := store.ParseDSN(cfg.DatabaseDSN()); err == nil && db.Kind == store.SQLite {
		path, _, _ := strings.Cut(strings.TrimPrefix(db.Conn, "file:"), "?")
		own = append(own, path, path+"-wal", path+"-shm", path+"-journal")
	}
	return fsscope.SendRules{DataDir: cfg.Karmax.DataDir, Own: own,
		Open: []string{cfg.Harness.WorkdirRoot, cfg.CallArchive.Dir}, Never: cfg.Karmax.NeverSend}
}
