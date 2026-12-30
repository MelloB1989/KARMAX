package gwsproof

import (
	"bytes"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// apis are the discovery documents gws needs for the commands below, by the
// name of its cache file.
var apis = map[string]string{
	"drive_v3": "drive", "docs_v1": "docs", "sheets_v4": "sheets", "slides_v1": "slides",
	"gmail_v1": "gmail", "calendar_v3": "calendar", "chat_v1": "chat",
	"tasks_v1": "tasks", "people_v1": "people",
}

type env struct {
	gws, root, home, cfg, tmp, work, logs string
	fake                                  *fake
}

// result is one run of gws.
type result struct {
	code           int
	stdout, stderr string
}

func gwsOrSkip(t *testing.T) string {
	p := os.Getenv("GWSPROOF_GWS")
	if p == "" {
		t.Skip("GWSPROOF_GWS is not set: the proof runs the real gws binary")
	}
	out, err := exec.Command(p, "--version").Output()
	if err != nil || !strings.HasPrefix(string(out), "gws 0.22.5") {
		t.Fatalf("GWSPROOF_GWS must be gws 0.22.5: %q %v", out, err)
	}
	return p
}

// discovery reads the documents from GWSPROOF_DISCOVERY, or has gws fetch
// them into a folder of its own: without a token and without the proxy, so
// that is the one time the test talks to Google, and it is public data.
func discovery(t *testing.T, gws string) map[string][]byte {
	dir := os.Getenv("GWSPROOF_DISCOVERY")
	if dir == "" {
		cfg := t.TempDir()
		for _, svc := range apis {
			cmd := exec.Command(gws, svc, "--help")
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + t.TempDir(), "GOOGLE_WORKSPACE_CLI_CONFIG_DIR=" + cfg}
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("fetch %s: %v\n%s", svc, err, out)
			}
		}
		dir = filepath.Join(cfg, "cache")
	}
	docs := map[string][]byte{}
	for name := range apis {
		b, err := os.ReadFile(filepath.Join(dir, name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		docs[name] = b
	}
	return docs
}

func setup(t *testing.T) *env {
	gws := gwsOrSkip(t)
	docs := discovery(t, gws)
	root := t.TempDir()
	e := &env{gws: gws, root: root}
	for _, d := range []*string{&e.home, &e.cfg, &e.tmp, &e.work, &e.logs} {
		*d = filepath.Join(root, map[*string]string{&e.home: "home", &e.cfg: "config", &e.tmp: "tmp", &e.work: "work", &e.logs: "logs"}[d])
		if err := os.MkdirAll(*d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	e.fake = newFake(t, docs)
	e.fake.pointAt(t, docs, filepath.Join(e.cfg, "cache"))
	return e
}

// run starts gws with nothing of this process's environment: what a wrapper
// would set, the token, and the proxy that keeps everything on 127.0.0.1.
func (e *env) run(t *testing.T, token string, extra []string, args ...string) result {
	cmd := exec.Command(e.gws, args...)
	cmd.Dir = e.work
	cmd.Env = append([]string{
		"PATH=/usr/bin:/bin",
		"HOME=" + e.home,
		"TMPDIR=" + e.tmp,
		"GOOGLE_WORKSPACE_CLI_CONFIG_DIR=" + e.cfg,
		"HTTPS_PROXY=" + e.fake.proxy.URL, "https_proxy=" + e.fake.proxy.URL,
		"HTTP_PROXY=" + e.fake.proxy.URL, "http_proxy=" + e.fake.proxy.URL,
		"ALL_PROXY=" + e.fake.proxy.URL,
		"SSL_CERT_FILE=" + e.fake.caFile,
	}, extra...)
	if token != "" {
		cmd.Env = append(cmd.Env, "GOOGLE_WORKSPACE_CLI_TOKEN="+token)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-time.After(30 * time.Second):
		cmd.Process.Kill()
		t.Fatalf("gws %v: no end after 30s", args)
	}
	code := 0
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		code = ee.ExitCode()
	} else if err != nil {
		t.Fatal(err)
	}
	return result{code, out.String(), errb.String()}
}

// leaks says where the token is: as it is, or in base64 as in a header dump.
func leaks(token, s string) bool {
	return strings.Contains(s, token) ||
		strings.Contains(s, base64.StdEncoding.EncodeToString([]byte(token))) ||
		strings.Contains(s, strings.TrimSuffix(base64.StdEncoding.EncodeToString([]byte(token)), "="))
}

// tree lists the files under the run's folders, with a mark on those that
// hold the token.
func (e *env) tree(t *testing.T) (all []string, holding []string) {
	filepath.WalkDir(e.root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, _ := filepath.Rel(e.root, p)
		all = append(all, rel)
		if b, err := os.ReadFile(p); err == nil && leaks(goodToken, string(b)) {
			holding = append(holding, rel)
		}
		return nil
	})
	return all, holding
}

// short is the first line of output, cut, for the table.
func short(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 110 {
		s = s[:110] + "…"
	}
	return strings.ReplaceAll(s, "|", `\|`)
}

func quote(args []string) string {
	var q []string
	for _, a := range args {
		if strings.ContainsAny(a, ` {}"'!*$`) {
			a = "'" + strings.ReplaceAll(a, "'", `'\''`) + "'"
		}
		q = append(q, a)
	}
	return "gws " + strings.Join(q, " ")
}

func writeTable(t *testing.T, rows []string) {
	table := "| what | command | exit | what comes out |\n|---|---|---|---|\n" + strings.Join(rows, "\n") + "\n"
	t.Log("\n" + table)
	if p := os.Getenv("GWSPROOF_TABLE"); p != "" {
		if err := os.WriteFile(p, []byte(table), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func row(what, cmd string, code int, out string) string {
	return fmt.Sprintf("| %s | `%s` | %d | %s |", what, strings.ReplaceAll(cmd, "|", `\|`), code, short(out))
}
