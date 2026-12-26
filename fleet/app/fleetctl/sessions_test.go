package fleetctl

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestSessionsTableSaysWhatEachIsOnAndWhatItWaitsFor(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	l := fleetapi.DeskList{Host: "kali",
		Workspaces: []fleetapi.DeskWorkspace{{ID: "w1", Name: "Billing"}},
		Sessions: []fleetapi.DeskSession{
			{Name: "api", Label: "Billing API", Workspace: "w1", Running: true, Status: fleetapi.StatusWaiting, Command: "claude",
				Dir: "/home/op/code/api", Cwd: "/home/op/code/api", Branch: "fix-rounding", Title: "Fix the rounding of invoice totals",
				Note: &fleetapi.DeskNote{Kind: fleetapi.NoteNeeds, Text: "needs your permission to use Bash", At: now.Add(-12 * time.Minute)}},
			{Name: "web", Running: true, Status: fleetapi.StatusWorking, Command: "claude --model opus", Cwd: "/home/op/code/web",
				Note: &fleetapi.DeskNote{Kind: fleetapi.NoteNeeds, Text: "asked something long ago", At: now.Add(-72 * time.Hour)}},
			{Name: "sh", Running: true, Command: "shell", Dir: "/home/op"},
			{Name: "old", Command: "claude", Dir: "/home/op/code/old"},
		}}
	var b strings.Builder
	printSessions(&b, l, nil, now)
	out := b.String()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 6 || !strings.HasPrefix(lines[0], "SESSION") {
		t.Fatalf("table:\n%s", out)
	}
	for i, want := range [][]string{
		{"api (Billing API)", "Billing", fleetapi.StatusWaiting, "/home/op/code/api @fix-rounding", "Fix the rounding of invoice totals", "needs your permission to use Bash (12m)"},
		{"web", fleetapi.StatusWorking, "/home/op/code/web"},
		{"sh", "shell", "/home/op"},
		{"old", "stopped", "/home/op/code/old"},
	} {
		for _, w := range want {
			if !strings.Contains(lines[i+1], w) {
				t.Errorf("row %d lacks %q:\n%s", i+1, w, lines[i+1])
			}
		}
	}
	if strings.Contains(lines[2], "asked something") {
		t.Errorf("a session in a turn waits on nobody:\n%s", lines[2])
	}

	if _, err := pickSession(l, "billing api"); err != nil {
		t.Errorf("a label only one session has should name it: %v", err)
	}
	if _, err := pickSession(l, "nobody"); err == nil {
		t.Error("an unknown name picked a session")
	}

	b.Reset()
	printSessions(&b, fleetapi.DeskList{Host: "kali"}, nil, now)
	if !strings.Contains(b.String(), "no sessions are open on kali") {
		t.Errorf("empty desk: %q", b.String())
	}
	if got := stripANSI("\x1b[1;32mgreen\x1b[0m \x1b]0;title\x07text"); got != "green text" {
		t.Errorf("stripANSI = %q", got)
	}
}

func TestSessionsTableSaysABackgroundTurnIsIdle(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var b strings.Builder
	printSessions(&b, fleetapi.DeskList{Host: "kali", Sessions: []fleetapi.DeskSession{
		{Name: "api", Running: true, Status: "background", Command: "claude", Cwd: "/home/op/code/api",
			Note: &fleetapi.DeskNote{Kind: fleetapi.NoteDone, Text: "finished its turn", At: now.Add(-time.Minute)}},
	}}, nil, now)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	if len(lines) != 3 || !strings.Contains(lines[1], "idle · background") || strings.Contains(lines[1], "finished") {
		t.Fatalf("table:\n%s", b.String())
	}
}

// A session says what runs now, whatever it was launched with.
func TestSessionsTableSaysWhatRunsNow(t *testing.T) {
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	var b strings.Builder
	printSessions(&b, fleetapi.DeskList{Host: "kali", Sessions: []fleetapi.DeskSession{
		{Name: "a", Running: true, Command: "claude", Run: "agy", Cwd: "/home/op/code/api"},
		{Name: "b", Running: true, Command: "claude", Run: fleetapi.RunShell, Cwd: "/home/op/code/web"},
		{Name: "c", Running: true, Command: "claude", Run: "claude", Cwd: "/home/op/code/web"},
	}}, nil, now)
	lines := strings.Split(strings.TrimSpace(b.String()), "\n")
	for i, want := range []string{"running agy", "shell", "starting"} {
		if !strings.Contains(lines[i+1], want) {
			t.Errorf("row %d lacks %q:\n%s", i+1, want, b.String())
		}
	}
}

// A lead's session says its project: in the table, and in --json as
// project; a fleetd without projects lists the desk as ever.
func TestSessionsSayWhichProjectALeadLeads(t *testing.T) {
	desk := fleetapi.DeskList{Host: "devbox", Version: "7", Workspaces: []fleetapi.DeskWorkspace{{ID: "w1", Name: "Main"}},
		Sessions: []fleetapi.DeskSession{
			{Name: "lead-shop", Workspace: "w1", Running: true, Status: fleetapi.StatusIdle, Command: "claude", Cwd: "/home/op/code/shop"},
			{Name: "lead-ghost", Workspace: "w1", Running: true, Status: fleetapi.StatusIdle, Command: "claude", Cwd: "/home/op/code/api"},
			{Name: "boss", Workspace: "w1", Running: true, Command: "claude", Cwd: "/home/op/code/docs"},
		}}
	projects := []fleetapi.ProjectSummary{{ID: "shop", Lead: "lead-shop"}, {ID: "docs", Lead: "boss"}, {ID: "ghost"}}
	for _, c := range []struct {
		name     string
		projects bool
		want     map[string]string // session → its project in --json
	}{
		{"projects", true, map[string]string{"lead-shop": "shop", "boss": "docs"}},
		{"a fleetd without projects", false, map[string]string{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case r.Header.Get("Authorization") != "Bearer tok":
					http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
				case r.URL.Path == fleetapi.PathDesk:
					json.NewEncoder(w).Encode(desk)
				case r.URL.Path == fleetapi.PathProjects && c.projects:
					json.NewEncoder(w).Encode(projects)
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			t.Setenv("FLEETD_URL", srv.URL)
			t.Setenv("FLEET_TOKEN", "tok")
			for _, k := range []string{"FLEET_NAME", "FLEET_AGENT", "FLEET_AGENT_KEY", "FLEET_SANDBOX_KEY", "FLEET_SESSION", "CLAUDE_CODE_SESSION_ID"} {
				t.Setenv(k, "")
			}
			t.Setenv("FLEET_CONFIG", t.TempDir()+"/none.yaml")

			js, err := capture(t, "sessions", "--json")
			if err != nil {
				t.Fatal(err)
			}
			var raw struct {
				Host     string                       `json:"host"`
				Version  string                       `json:"version"`
				Sessions []map[string]json.RawMessage `json:"sessions"`
			}
			if err := json.Unmarshal([]byte(js), &raw); err != nil || raw.Host != "devbox" || raw.Version != "7" || len(raw.Sessions) != 3 {
				t.Fatalf("--json: %v\n%s", err, js)
			}
			for _, s := range raw.Sessions {
				var name, project string
				json.Unmarshal(s["name"], &name)
				p, has := s["project"]
				json.Unmarshal(p, &project)
				if want := c.want[name]; project != want || has != (want != "") {
					t.Errorf("%s: project %q (there %v), want %q", name, project, has, want)
				}
				if _, ok := s["workspace"]; !ok {
					t.Errorf("%s lost its fields: %s", name, js)
				}
			}
			var back fleetapi.DeskList
			if json.Unmarshal([]byte(js), &back) != nil || back.Sessions[0].Cwd != "/home/op/code/shop" {
				t.Errorf("--json no longer reads as a desk list:\n%s", js)
			}

			out, err := capture(t, "sessions")
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(out), "\n")
			for i, name := range []string{"lead-shop", "lead-ghost", "boss"} {
				want := ""
				if p := c.want[name]; p != "" {
					want = name + " [lead of " + p + "]"
				}
				if got := strings.Contains(lines[i+1], "[lead of"); got != (want != "") || want != "" && !strings.Contains(lines[i+1], want) {
					t.Errorf("row %s, want %q:\n%s", name, want, out)
				}
			}
		})
	}
}

// A sender no reply can reach is warned on stderr, and is not told how it will be answered.
func TestSessionsTellWarnsWhenNoReplyCanReachTheSender(t *testing.T) {
	for _, c := range []struct{ name, warning, out, stderr string }{
		{"answerable", "", "told api; it answers review-1 with `fleetctl tell review-1 \"<text>\"`\n", ""},
		{"no reply path", "replies will not reach review-1", "told api\n", "warning: replies will not reach review-1\n"},
	} {
		t.Run(c.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				json.NewEncoder(w).Encode(fleetapi.DeskTold{OK: true, Warning: c.warning})
			}))
			defer srv.Close()
			t.Setenv("FLEETD_URL", srv.URL)
			t.Setenv("FLEET_TOKEN", "tok")
			t.Setenv("FLEET_CONFIG", t.TempDir()+"/none.yaml")
			e, err := os.Create(filepath.Join(t.TempDir(), "stderr"))
			if err != nil {
				t.Fatal(err)
			}
			defer e.Close()
			old := os.Stderr
			os.Stderr = e
			defer func() { os.Stderr = old }()
			out, err := capture(t, "sessions", "tell", "api", "hi", "--from", "review-1")
			if err != nil {
				t.Fatal(err)
			}
			got, _ := os.ReadFile(e.Name())
			if out != c.out || string(got) != c.stderr {
				t.Errorf("stdout %q, stderr %q; want %q, %q", out, got, c.out, c.stderr)
			}
		})
	}
}
