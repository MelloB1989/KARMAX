package googleacct

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

const (
	memberAsha = `{"name":"spaces/D1/members/22","member":{"name":"users/22","type":"HUMAN"}}`
	memberSelf = `{"name":"spaces/D1/members/11","member":{"name":"users/11","type":"HUMAN"}}`
	memberApp  = `{"name":"spaces/D1/members/99","member":{"name":"users/99","type":"BOT"}}`
	getAsha    = "chat spaces members get spaces/D1/members/asha@example.com"
	getSelf    = "chat spaces members get spaces/D1/members/" + acctAddr
	listIn     = "chat spaces members list"
)

func membership(ms ...string) reply {
	return reply{out: `{"memberships":[` + strings.Join(ms, ",") + `]}`}
}

func TestDirectNamesTheChatAndTheUser(t *testing.T) {
	ctx := context.Background()
	f, c := gwsOnly()
	f.on("gws", "", "chat spaces findDirectMessage users/asha@example.com", reply{out: `{"name":"spaces/D1","spaceType":"DIRECT_MESSAGE"}`})
	f.on("gws", "", getAsha, reply{out: memberAsha})
	f.on("gws", "", getSelf, reply{out: memberSelf})
	f.on("gws", "", listIn, membership(memberSelf, memberApp, memberAsha)) // the real shape: an app was added
	if d, err := c.Direct(ctx, acctAddr, "Asha@example.com"); err != nil || d != (Direct{Space: "spaces/D1", User: "users/22"}) {
		t.Fatalf("%+v %v", d, err)
	}

	// None yet: it is opened.
	f, c = gwsOnly()
	f.on("gws", "", "chat spaces findDirectMessage", reply{errOut: `{"error":{"code":404,"message":"not found"}}`, code: 1})
	f.on("gws", "", "chat spaces setup", reply{out: `{"name":"spaces/D1","spaceType":"DIRECT_MESSAGE"}`})
	f.on("gws", "", getAsha, reply{out: memberAsha})
	f.on("gws", "", getSelf, reply{out: memberSelf})
	f.on("gws", "", listIn, membership(memberSelf, memberAsha))
	if d, err := c.Direct(ctx, acctAddr, "asha@example.com"); err != nil || d.User != "users/22" {
		t.Fatalf("%+v %v", d, err)
	}
}

func TestDirectMessagesNeedALoginThatSaysWhoWrote(t *testing.T) {
	_, c := gogOnly()
	if _, err := c.DirectMessages(context.Background(), acctAddr, "spaces/D1", time.Time{}, 5); !errors.Is(err, errNeedsGws) {
		t.Errorf("read over gog: %v", err)
	}
}

func TestDirectNeverGuesses(t *testing.T) {
	const find, setup, member = "chat spaces findDirectMessage", "chat spaces setup", getAsha
	notFound := reply{errOut: `{"error":{"code":404,"message":"not found"}}`, code: 1}
	dm := reply{out: `{"name":"spaces/D1","spaceType":"DIRECT_MESSAGE"}`}
	for name, c := range map[string]struct {
		rules  map[string]reply
		noChat bool
	}{
		"nobody there":       {map[string]reply{find: notFound, setup: {errOut: `{"error":{"code":400,"message":"invalid"}}`, code: 1}}, true},
		"not allowed":        {map[string]reply{find: notFound, setup: {errOut: `{"error":{"code":403,"message":"denied"}}`, code: 1}}, true},
		"too many calls":     {map[string]reply{find: notFound, setup: {errOut: `{"error":{"code":429,"message":"quota"}}`, code: 1}}, false},
		"Google down":        {map[string]reply{find: {errOut: `{"error":{"code":503,"message":"down"}}`, code: 1}}, false},
		"a group":            {map[string]reply{find: {out: `{"name":"spaces/D1","spaceType":"GROUP_CHAT"}`}, member: {out: memberAsha}}, false},
		"user not named":     {map[string]reply{find: dm, member: {out: `{}`}}, false},
		"address for a user": {map[string]reply{find: dm, member: {out: `{"member":{"name":"users/asha@example.com","type":"HUMAN"}}`}}, false},
		"somebody else":      {map[string]reply{find: dm, member: {out: memberAsha}, getSelf: {out: memberSelf}, listIn: membership(memberSelf, memberAsha, `{"member":{"name":"users/33","type":"HUMAN"}}`)}, true},
		"another two":        {map[string]reply{find: dm, member: {out: memberAsha}, getSelf: {out: memberSelf}, listIn: membership(memberSelf, `{"member":{"name":"users/33","type":"HUMAN"}}`)}, true},
		"nobody but us":      {map[string]reply{find: dm, member: {out: memberAsha}, getSelf: {out: memberSelf}, listIn: membership(memberSelf, memberApp)}, true},
		"a bot":              {map[string]reply{find: dm, member: {out: `{"member":{"name":"users/22","type":"BOT"}}`}}, false},
	} {
		f, cl := gwsOnly()
		for match, r := range c.rules {
			f.on("gws", "", match, r)
		}
		d, err := cl.Direct(context.Background(), acctAddr, "asha@example.com")
		if err == nil || d != (Direct{}) || errors.Is(err, ErrNoDirect) != c.noChat {
			t.Errorf("%s: %+v %v", name, d, err)
		}
	}
	_, cl := gwsOnly()
	if _, err := cl.Direct(context.Background(), acctAddr, acctAddr); !errors.Is(err, ErrNoDirect) {
		t.Errorf("the account itself: %v", err)
	}
	_, gc := gogOnly()
	if _, err := gc.Direct(context.Background(), acctAddr, "asha@example.com"); !errors.Is(err, errNeedsGws) {
		t.Errorf("gog: %v", err)
	}
}

func TestSendOnceNamesItsRequest(t *testing.T) {
	f, c := gwsOnly()
	f.on("gws", "", "chat spaces messages create", reply{out: `{"name":"spaces/D1/messages/r1","thread":{"name":"spaces/D1/threads/t1"}}`})
	if m, err := c.SendOnce(context.Background(), acctAddr, "spaces/D1", "", "hi", "id-1"); err != nil || m.Name != "spaces/D1/messages/r1" {
		t.Fatalf("%+v %v", m, err)
	}
	if p := params(t, f.find(t, "gws", "chat", "messages", "create")); p["requestId"] != "id-1" {
		t.Errorf("params %v", p)
	}
}
