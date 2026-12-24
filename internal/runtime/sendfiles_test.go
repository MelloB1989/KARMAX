package runtime

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/policy"
	"github.com/MelloB1989/karmax/internal/store"
)

// A file a task names is checked too, and a refused one is not tried forever.
func TestATasksFileIsCheckedAndARefusalIsSaidOnce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	rt, wa := criticalRuntime(t, policy.Default())
	for i, name := range []string{"report.pdf", ".env"} {
		path := filepath.Join(home, name)
		if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		d := store.Delivery{Key: "task:none:" + strconv.Itoa(i), ChannelID: "wa", Target: "15550100001",
			Content: "[file]", FilePath: path}
		before := len(wa.all())
		for range 2 {
			if err := rt.deliverOwed(d); err != nil {
				t.Errorf("%s stays owed: %v", name, err)
			}
		}
		said := wa.all()[before:]
		if name == ".env" && (len(said) != 1 || !strings.Contains(said[0], ".env") || !strings.Contains(said[0], "send it themselves")) {
			t.Errorf("the chat was told %q", said)
		}
		if name != ".env" && len(said) != 0 {
			t.Errorf("a report was refused: %q", said)
		}
	}
}

func TestTheConfiguredPlacesAreNeverSent(t *testing.T) {
	t.Setenv("KARMAX_DB_URL", "")
	cfg := &config.KarmaxConfig{}
	cfg.Karmax.DataDir, cfg.Karmax.NeverSend = "/srv/k", []string{"/srv/private"}
	cfg.Database.URL = "sqlite:///srv/db/k.db?_x=1"
	cfg.CallArchive.Logs.Karmax = []string{"/var/log/k.log"}
	r := sendRules(cfg)
	if r.DataDir != "/srv/k" || len(r.Never) != 1 || len(r.Own) != 5 || r.Own[1] != "/srv/db/k.db" {
		t.Errorf("%+v", r)
	}
	cfg.Database.URL = "postgres://u:p@192.0.2.1/k"
	if r := sendRules(cfg); len(r.Own) != 1 {
		t.Errorf("a database that is no file: %v", r.Own)
	}
}
