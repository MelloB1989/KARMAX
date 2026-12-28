package fleetctl

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestFilesFromInsideASession(t *testing.T) {
	id, body := "f-"+strings.Repeat("a", 32), "the notes"
	sum := sha256.Sum256([]byte(body))
	var srv *httptest.Server
	served := body
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f := fleetapi.AttachInfo{ChatFile: fleetapi.ChatFile{ID: id, Name: "../my notes.txt", Size: int64(len(body)), Type: "text/plain"}, SHA256: hex.EncodeToString(sum[:])}
		switch {
		case r.URL.Path == "/bucket":
			if r.Header.Get(fleetapi.FileSessionHeader) != "" || r.Header.Get("Authorization") != "" {
				t.Error("the store is sent a key")
			}
			w.Write([]byte(served))
		case r.Header.Get(fleetapi.FileSessionHeader) != "chat-1 made-up-key":
			w.WriteHeader(403)
		case r.URL.Path == fleetapi.PathChatFiles:
			json.NewEncoder(w).Encode(fleetapi.AttachList{Files: []fleetapi.AttachInfo{f}})
		case r.URL.Path == fleetapi.PathFiles+"/"+id:
			json.NewEncoder(w).Encode(fleetapi.AttachGet{AttachInfo: f, Get: fleetapi.FileRequest{URL: srv.URL + "/bucket"}})
		default:
			w.WriteHeader(404)
		}
	}))
	defer srv.Close()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TMPDIR", t.TempDir())
	t.Setenv("FLEET_AGENT_KEY", "")
	t.Setenv("FLEET_DESK_SESSION", "chat-1")
	if _, err := ctlRun("files", "ls"); err == nil || !strings.Contains(err.Error(), "has been sent no files") {
		t.Errorf("without a key: %v", err)
	}
	os.Mkdir(filepath.Join(home, ".fleet-files"), 0o700)
	k, _ := json.Marshal(fleetapi.FileSession{URL: srv.URL, Key: "made-up-key"})
	os.WriteFile(filepath.Join(home, ".fleet-files", "chat-1.json"), k, 0o600)
	if out, err := ctlRun("files", "ls"); err != nil || !strings.Contains(out, id) {
		t.Errorf("%q %v", out, err)
	}
	out, err := ctlRun("files", "get", id)
	got := strings.TrimSpace(out)
	if b, rerr := os.ReadFile(got); err != nil || rerr != nil || string(b) != body || filepath.Base(got) != "my_notes.txt" {
		t.Errorf("%q %v %v", out, err, rerr)
	}
	dir := t.TempDir()
	if out, err := ctlRun("files", "get", id, "--to", dir); err != nil || strings.TrimSpace(out) != filepath.Join(dir, "my_notes.txt") {
		t.Errorf("%q %v", out, err)
	}
	if _, err := ctlRun("files", "get", id, "--to", filepath.Join(dir, "my_notes.txt")); err == nil {
		t.Error("over a file that is there")
	}
	served = "other one"
	if _, err := ctlRun("files", "get", id, "--to", filepath.Join(dir, "b")); err == nil {
		t.Error("another content is taken")
	}
	if l, _ := os.ReadDir(dir); len(l) != 1 {
		t.Errorf("left over: %v", l)
	}
}
