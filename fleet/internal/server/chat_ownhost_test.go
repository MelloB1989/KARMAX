package server

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// What a chat session on a tagged fleetd host reaches outside the chat routes.
func TestATagGivesFleetdsOwnMachineNothing(t *testing.T) {
	c := newChatRig(t)
	h := Tailnet(c.api, fakeWho{"100.64.0.1": tailnetWho[opIP]}, c.d, c.cfg, WithGroups(c.g), WithHost(c.self))
	code := func(ip, path string) int {
		r := httptest.NewRequest("GET", path, nil)
		r.RemoteAddr, r.Host = ip+":1234", rigHost
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	if got := code("100.64.0.1", "/v1/status"); got != 403 {
		t.Errorf("fleetd's own tagged machine: /v1/status answers %d", got)
	}
	if got := code("100.64.0.1", "/v1/whoami"); got != 200 {
		t.Errorf("fleetd's own tagged machine: /v1/whoami answers %d", got)
	}
}

// A user that passed once, whose groups went and came back after it became unfit.
func TestAUserWhoCameBackIsCheckedAnew(t *testing.T) {
	c := newChatRig(t)
	var bad atomic.Bool
	hold := make(chan struct{})
	c.g.CheckUser = func(_ context.Context, u string) error {
		if bad.Load() {
			<-hold
			return errors.New("it can read fleet.db")
		}
		return nil
	}
	code := func() int { return c.do(outIP, "GET", chats, "").Code }
	for try := 0; code() != 200 && try < 300; try++ {
		time.Sleep(10 * time.Millisecond)
	}
	c.yaml("groups: {}\n")
	if code() != 403 {
		t.Fatal("still in")
	}
	bad.Store(true)
	c.yaml(c.groups())
	if got := code(); got == 200 {
		t.Errorf("a user's old pass lets its group in before the new check")
	}
	close(hold)
}
