package runtime

import (
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// Every switch on together, and every one off. Each case boots the runtime
// in a process of its own (New registers loops for good), starts it, stops
// it, and writes what it found: the agent's tools, the API's routes and the
// rows of every table.

// bootSwitches are every rollout switch in the code, on.
var bootSwitches = map[string]string{
	"KARMAX_PEOPLE":           "on",
	"KARMAX_MEMORY_SCOPES":    "on",
	"KARMAX_MEMORY_PACK":      "on",
	"KARMAX_MEMORY_FACTS":     "on",
	"KARMAX_MEMORY_SKILLS":    "1",
	"KARMAX_WORK":             "on",
	"KARMAX_COALESCE":         "2s",
	"KARMAX_COALESCE_SHADOW":  "",
	"KARMAX_WORK_CLAIMS":      "1",
	"KARMAX_WORK_UNSURE":      "on",
	"KARMAX_COMMS_REVISIONS":  "1",
	"KARMAX_COMMS_SEND_ONCE":  "1",
	"KARMAX_MEMORY_RECONCILE": "1",
	"KARMAX_MEMORY_CAPTURE":   "1",
	"KARMAX_MEMORY_OUTBOX":    "1",
}

// bootSnapshot is what a booted runtime had.
type bootSnapshot struct {
	// Answers are what each merged route answered the operator, with all off.
	Answers map[string]string `json:"answers,omitempty"`
	Tools   []string          `json:"tools"`
	Routes  []string          `json:"routes"`
	Rows    map[string]int    `json:"rows"`
}

func TestEverythingOnStartsOnAnEmptyAndAnOlderDatabase(t *testing.T) {
	for _, db := range []string{"empty", "older"} {
		t.Run(db, func(t *testing.T) {
			snap := bootElsewhere(t, "on", db)
			if len(snap.Tools) == 0 || len(snap.Routes) == 0 {
				t.Fatalf("booted with %d tools and %d routes", len(snap.Tools), len(snap.Routes))
			}
			for _, table := range []string{"lane_events", "work_items", "people"} {
				if _, ok := snap.Rows[table]; !ok {
					t.Errorf("no table %s", table)
				}
			}
			if db == "older" && snap.Rows["channel_messages"] < 2 {
				t.Errorf("the older database's messages are gone: %d", snap.Rows["channel_messages"])
			}
		})
	}
}

// With every switch off, the runtime has the tools, routes and rows that
// fleet/integration/memory at ebaf2995 had (testdata/boot-off-ebaf2995.json,
// written by this same test run on that tree).
func TestEverythingOffIsAsIntegrationWas(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "boot-off-ebaf2995.json"))
	if err != nil {
		t.Fatal(err)
	}
	var want bootSnapshot
	if err := json.Unmarshal(raw, &want); err != nil {
		t.Fatal(err)
	}
	got := bootElsewhere(t, "off", "empty")
	if !slices.Equal(got.Tools, want.Tools) {
		t.Errorf("tools differ:\n only now: %q\n only then: %q", minus(got.Tools, want.Tools), minus(want.Tools, got.Tools))
	}
	if extra := minus(minus(got.Routes, want.Routes), mergedRoutes); len(extra) > 0 || len(minus(want.Routes, got.Routes)) > 0 {
		t.Errorf("routes differ:\n only now: %q\n only then: %q", extra, minus(want.Routes, got.Routes))
	}

	for route, answer := range got.Answers {
		t.Logf("with all off, %s answers %s", route, answer)
		if route == "GET /api/memory/marks" {
			if answer != `200 {"marks":[]}` {
				t.Errorf("with all off, %s answers %s, want no marks", route, answer)
			}
			continue
		}
		if route == "GET /api/views" {
			if !strings.HasSuffix(answer, `"views":[]}`) {
				t.Errorf("with all off, %s answers %s, want no views", route, answer)
			}
			continue
		}
		if route == "GET /api/views/design.css" {
			continue // the same for everybody, whatever is on
		}
		if route != "GET /api/jev" && strings.HasPrefix(answer, "2") && !strings.Contains(answer, `"mode":"off"`) {
			t.Errorf("with all off, %s works: %s", route, answer)
		}
	}
	for table, n := range got.Rows {
		if w, ok := want.Rows[table]; !ok && n > 0 || ok && w != n {
			t.Errorf("table %s: %d rows, then %d (known %v)", table, n, w, ok)
		}
	}
	for table, n := range want.Rows {
		if _, ok := got.Rows[table]; !ok {
			t.Errorf("table %s (%d rows) is gone", table, n)
		}
	}
}

// mergedRoutes are the routes own-sessions brings, from track Q, the one
// routing-3 brings (settle), the two of the memory marks and the two that settle a job on one date, that the runtime registers whatever its switches say. With them off each answers
// that it is off or not wired, and changes nothing (see the report).
var mergedRoutes = []string{
	"POST /api/people/send", "POST /api/people/close", // messages to one person: 503 when off
	// The approvals for a fleetd: 404 without KARMAX_FLEET_APPROVALS_TOKEN.
	"GET /api/fleet/approvals", "POST /api/fleet/approvals/{id}/decision",
	"GET /api/jev",                // the decision model's statistics, read only
	"GET /api/memory/marks",       // memory marks: the operator's list, empty when none was ever made
	"POST /api/memory/marks/undo", // memory marks: takes one back, 404 when there is none; the operator's token only
	"POST /api/memory/recall",     // recall_memory and find_skill of a session, for the turn it is on; asked for nothing it says so
	"POST /api/memory/save",       // its save_memory; with no fact it says so and saves nothing
	"POST /api/memory/recall-for", // memory as one person may read it: the operator's token only, 400 without a query
	"POST /api/memory/keep-for",   // keeps a note of one person's: the operator's token only, 400 without a person
	"POST /api/memory/open",       // shared memory: the operator's token only, 400 without something to do
	"POST /api/jobs/{id}/retire",  // one-time jobs: ends one, 400 when there is none
	"POST /api/jobs/{id}/yearly",  // one-time jobs: keeps one as yearly, 400 when there is none
	"GET /api/work/routes",        // routing review; behind workAuth, off with KARMAX_WORK
	"POST /api/work/dismiss",      // work API; off with KARMAX_WORK
	"POST /api/work/install/take", // work API; off with KARMAX_WORK
	"POST /api/work/routes/mark",  // routing review; off with KARMAX_WORK
	"POST /api/work/settle",       // routing-3: where an unsure event belongs; off with KARMAX_WORK
	// The views for the app, read only, behind appAuth: an empty list, and the stylesheet.
	"GET /api/views", "GET /api/views/design.css", "GET /api/views/{id}",
}

func minus(a, b []string) []string {
	var out []string
	for _, x := range a {
		if !slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

// bootElsewhere runs TestBootOnce in its own process and reads what it wrote.
func bootElsewhere(t *testing.T, switches, db string) bootSnapshot {
	t.Helper()
	out := filepath.Join(t.TempDir(), "snap.json")
	cmd := exec.Command(os.Args[0], "-test.run=^TestBootOnce$", "-test.count=1", "-test.v")
	cmd.Env = append(os.Environ(), "KARMAX_BOOT_CASE="+switches+","+db+","+out)
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, raw)
	}
	raw, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	var s bootSnapshot
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// TestBootOnce is one boot, when a test above asks for it.
func TestBootOnce(t *testing.T) {
	spec := os.Getenv("KARMAX_BOOT_CASE")
	if spec == "" {
		t.Skip("run by the tests above")
	}
	parts := strings.SplitN(spec, ",", 3)
	switches, db, out := parts[0], parts[1], parts[2]
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	for k, v := range bootSwitches {
		if switches == "on" {
			t.Setenv(k, v)
		} else {
			t.Setenv(k, "")
		}
	}
	for _, k := range []string{"KARMAX_DB_URL", "WHATSAPP_TARGET", "KARMAX_API_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"} {
		t.Setenv(k, "")
	}
	t.Setenv("WHATSAPP_OPERATOR_CHATS", "15550001111")
	t.Setenv("WHATSAPP_WEBHOOK_SECRET", "s3cret")
	t.Setenv("KARMAX_API_TOKEN", "an-operators-token-of-test")

	wacli := filepath.Join(dir, "wacli")
	if err := os.WriteFile(wacli, []byte("#!/bin/sh\necho '{\"success\":true,\"data\":{\"id\":\"M1\",\"sent\":true}}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	cfg := &config.KarmaxConfig{}
	cfg.Karmax.DataDir = dir
	cfg.Agents = []config.AgentDefConfig{{ID: "nexus", Name: "Test agent", Provider: "none", Model: "none",
		Triggers: config.AgentTriggersConfig{RunOnStart: true}}}
	cfg.Comms.Channels = []config.ChannelConfig{
		{ID: "wa", Type: "whatsapp", AgentID: "nexus", Settings: map[string]string{"wacli_path": wacli}},
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	cfg.API.Enabled, cfg.API.Host, cfg.API.Port = true, "127.0.0.1", port

	if err := os.MkdirAll(filepath.Join(dir, "db"), 0o755); err != nil {
		t.Fatal(err)
	}
	if db == "older" {
		olderDatabase(t, cfg.DatabaseDSN())
	}
	// The operator was seen under their number, as a real install has it.
	s, err := store.New(cfg.DatabaseDSN(), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	if p, err := identity.NewPeople(identity.ModeShadow, identity.New("", []string{"15550001111"}), s, zap.NewNop()); err == nil {
		own := "15550001111@s.whatsapp.net"
		_ = p.NoteWhatsApp(own, own)
	}
	s.Close()

	log := zap.NewNop()
	if os.Getenv("KARMAX_BOOT_LOG") != "" {
		log, _ = zap.NewDevelopment()
	}
	rt, err := New(cfg, log)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- rt.Start(ctx) }()
	deadline := time.Now().Add(30 * time.Second)
	for {
		r, err := http.Get(fmt.Sprintf("http://127.0.0.1:%d/api/health", port))
		if err == nil {
			r.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			cancel()
			t.Fatalf("the API never answered: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
	var snap bootSnapshot
	a, ok := rt.agents.Get("nexus")
	if !ok {
		cancel()
		t.Fatal("no agent")
	}
	for len(a.ToolManifests()) == 0 { // the agent binds its tools as it starts
		if time.Now().After(deadline) {
			cancel()
			t.Fatal("the agent never had its tools")
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(time.Second) // what starts after the agents: loops, sweeps, the API's late routes
	for _, m := range a.ToolManifests() {
		snap.Tools = append(snap.Tools, m.Name)
	}
	slices.Sort(snap.Tools)
	snap.Routes = apiRoutes(t, rt)
	before := tableRows(t, rt.store)
	if switches == "off" {
		snap.Answers = map[string]string{}
		for _, route := range mergedRoutes {
			method, path, _ := strings.Cut(route, " ")
			req, _ := http.NewRequest(method, fmt.Sprintf("http://127.0.0.1:%d%s", port, path), strings.NewReader(`{"id":"w_x","item":"w_x"}`))
			req.Header.Set("Authorization", "Bearer an-operators-token-of-test")
			req.Header.Set("Content-Type", "application/json")
			if r, err := http.DefaultClient.Do(req); err == nil {
				body, _ := io.ReadAll(io.LimitReader(r.Body, 200))
				r.Body.Close()
				snap.Answers[route] = fmt.Sprintf("%d %s", r.StatusCode, strings.TrimSpace(string(body)))
			}
		}
	}
	snap.Rows = tableRows(t, rt.store)
	if switches == "off" && !reflect.DeepEqual(before, snap.Rows) {
		t.Errorf("the merged routes changed rows: %v -> %v", before, snap.Rows)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Start ended with %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the runtime did not stop")
	}
	raw, _ := json.MarshalIndent(snap, "", " ")
	if err := os.WriteFile(out, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// apiRoutes are the patterns the API's mux holds.
func apiRoutes(t *testing.T, rt *KarmaxRuntime) []string {
	t.Helper()
	srv := reflect.ValueOf(rt.api).Elem().FieldByName("httpSrv")
	if !srv.IsValid() || srv.IsNil() {
		t.Fatal("no API server")
	}
	mux := srv.Elem().FieldByName("Handler").Elem().Elem()
	index := mux.FieldByName("index")
	if !index.IsValid() {
		t.Fatal("http.ServeMux keeps its patterns somewhere else now")
	}
	var out []string
	add := func(patterns reflect.Value) {
		for i := range patterns.Len() {
			out = append(out, patterns.Index(i).Elem().FieldByName("str").String())
		}
	}
	add(index.FieldByName("multis"))
	for it := index.FieldByName("segments").MapRange(); it.Next(); {
		add(it.Value())
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// tableRows counts the rows of every table.
func tableRows(t *testing.T, s *store.Store) map[string]int {
	t.Helper()
	rows, err := s.DB().Query(`SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'`)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			t.Fatal(err)
		}
		names = append(names, n)
	}
	rows.Close()
	out := map[string]int{}
	for _, n := range names {
		var c int
		if err := s.DB().QueryRow(`SELECT count(*) FROM "` + n + `"`).Scan(&c); err != nil {
			t.Fatal(err)
		}
		out[n] = c
	}
	return out
}

// olderDatabase is a database as KARMAX a3d49ed0 (November) left it, with two
// made-up messages: testdata/older-a3d49ed0.db.gz.
func olderDatabase(t *testing.T, path string) {
	t.Helper()
	f, err := os.Open(filepath.Join("testdata", "older-a3d49ed0.db.gz"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	dst, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(dst, z); err != nil {
		t.Fatal(err)
	}
	if err := dst.Close(); err != nil {
		t.Fatal(err)
	}
}
