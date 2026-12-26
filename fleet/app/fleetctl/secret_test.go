package fleetctl

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const fakeKey = "sk-test-0123456789abcdef"

// secretFleetd answers a read of any secret with fakeKey, and counts reads.
func secretFleetd(t *testing.T) *atomic.Int32 {
	t.Helper()
	var reads atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" || !strings.HasSuffix(r.URL.Path, "/read") {
			http.Error(w, `{"error":"unexpected"}`, 500)
			return
		}
		reads.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{"value": []byte(fakeKey)})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("FLEETD_URL", srv.URL)
	t.Setenv("FLEET_TOKEN", "relay")
	t.Setenv("FLEET_WORK", t.TempDir())
	return &reads
}

// stdout is what f prints.
func stdout(t *testing.T, f func() error) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()
	ferr := f()
	w.Close()
	b, _ := io.ReadAll(r)
	return string(b), ferr
}

func TestSecretExecPassesTheValueInTheEnvironmentAndPrintsNothing(t *testing.T) {
	reads := secretFleetd(t)
	out := filepath.Join(t.TempDir(), "seen")
	printed, err := stdout(t, func() error {
		return secretCmd([]string{"exec", "OPENAI_API_KEY=openai", "--", "sh", "-c", `printf %s "$OPENAI_API_KEY" > "$0"`, out})
	})
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(out); string(b) != fakeKey {
		t.Fatalf("the command saw %q", b)
	}
	if printed != "" || reads.Load() != 1 {
		t.Fatalf("printed %q, %d reads", printed, reads.Load())
	}
	// The command's exit is fleetctl's.
	err = secretCmd([]string{"exec", "K=openai", "--", "sh", "-c", "exit 3"})
	var ec exitCode
	if !errors.As(err, &ec) || ec.code != 3 {
		t.Fatalf("exit = %v", err)
	}
}

func TestSecretExecWantsNamePairsThenTheCommand(t *testing.T) {
	reads := secretFleetd(t)
	for _, args := range [][]string{
		{"exec", "--", "env"},
		{"exec", "K=openai"},
		{"exec", "K=openai", "--"},
		{"exec", "openai", "--", "env"},
		{"exec", "1K=openai", "--", "env"},
		{"exec", "K=", "--", "env"},
	} {
		if err := secretCmd(args); err == nil {
			t.Errorf("%q: want a usage error", args)
		}
	}
	if reads.Load() != 0 {
		t.Fatalf("a bad exec read %d secrets", reads.Load())
	}
}

func TestSecretGetAndItsFlagsAreGoneAndSayToUseExec(t *testing.T) {
	reads := secretFleetd(t)
	for _, args := range [][]string{
		{"get", "openai", "--to", "openai.key"},
		{"get", "openai", "--print"},
		{"get", "openai"},
	} {
		printed, err := stdout(t, func() error { return secretCmd(args) })
		if err == nil || !strings.Contains(err.Error(), "secret exec") {
			t.Errorf("%q: %v", args, err)
		}
		if strings.Contains(printed, fakeKey) {
			t.Errorf("%q printed the value", args)
		}
	}
	if reads.Load() != 0 {
		t.Fatalf("a removed command read %d secrets", reads.Load())
	}
	if entries, _ := os.ReadDir(filepath.Join(os.Getenv("FLEET_WORK"), ".secrets")); len(entries) != 0 {
		t.Fatalf("a file was written: %v", entries)
	}
}

// outputs is what f prints to stdout and stderr, its own and its children's.
func outputs(t *testing.T, f func() error) (string, error) {
	t.Helper()
	dir := t.TempDir()
	o, _ := os.Create(filepath.Join(dir, "out"))
	e, _ := os.Create(filepath.Join(dir, "err"))
	oldOut, oldErr := os.Stdout, os.Stderr
	os.Stdout, os.Stderr = o, e
	ferr := f()
	os.Stdout, os.Stderr = oldOut, oldErr
	o.Close()
	e.Close()
	bo, _ := os.ReadFile(o.Name())
	be, _ := os.ReadFile(e.Name())
	return string(bo) + string(be), ferr
}

func TestSecretExecNeverShowsTheValueOrWritesIt(t *testing.T) {
	secretFleetd(t)
	work := os.Getenv("FLEET_WORK")
	cases := [][]string{
		{"exec", "K=openai", "--", "sh", "-c", `test -n "$K"; echo ran; echo oops >&2`},
		{"exec", "K=openai", "--", "sh", "-c", "exit 7"},
		{"exec", "K=openai", "--", "/no/such/command"},
		{"exec", "K=openai", "openai", "--", "env"},
	}
	for _, args := range cases {
		printed, err := outputs(t, func() error { return secretCmd(args) })
		if strings.Contains(printed, fakeKey) || strings.Contains(printed, "sk-test") {
			t.Errorf("%q printed the value: %q", args, printed)
		}
		if err != nil && strings.Contains(err.Error(), fakeKey) {
			t.Errorf("%q: the error quotes the value: %v", args, err)
		}
	}
	_ = filepath.WalkDir(work, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if b, _ := os.ReadFile(p); strings.Contains(string(b), fakeKey) {
				t.Errorf("%s holds the value", p)
			}
		}
		return nil
	})
}

func TestSecretGrantTakesOneOfTaskAgentOrProject(t *testing.T) {
	var got []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in map[string]any
		_ = json.NewDecoder(r.Body).Decode(&in)
		in["path"] = r.URL.Path
		got = append(got, in)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	t.Setenv("FLEETD_URL", srv.URL)
	t.Setenv("FLEET_TOKEN", "full")
	for _, args := range [][]string{
		{"grant", "openai", "--project", "karmax", "--ttl", "2h", "--from", "cc-1"},
		{"revoke", "openai", "--project", "karmax"},
		{"grant", "openai", "--task", "T1", "--yes"},
	} {
		if _, err := stdout(t, func() error { return secretCmd(args) }); err != nil {
			t.Fatal(err)
		}
	}
	if len(got) != 3 || got[0]["yes"] != nil || got[2]["yes"] != true || got[0]["project"] != "karmax" || got[0]["ttl"] != "2h" || got[0]["from"] != "cc-1" || got[0]["path"] != "/v1/secrets/openai/grant" ||
		got[1]["project"] != "karmax" || got[1]["path"] != "/v1/secrets/openai/revoke" {
		t.Fatalf("sent %v", got)
	}
	for _, args := range [][]string{
		{"grant", "openai"},
		{"grant", "openai", "--project", "karmax", "--task", "T1"},
		{"revoke", "openai", "--agent", "agent-03", "--project", "karmax"},
	} {
		if err := secretCmd(args); err == nil {
			t.Errorf("%q: want a usage error", args)
		}
	}
	if len(got) != 3 {
		t.Fatalf("a bad grant was sent: %v", got)
	}
}

func TestSecretAuditAsksForTheLogAndShowsIt(t *testing.T) {
	var query string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/secrets/audit" {
			http.Error(w, `{"error":"unexpected"}`, 500)
			return
		}
		query = r.URL.RawQuery
		_, _ = w.Write([]byte(`[{"id":1,"at":"2026-10-08T12:00:00Z","secret":"openai","agent":"agent-03","task":"T1","job":"job-1","via":"job"}]`))
	}))
	defer srv.Close()
	t.Setenv("FLEETD_URL", srv.URL)
	t.Setenv("FLEET_TOKEN", "full")
	printed, err := stdout(t, func() error { return secretCmd([]string{"audit", "--name", "openai", "--since", "2h"}) })
	if err != nil {
		t.Fatal(err)
	}
	q, _ := url.ParseQuery(query)
	since, _ := time.Parse(time.RFC3339, q.Get("since"))
	if q.Get("name") != "openai" || time.Since(since) < 119*time.Minute || time.Since(since) > 121*time.Minute {
		t.Fatalf("query %q", query)
	}
	for _, w := range []string{"SECRET", "openai", "agent-03", "job", "T1", "job-1"} {
		if !strings.Contains(printed, w) {
			t.Fatalf("table lacks %q:\n%s", w, printed)
		}
	}
	printed, err = stdout(t, func() error { return secretCmd([]string{"audit", "--json"}) })
	if err != nil || !strings.Contains(printed, `"via": "job"`) {
		t.Fatalf("--json = %q, %v", printed, err)
	}
	if err := secretCmd([]string{"audit", "--since", "yesterday"}); err == nil {
		t.Fatal("a bad --since: want an error")
	}
}

func TestSecretPutSendsTheFileAsItIsAndStdinWithoutItsLineEnd(t *testing.T) {
	file := filepath.Join(t.TempDir(), "id_ed25519")
	key := "-----BEGIN KEY-----\nAAAA\n-----END KEY-----\n"
	_ = os.WriteFile(file, []byte(key), 0o600)
	if v, err := secretValue(file, nil); err != nil || string(v) != key {
		t.Fatalf("file: %q %v", v, err)
	}
	r, w, _ := os.Pipe()
	go func() { _, _ = io.WriteString(w, fakeKey+"\n"); w.Close() }()
	if v, err := secretValue("", r); err != nil || string(v) != fakeKey {
		t.Fatalf("stdin: %q %v", v, err)
	}
	empty, closed, _ := os.Pipe()
	closed.Close()
	if _, err := secretValue("", empty); err == nil {
		t.Fatal("an empty stdin: want an error")
	}

	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	t.Setenv("FLEETD_URL", srv.URL)
	t.Setenv("FLEET_TOKEN", "full")
	if _, err := stdout(t, func() error { return secretCmd([]string{"put", "deploy-key", "--file", file}) }); err != nil {
		t.Fatal(err)
	}
	if got["name"] != "deploy-key" || got["value"] != base64.StdEncoding.EncodeToString([]byte(key)) {
		t.Fatalf("sent %v", got)
	}
}

func TestSecretPutAllowShortIsSentAndItsWarningIsNoStdout(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&got)
		_, _ = w.Write([]byte(`{"ok":true,"warning":"secret pin is never redacted"}`))
	}))
	defer srv.Close()
	t.Setenv("FLEETD_URL", srv.URL)
	t.Setenv("FLEET_TOKEN", "full")
	file := filepath.Join(t.TempDir(), "pin")
	_ = os.WriteFile(file, []byte("1234"), 0o600)
	out, err := stdout(t, func() error { return secretCmd([]string{"put", "pin", "--file", file, "--allow-short"}) })
	if err != nil {
		t.Fatal(err)
	}
	if got["allow_short"] != true || strings.TrimSpace(out) != "ok" {
		t.Fatalf("sent %v, printed %q", got, out)
	}
}
