package fleetctl

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/hosts"
)

func TestTheOperatorTokenComesFromTheEnvironmentOrAPrivateFile(t *testing.T) {
	for _, c := range []struct {
		name    string
		env     string
		file    string // "" for no file
		mode    os.FileMode
		want    string
		wantErr string
	}{
		{"none", "", "", 0, "", ""},
		{"env", "op-env", "", 0, "op-env", ""},
		{"env wins over the file", "op-env", "op-file\n", 0o600, "op-env", ""},
		{"file 0600", "", "op-file\n", 0o600, "op-file", ""},
		{"file 0400", "", "op-file", 0o400, "op-file", ""},
		{"file 0644 refused", "", "op-file", 0o644, "", "chmod 600"},
		{"file 0640 refused", "", "op-file", 0o640, "", "chmod 600"},
		{"set empty: not the file (a lead's desk)", "-", "op-file\n", 0o600, "", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv(hosts.OperatorTokenEnv, "") // put back when the test ends
			switch c.env {
			case "":
				os.Unsetenv(hosts.OperatorTokenEnv)
			case "-":
			default:
				t.Setenv(hosts.OperatorTokenEnv, c.env)
			}
			if c.file != "" {
				p := hosts.OperatorTokenFile()
				if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte(c.file), c.mode); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(p, c.mode); err != nil { // past the umask
					t.Fatal(err)
				}
			}
			got, err := hosts.OperatorToken()
			if c.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), c.wantErr) {
					t.Fatalf("err = %v, want %q", err, c.wantErr)
				}
				if strings.Contains(err.Error(), "op-file") {
					t.Fatalf("the error carries the token: %v", err)
				}
				return
			}
			if err != nil || got != c.want {
				t.Fatalf("token = %q, %v; want %q", got, err, c.want)
			}
		})
	}
}

// approve, deny and the TUI's decide send the operator's token, when there is one, and only for those calls.
func TestDecisionsSendTheOperatorToken(t *testing.T) {
	var mu sync.Mutex
	auth := map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auth[r.Method+" "+r.URL.Path] = r.Header.Get("Authorization")
		mu.Unlock()
		if r.Method == "GET" {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"id": 7, "state": "approved"})
	}))
	defer srv.Close()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("FLEETD_URL", srv.URL)
	t.Setenv("FLEET_TOKEN", "the-full-token")
	t.Setenv("FLEET_AGENT_KEY", "")
	t.Setenv("FLEET_SANDBOX_KEY", "")
	for _, c := range []struct {
		name, op, want string
	}{
		{"with the operator's token", "the-operator-token", "Bearer the-operator-token"},
		{"without it", "", "Bearer the-full-token"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv(hosts.OperatorTokenEnv, c.op)
			clear(auth)
			if err := decideCmd("approve", []string{"7"}); err != nil {
				t.Fatal(err)
			}
			if err := decideCmd("deny", []string{"8", "--reason", "no"}); err != nil {
				t.Fatal(err)
			}
			cl, err := newClient()
			if err != nil {
				t.Fatal(err)
			}
			a := &hosts.API{C: cl}
			if err := a.Decide(context.Background(), 9, true, ""); err != nil {
				t.Fatal(err)
			}
			if _, err := a.ProjectApprovals(context.Background(), ""); err != nil {
				t.Fatal(err)
			}
			for _, p := range []string{"POST /v1/approvals/7/approve", "POST /v1/approvals/8/deny", "POST /v1/approvals/9/approve"} {
				if auth[p] != c.want {
					t.Errorf("%s: Authorization = %q, want %q", p, auth[p], c.want)
				}
			}
			if got := auth["GET /v1/approvals"]; got != "Bearer the-full-token" {
				t.Errorf("a read took %q, want the fleet token", got)
			}
		})
	}
}
