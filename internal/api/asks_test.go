package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/opsask"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

type askPosts struct {
	mu    sync.Mutex
	texts []string
}

func (p *askPosts) PostThreadID(_ context.Context, channelID, _, _, content string) (string, string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.texts = append(p.texts, channelID+": "+content)
	return "", "", nil
}

func newAskServer(t *testing.T) (http.Handler, *askPosts) {
	t.Helper()
	db, err := store.New(filepath.Join(t.TempDir(), "asks.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	posts := &askPosts{}
	svc := opsask.New(db, posts, opsask.Config{Targets: []opsask.Target{{Channel: "whatsapp"}, {Channel: "gchat"}}}, zap.NewNop())
	t.Cleanup(svc.Close)
	srv := New("127.0.0.1:0", 0, "op-token", "browser-token", nil, db, nil, nil, &config.KarmaxConfig{}, zap.NewNop())
	srv.SetAsks(svc)
	return srv.httpSrv.Handler, posts
}

func askCall(t *testing.T, h http.Handler, token, method, path, body string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if token != "" {
		r.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestAsksAPI(t *testing.T) {
	h, posts := newAskServer(t)

	code, a := askCall(t, h, "op-token", "POST", "/api/asks",
		`{"kind":"merge","title":"Merge fleet/agent-01/x","from":"agent-01","ref":"T6","ttl_seconds":600,"callback_token":"cb-secret"}`)
	if code != http.StatusCreated || a["state"] != "pending" || a["kind"] != "merge" {
		t.Fatalf("create = %d %v", code, a)
	}
	id, askCode := a["id"].(string), a["code"].(string)
	if _, leaked := a["callback_token"]; leaked {
		t.Error("the callback token is echoed back")
	}
	if len(posts.texts) != 2 {
		t.Errorf("posted %v, want one per operator channel", posts.texts)
	}

	code, list := askCall(t, h, "op-token", "GET", "/api/asks?state=pending", "")
	if asks, _ := list["asks"].([]any); code != http.StatusOK || len(asks) != 1 {
		t.Fatalf("list = %d %v", code, list)
	}

	code, got := askCall(t, h, "op-token", "GET", "/api/asks/"+strings.ToLower(askCode), "")
	if code != http.StatusOK || got["id"] != id {
		t.Fatalf("get by code = %d %v", code, got)
	}

	code, bad := askCall(t, h, "op-token", "POST", "/api/asks/"+id+"/decide", `{"decision":"perhaps"}`)
	if code != http.StatusBadRequest {
		t.Fatalf("bad option = %d %v", code, bad)
	}
	// The caller cannot say who decided or where.
	code, dec := askCall(t, h, "op-token", "POST", "/api/asks/"+id+"/decide", `{"decision":"approve","reason":"ok","by":"Someone","via":"whatsapp"}`)
	if code != http.StatusOK || dec["decision"] != "approve" || dec["decided_via"] != "api" || dec["decided_by"] != "operator" {
		t.Fatalf("decide = %d %v", code, dec)
	}
	code, again := askCall(t, h, "op-token", "POST", "/api/asks/"+askCode+"/decide", `{"decision":"deny"}`)
	if ask, _ := again["ask"].(map[string]any); code != http.StatusConflict || ask["decision"] != "approve" {
		t.Fatalf("second decide = %d %v, want 409 with the first decision", code, again)
	}

	code, list = askCall(t, h, "op-token", "GET", "/api/asks?state=decided", "")
	if asks, _ := list["asks"].([]any); code != http.StatusOK || len(asks) != 1 {
		t.Errorf("decided list = %d %v", code, list)
	}
}

func TestAsksAPIDecidedViaFleet(t *testing.T) {
	h, _ := newAskServer(t)
	_, created := askCall(t, h, "op-token", "POST", "/api/asks", `{"title":"From the TUI"}`)
	r := httptest.NewRequest("POST", "/api/asks/"+created["id"].(string)+"/decide", strings.NewReader(`{"decision":"deny","via":"gchat"}`))
	r.Header.Set("Authorization", "Bearer op-token")
	r.Header.Set("X-Karmax-Client", "fleet")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	var dec map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &dec)
	if w.Code != http.StatusOK || dec["decided_via"] != "fleet" || dec["decided_by"] != "operator" {
		t.Fatalf("decide = %d %v", w.Code, dec)
	}
}

func TestAsksAPIRefuses(t *testing.T) {
	h, _ := newAskServer(t)
	_, a := askCall(t, h, "op-token", "POST", "/api/asks", `{"title":"Keep it"}`)
	id, _ := a["id"].(string)
	tests := []struct {
		name, token, method, path, body string
		want                            int
	}{
		{"no token", "", "GET", "/api/asks", "", http.StatusUnauthorized},
		{"wrong token", "nope", "POST", "/api/asks", `{"title":"x"}`, http.StatusUnauthorized},
		{"scoped token cannot decide", "browser-token", "POST", "/api/asks/" + id + "/decide", `{"decision":"approve"}`, http.StatusForbidden},
		{"scoped token cannot create", "browser-token", "POST", "/api/asks", `{"title":"x"}`, http.StatusForbidden},
		{"no title", "op-token", "POST", "/api/asks", `{"kind":"spec"}`, http.StatusBadRequest},
		{"bad kind", "op-token", "POST", "/api/asks", `{"title":"x","kind":"launch"}`, http.StatusBadRequest},
		{"expires and ttl", "op-token", "POST", "/api/asks", `{"title":"x","ttl_seconds":60,"expires":"2099-01-01T00:00:00Z"}`, http.StatusBadRequest},
		{"not JSON", "op-token", "POST", "/api/asks", `{`, http.StatusBadRequest},
		{"bad state", "op-token", "GET", "/api/asks?state=open", "", http.StatusBadRequest},
		{"bad wait", "op-token", "GET", "/api/asks/" + id + "?wait=soon", "", http.StatusBadRequest},
		{"unknown ask", "op-token", "GET", "/api/asks/ZZ99", "", http.StatusNotFound},
		{"decide unknown", "op-token", "POST", "/api/asks/ZZ99/decide", `{"decision":"approve"}`, http.StatusNotFound},
	}
	for _, tt := range tests {
		if code, body := askCall(t, h, tt.token, tt.method, tt.path, tt.body); code != tt.want {
			t.Errorf("%s: %d %v, want %d", tt.name, code, body, tt.want)
		}
	}
}

func TestAsksAPIWithoutTheServiceIsUnavailable(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "asks.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	srv := New("127.0.0.1:0", 0, "op-token", "", nil, db, nil, nil, &config.KarmaxConfig{}, zap.NewNop())
	if code, _ := askCall(t, srv.httpSrv.Handler, "op-token", "GET", "/api/asks", ""); code != http.StatusServiceUnavailable {
		t.Errorf("code = %d, want 503", code)
	}
}

func TestAsksAPILongPoll(t *testing.T) {
	h, _ := newAskServer(t)
	_, a := askCall(t, h, "op-token", "POST", "/api/asks", `{"title":"Wait on me"}`)
	id, _ := a["id"].(string)

	start := time.Now()
	code, got := askCall(t, h, "op-token", "GET", "/api/asks/"+id+"?wait=0.1s", "")
	if code != http.StatusOK || got["state"] != "pending" || time.Since(start) < 100*time.Millisecond {
		t.Fatalf("timed-out wait = %d %v after %s", code, got, time.Since(start))
	}

	done := make(chan map[string]any, 1)
	go func() {
		_, got := askCall(t, h, "op-token", "GET", "/api/asks/"+id+"?wait=30", "")
		done <- got
	}()
	time.Sleep(50 * time.Millisecond)
	if code, _ := askCall(t, h, "op-token", "POST", "/api/asks/"+id+"/decide", `{"decision":"deny","reason":"not now"}`); code != http.StatusOK {
		t.Fatalf("decide = %d", code)
	}
	select {
	case got := <-done:
		if got["decision"] != "deny" || got["reason"] != "not now" {
			t.Errorf("long poll = %v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("long poll did not return on the decision")
	}
}
