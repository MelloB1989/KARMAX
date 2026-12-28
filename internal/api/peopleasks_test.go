package api

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/opsask"
	"github.com/MelloB1989/karmax/internal/sources/gchat"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

type onePerson struct{}

func (onePerson) Find(_ context.Context, email string) (string, string, error) {
	if email != "asha@example.com" {
		return "", "", opsask.ErrNoChat
	}
	return "spaces/2", "users/2", nil
}
func (onePerson) Post(context.Context, string, string, string, string) (string, string, error) {
	return "spaces/2/threads/1", "spaces/2/messages/1", nil
}
func (onePerson) Messages(context.Context, string, time.Time, int) ([]gchat.Message, error) {
	return nil, nil
}

func TestPeopleAPI(t *testing.T) {
	db, err := store.New(filepath.Join(t.TempDir(), "people.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	srv := New("127.0.0.1:0", 0, "op-token", "browser-token", nil, db, nil, nil, &config.KarmaxConfig{}, zap.NewNop())
	h := srv.httpSrv.Handler
	const hello = `{"email":"asha@example.com","text":"hello","key":"k1"}`
	if code, _ := askCall(t, h, "op-token", "POST", "/api/people/send", hello); code != http.StatusServiceUnavailable {
		t.Errorf("off = %d", code)
	}
	p := opsask.NewPeople(db, onePerson{}, opsask.PeopleConfig{}, nil)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { p.Run(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	srv.SetPeople(p)

	for _, c := range []struct {
		token, path, body string
		code              int
		state             string
	}{
		{"", "send", hello, http.StatusUnauthorized, ""},
		{"browser-token", "send", hello, http.StatusForbidden, ""},
		{"browser-token", "close", `{"key":"k1"}`, http.StatusForbidden, ""},
		{"op-token", "send", hello, http.StatusOK, "sent"},
		{"op-token", "send", hello, http.StatusOK, "sent"},
		{"op-token", "send", `{"email":"lee@example.com","text":"hello","key":"k1"}`, http.StatusConflict, ""},
		{"op-token", "send", `{"email":"lee@example.com","text":"hello","key":"k2"}`, http.StatusUnprocessableEntity, "no_chat"},
		{"op-token", "send", `{"email":"lee","text":"hello","key":"k3"}`, http.StatusBadRequest, ""},
		{"op-token", "close", `{"key":"k1","text":"Done"}`, http.StatusOK, "closed"},
		{"op-token", "close", `{"key":"none"}`, http.StatusOK, "unknown"},
	} {
		code, got := askCall(t, h, c.token, "POST", "/api/people/"+c.path, c.body)
		if state, _ := got["state"].(string); code != c.code || state != c.state {
			t.Errorf("%s %s = %d %v, want %d %q", c.path, c.body, code, got, c.code, c.state)
		}
	}
}
