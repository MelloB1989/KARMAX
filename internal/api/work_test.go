package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/MelloB1989/karmax/internal/work/worktest"
	"go.uber.org/zap"
)

func workServer(t *testing.T, mode work.Mode) (http.Handler, *work.Engine, *Server) {
	t.Helper()
	st := worktest.Store(t, filepath.Join(t.TempDir(), "k.db"))
	e := work.New(st, work.Options{Mode: mode, Claims: true})
	srv := New("127.0.0.1:0", 0, "op-token", "browser-token", nil, st, nil, nil, &config.KarmaxConfig{}, zap.NewNop())
	if mode != "" {
		srv.SetWork(e)
	}
	return srv.httpSrv.Handler, e, srv
}

var workPaths = map[string][]string{
	"GET":  {"status", "items", "items/w_1", "map", "routes"},
	"POST": {"items/w_1", "claim", "release", "done", "note", "join", "split", "heartbeat", "map", "pack", "recall", "routes/mark", "dismiss", "install/take"},
}

func TestEveryWorkRouteSaysOffUntilSwitchedOn(t *testing.T) {
	for _, mode := range []work.Mode{"", work.Off} { // not wired, and wired but off
		h, _, _ := workServer(t, mode)
		for method, paths := range workPaths {
			for _, p := range paths {
				code, out := askCall(t, h, "op-token", method, "/api/work/"+p, `{}`)
				if code != http.StatusOK || out["mode"] != "off" || len(out) != 1 {
					t.Errorf("%s %s: %d %v", method, p, code, out)
				}
			}
		}
	}
}

func TestWorkRoutesNeedTheOperatorsToken(t *testing.T) {
	h, _, _ := workServer(t, work.On)
	for method, paths := range workPaths {
		for _, p := range paths {
			if code, _ := askCall(t, h, "browser-token", method, "/api/work/"+p, `{}`); code != http.StatusForbidden {
				t.Errorf("browser token: %s %s: %d", method, p, code)
			}
			if code, _ := askCall(t, h, "", method, "/api/work/"+p, `{}`); code != http.StatusUnauthorized {
				t.Errorf("no token: %s %s: %d", method, p, code)
			}
		}
	}
}

func TestWorkRoutes(t *testing.T) {
	h, e, srv := workServer(t, work.On)
	var asked []WorkAsk
	srv.SetWorkAsk(func(_ context.Context, a WorkAsk) (WorkAsked, error) {
		asked = append(asked, a)
		return WorkAsked{Proposal: "p-1"}, nil
	})
	event := func(id string) work.Event {
		return work.Event{ID: id, Title: id, What: "message", Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:gchat:x")}}}
	}
	p, err := e.Create(t.Context(), event("e1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.AttachTo(t.Context(), event("e2"), p.Item.ID, 0.9); err != nil {
		t.Fatal(err)
	}
	id := p.Item.ID
	field := func(out map[string]any, path ...string) any {
		var v any = out
		for _, k := range path {
			m, _ := v.(map[string]any)
			v = m[k]
		}
		return v
	}
	var split string
	for i, tc := range []struct {
		method, path, body string
		code               int
		want               string
		at                 []string
	}{
		{"GET", "status", ``, 200, "on", []string{"mode"}},
		{"POST", "claim", `{"item":"` + id + `","by":{"kind":"task","session":"t1"}}`, 200, "true", []string{"won"}},
		{"POST", "claim", `{"item":"` + id + `","by":{"kind":"task","session":"t2"}}`, 200, "false", []string{"won"}},
		{"POST", "items/" + id, `{"by":{"kind":"task","session":"t2"},"next_step":"x"}`, 409, "owned", []string{"code"}},
		{"POST", "items/" + id, `{"by":{"kind":"task","session":"t1","epoch":9},"next_step":"x"}`, 409, "stale_epoch", []string{"code"}},
		{"POST", "items/" + id, `{"by":{"kind":"task","session":"t1"},"next_step":"ship"}`, 200, "ship", []string{"item", "next_step"}},
		{"POST", "note", `{"item":"` + id + `","text":"half done","by":{"kind":"task","session":"t1"}}`, 200, "task:t1", []string{"note", "by"}},
		{"POST", "heartbeat", `{"session":"t1","kind":"task","directory":"/home/op/x"}`, 200, "t1", []string{"session", "session"}},
		{"POST", "split", `{"item":"` + id + `","event":"e2","by":{"kind":"task","session":"t1"}}`, 200, "e2", []string{"item", "title"}},
		{"POST", "join", `{"from":"SPLIT","into":"` + id + `","by":{"kind":"task","session":"t1"}}`, 409, "not_same", []string{"code"}},
		{"POST", "release", `{"item":"` + id + `","by":{"kind":"task","session":"t1"},"to":{"kind":"orchestrator"}}`, 200, "orchestrator", []string{"item", "owner", "kind"}},
		{"POST", "map", `{"ref":"chat:conv:gchat:x","boundary":"alpha","by":{"kind":"task","session":"t1"}}`, 202, "p-1", []string{"asked", "proposal"}},
		{"POST", "map", `{"ref":"chat:conv:gchat:y","boundary":"alpha","by":{"kind":"operator"}}`, 202, "p-1", []string{"asked", "proposal"}},
		{"POST", "claim", `{"item":"` + id + `","by":{"kind":"operator"}}`, 202, "p-1", []string{"asked", "proposal"}},
		{"POST", "dismiss", `{"item":"` + id + `","reason":"known, harmless","by":{"kind":"operator"}}`, 202, "p-1", []string{"asked", "proposal"}},
		{"POST", "dismiss", `{"item":"` + id + `","reason":" ","by":{"kind":"operator"}}`, 400, "invalid", []string{"code"}},
		{"POST", "done", `{"item":"` + id + `","outcome":"shipped","by":{"kind":"orchestrator","session":"o1"}}`, 200, "done", []string{"item", "status"}},
		{"POST", "claim", `{"item":"` + id + `","by":{"kind":"task","session":"t1"}}`, 409, "state", []string{"code"}},
		{"POST", "claim", `{"item":"` + id + `","who":"me"}`, 400, "invalid", []string{"code"}},
		{"GET", "items/w_nope", ``, 404, "not_found", []string{"code"}},
		{"POST", "pack", `{}`, 501, "unavailable", []string{"code"}},
	} {
		body := tc.body
		if tc.path == "join" {
			body = `{"from":"` + split + `","into":"` + id + `","by":{"kind":"task","session":"t1"}}`
		}
		code, out := askCall(t, h, "op-token", tc.method, "/api/work/"+tc.path, body)
		if got := fmt.Sprint(field(out, tc.at...)); code != tc.code || got != tc.want {
			t.Fatalf("%d: %s %s: %d %v, want %d %s", i, tc.method, tc.path, code, out, tc.code, tc.want)
		}
		if tc.path == "split" {
			split = fmt.Sprint(field(out, "item", "id"))
		}
	}
	if len(asked) != 4 || asked[3].Item != "" || asked[3].Dismiss == nil || *asked[3].Dismiss != (WorkDismissal{Item: id, Reason: "known, harmless"}) || asked[1].Ref != "chat:conv:gchat:y" || asked[1].Boundary != "alpha" || asked[2].Item != id {
		t.Errorf("asked %+v", asked)
	}
	if m, _ := e.Mappings(t.Context()); len(m) != 0 {
		t.Errorf("mapped without the operator: %+v", m)
	}
	_, out := askCall(t, h, "op-token", "GET", "/api/work/items/"+id, "")
	if len(out["events"].([]any)) != 1 || len(out["notes"].([]any)) != 1 {
		t.Fatalf("%v", out)
	}
	for state, want := range map[string]int{"": 1, "all": 2, "done": 1} {
		_, out := askCall(t, h, "op-token", "GET", "/api/work/items?state="+state, "")
		if items, _ := out["items"].([]any); len(items) != want {
			t.Errorf("state %q: %d items, want %d", state, len(items), want)
		}
	}
	srv.SetWorkPack(func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, 200, map[string]any{"pack": "yes"}) })
	if _, out := askCall(t, h, "op-token", "POST", "/api/work/pack", `{}`); out["pack"] != "yes" {
		t.Fatalf("%v", out)
	}
}

// Anyone with the full token can write "operator" in a request, and an
// operator may do everything. The API cannot tell who is calling, so nobody is
// the operator there.
func TestNobodyIsTheOperatorBySayingSo(t *testing.T) {
	h, e, _ := workServer(t, work.On)
	p, err := e.Create(t.Context(), work.Event{ID: "e1", Title: "e1", What: "message",
		Arrival: work.Arrival{Chats: []string{work.ChatKey("conv:gchat:x")}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := p.Item.ID
	for path, body := range map[string]string{
		"claim": `{"item":"` + id + `",@by}`, "release": `{"item":"` + id + `",@by}`, "done": `{"item":"` + id + `","outcome":"x",@by}`,
		"items/" + id: `{"summary":"x",@by}`, "join": `{"from":"` + id + `","into":"` + id + `",@by}`,
		"split": `{"item":"` + id + `","event":"e1",@by}`, "note": `{"item":"` + id + `","text":"x",@by}`,
		"map": `{"ref":"chat:conv:gchat:x","boundary":"alpha",@by}`,
	} {
		code, out := askCall(t, h, "op-token", "POST", "/api/work/"+path, strings.Replace(body, "@by", `"by":{"kind":"operator"}`, 1))
		if code != http.StatusForbidden || out["code"] != "operator_unproven" && out["code"] != "operator_only" {
			t.Errorf("%s: %d %v", path, code, out)
		}
	}
	if it, err := e.Get(t.Context(), id); err != nil || it.Rev != p.Item.Rev || it.Owner.Kind != "" {
		t.Errorf("something changed: %+v %v", it, err)
	}
	if m, _ := e.Mappings(t.Context()); len(m) != 0 {
		t.Errorf("mapped: %+v", m)
	}
}

// A change that is the operator's alone cannot be approved with a token, by
// the policy, or by whoever else decides proposals.
func TestAWorkProposalIsNotApprovedOverTheAPI(t *testing.T) {
	h, _, srv := workServer(t, work.On)
	for _, id := range []string{"p-1", "p-2"} {
		if err := srv.store.CreateProposal(store.StoredProposal{ID: id, Kind: WorkProposal, Title: "x"}); err != nil {
			t.Fatal(err)
		}
	}
	if code, out := askCall(t, h, "op-token", "POST", "/api/proposals/p-1/decision", `{"decision":"approve"}`); code != http.StatusForbidden {
		t.Errorf("%d %v", code, out)
	}
	if err := srv.DecideProposal("p-1", "approve", "", ByPolicy); !errors.Is(err, ErrOwnChatOnly) {
		t.Errorf("%v", err)
	}
	if p, _ := srv.store.GetProposal("p-1"); p.Status != "pending" {
		t.Errorf("it is %s", p.Status)
	}
	if code, out := askCall(t, h, "op-token", "POST", "/api/proposals/p-2/decision", `{"decision":"reject"}`); code != http.StatusOK {
		t.Errorf("anyone may say no: %d %v", code, out)
	}
}
