package api

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/sessiontoken"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
)

// workRig is the record behind the API with four sessions: one that answers the
// operator, two that answer a chat each, and one between turns.
type workRig struct {
	h                http.Handler
	e                *work.Engine
	srv              *Server
	dana, ravi, both string // items by whose chat they came from
}

var rigRuns = map[string]work.Actor{
	"op": {Kind: work.Orchestrator, Session: "main"}, "dana": {Kind: work.Orchestrator, Session: "chat:dana"},
	"ravi": {Kind: work.Task, Session: "t1"}, "idle": {Kind: work.Orchestrator, Session: "idle"},
}

func newWorkRig(t *testing.T) *workRig {
	t.Helper()
	h, e, srv := workServer(t, work.On)
	srv.SetWorkerToken("work-token")
	sources := map[string]memory.Source{"op": memory.Internal("app"),
		"dana": memory.ChatSource("gchat", "", "spaces/dana", "dana", "m1", time.Now()),
		"ravi": memory.ChatSource("gchat", "", "spaces/ravi", "ravi", "m2", time.Now())}
	srv.SetSessionSource(func(run string) memory.Source { return sources[run] }, false)
	srv.SetSessionActor(func(run string) (work.Actor, bool) { a, ok := rigRuns[run]; return a, ok })
	rig := &workRig{h: h, e: e, srv: srv}
	acc := work.AccountKey("gchat", "bot")
	if _, err := e.SetMapping(t.Context(), acc, "alpha"); err != nil {
		t.Fatal(err)
	}
	add := func(id, audience string) string {
		p, err := e.Create(t.Context(), work.Event{ID: id, Title: "title " + id, What: "words " + id, Audience: audience,
			Arrival: work.Arrival{Accounts: []string{acc}}, Refs: []work.Ref{{Kind: work.RefThread, Key: id}}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return p.Item.ID
	}
	rig.dana, rig.ravi = add("e-dana", sources["dana"].Conversation), add("e-ravi", sources["ravi"].Conversation)
	rig.both = add("e-both", work.AudienceOperator)
	return rig
}

// as sends a request with the token of one run.
func (r *workRig) as(t *testing.T, run, method, path, body string) (int, map[string]any) {
	t.Helper()
	return askCall(t, r.h, sessiontoken.ForSession("work-token", run), method, "/api/work/"+path, body)
}

func (r *workRig) item(t *testing.T, id string) work.Item {
	t.Helper()
	it, err := r.e.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return it
}

func (r *workRig) claimed(t *testing.T, run, id string) {
	t.Helper()
	if got, err := r.e.Claim(t.Context(), work.Claim{Item: id, By: rigRuns[run]}); err != nil || !got.Won {
		t.Fatalf("%s cannot claim: %+v %v", run, got, err)
	}
}

// A session with a name has its routes; one nobody knows, or whose run is over,
// has none, not even to read. The rest are refused to all of them.
func TestOnlyANamedSessionUsesTheRecord(t *testing.T) {
	rig := newWorkRig(t)
	refused := []string{"routes", "routes/mark", "install/take"}
	for method, paths := range workPaths {
		for _, p := range paths {
			for _, shared := range []string{"work-token", "browser-token"} {
				named := func(run string) int {
					code, _ := askCall(t, rig.h, sessiontoken.ForSession(shared, run), method, "/api/work/"+p, `{}`)
					return code
				}
				if plain, _ := askCall(t, rig.h, shared, method, "/api/work/"+p, `{}`); plain != http.StatusForbidden || named("gone") != http.StatusForbidden {
					t.Errorf("%s %s: a session nobody knows is not refused", method, p)
				}
				if code := named("op"); (code == http.StatusForbidden) != (slices.Contains(refused, p) || p == "map" && method == "POST") {
					t.Errorf("%s %s: %d", method, p, code) // POST map: nobody can be asked here
				}
			}
		}
	}
	from := sessiontoken.ForSource("work-token", memory.Internal("app")) // a process, not a session
	if code, _ := askCall(t, rig.h, from, "GET", "/api/work/items", ""); code != http.StatusForbidden {
		t.Errorf("a process without a session's name reads: %d", code)
	}
}

func TestASessionSeesTheRecordAsItsAsker(t *testing.T) {
	rig := newWorkRig(t)
	rig.claimed(t, "idle", rig.both)
	rig.claimed(t, "ravi", rig.ravi)
	for run, want := range map[string][]string{"op": {rig.dana, rig.ravi, rig.both}, "dana": {rig.dana}, "ravi": {rig.ravi}, "idle": {rig.both}} {
		_, out := rig.as(t, run, "GET", "items", "")
		var got []string
		items, _ := out["items"].([]any)
		for _, it := range items {
			got = append(got, it.(map[string]any)["id"].(string))
		}
		slices.Sort(got)
		slices.Sort(want)
		if !slices.Equal(got, want) {
			t.Errorf("%s lists %v, want %v", run, got, want)
		}
		for _, id := range []string{rig.dana, rig.ravi, rig.both} {
			wantCode := http.StatusNotFound
			if slices.Contains(want, id) {
				wantCode = http.StatusOK
			}
			if code, out := rig.as(t, run, "GET", "items/"+id, ""); code != wantCode {
				t.Errorf("%s shows %s: %d %v, want %d", run, id, code, out, wantCode)
			}
		}
	}
	// Whoever asks for another's eyes is refused.
	for _, c := range [][2]string{{"dana", "items?audience=operator"}, {"dana", "items/" + rig.dana + "?audience=operator"},
		{"idle", "items?session=main"}, {"idle", "items?audience=operator"}, {"dana", "map"}, {"idle", "map"}} {
		if code, out := rig.as(t, c[0], "GET", c[1], ""); code != http.StatusForbidden {
			t.Errorf("%s %s: %d %v", c[0], c[1], code, out)
		}
	}
}

// What a change answers is cut as a read is.
func TestTheAnswerToAChangeShowsNoOtherChat(t *testing.T) {
	rig := newWorkRig(t)
	secret := "summary of another chat"
	if _, err := rig.e.Update(t.Context(), rig.dana, work.Actor{Kind: work.Operator}, work.Change{Summary: &secret}); err != nil {
		t.Fatal(err)
	}
	_, out := rig.as(t, "dana", "POST", "claim", `{"item":"`+rig.dana+`"}`)
	raw, _ := json.Marshal(out)
	if out["won"] != true || strings.Contains(string(raw), secret) || !strings.Contains(string(raw), "title e-dana") {
		t.Errorf("%s", raw)
	}
	rig.claimed(t, "idle", rig.both)
	if _, out := rig.as(t, "idle", "POST", "release", `{"item":"`+rig.both+`"}`); out["item"].(map[string]any)["title"] != "" {
		t.Errorf("an item it no longer has is still shown: %v", out)
	}
}

func TestASessionActsUnderItsOwnNameOnly(t *testing.T) {
	rig := newWorkRig(t)
	rig.claimed(t, "op", rig.dana)
	rig.claimed(t, "op", rig.both)
	d, b := `"item":"`+rig.dana+`"`, `"item":"`+rig.both+`"`
	before := rig.item(t, rig.dana).Rev
	for _, c := range [][2]string{
		{"claim", `{` + d + `,"by":{"kind":"operator"}}`},
		{"claim", `{` + d + `,"by":{"kind":"task","session":"t1"}}`},
		{"claim", `{` + d + `,"by":{"session":"idle"}}`},
		{"claim", `{` + d + `,"taken":"inferred"}`},
		{"items/" + rig.dana, `{"summary":"x","by":{"kind":"operator"}}`},
		{"items/" + rig.dana, `{"watch":"idle"}`},
		{"items/" + rig.dana, `{"help":{"session":"idle","role":"x"}}`},
		{"release", `{` + d + `,"to":{"kind":"operator"}}`},
		{"release", `{` + d + `,"to":{"kind":"task","session":"t1"}}`},
		{"done", `{` + d + `,"outcome":"x","by":{"kind":"operator"}}`},
		{"done", `{` + d + `,"outcome":"x","check_passed":true}`},
		{"done", `{` + d + `,"outcome":"x","successes":3}`},
		{"note", `{` + d + `,"text":"x","audience":"conv:gchat:other"}`},
		{"note", `{` + d + `,"text":"x","by":{"kind":"operator"}}`},
		{"join", `{"from":"` + rig.dana + `","into":"` + rig.both + `","by":{"kind":"operator"}}`},
		{"split", `{` + b + `,"event":"e-both","by":{"kind":"operator"}}`},
		{"heartbeat", `{"session":"idle"}`},
		{"heartbeat", `{"kind":"task"}`},
		{"heartbeat", `{"boundary":"beta"}`},
		{"pack", `{"session":"idle"}`},
		{"pack", `{"conversation":"conv:gchat:other"}`},
		{"dismiss", `{` + d + `,"reason":"x","by":{"kind":"operator"}}`},
		{"map", `{"ref":"chat:x","boundary":"alpha","by":{"kind":"operator"}}`},
	} {
		if code, out := rig.as(t, "op", "POST", c[0], c[1]); code != http.StatusForbidden || out["code"] != "not_yours" {
			t.Errorf("%s %s: %d %v", c[0], c[1], code, out)
		}
	}
	// The handlers read "By" as "by": it must not be a second answer.
	for _, k := range []string{"By", "BY", "outcome\u017f"} {
		if code, _ := rig.as(t, "op", "POST", "done", `{`+d+`,"outcome":"x","`+k+`":{"kind":"operator"}}`); code != http.StatusBadRequest {
			t.Errorf("%q: %d", k, code)
		}
	}
	if it := rig.item(t, rig.dana); it.Rev != before || !it.Status.Live() {
		t.Errorf("something changed: %+v", it)
	}
}

func TestOnlyTheOwnerChangesAnItem(t *testing.T) {
	rig := newWorkRig(t)
	id := rig.both
	changes := map[string]string{"items/" + id: `{"summary":"x"}`, "release": `{"item":"` + id + `"}`, "done": `{"item":"` + id + `","outcome":"x"}`}
	try := func(why string, body func(string) string) {
		t.Helper()
		before := rig.item(t, id)
		for p, b := range changes {
			if code, out := rig.as(t, "op", "POST", p, body(b)); code != http.StatusConflict || out["code"] != "owned" {
				t.Errorf("%s: %s: %d %v", why, p, code, out)
			}
		}
		if it := rig.item(t, id); it.Rev != before.Rev {
			t.Errorf("%s: it changed: %+v", why, it)
		}
	}
	plain := func(b string) string { return b }
	reasoned := func(b string) string { return strings.Replace(b, "{", `{"by":{"reason":"I know better"},`, 1) }
	try("nobody has it", plain)
	rig.claimed(t, "ravi", id)
	try("a task has it", plain)
	try("a reason is given", reasoned)
	for _, body := range []string{`{"item":"` + id + `"}`, `{"item":"` + id + `","taken":"taken"}`} {
		if code, out := rig.as(t, "op", "POST", "claim", body); code != http.StatusConflict || !rig.item(t, id).Owner.Names(rigRuns["ravi"]) {
			t.Errorf("a live owner was displaced: %d %v", code, out)
		}
	}
	for _, body := range []string{`{"from":"` + id + `","into":"` + rig.dana + `"}`, `{"from":"` + rig.dana + `","into":"` + id + `","by":{"reason":"x"}}`} {
		if code, _ := rig.as(t, "op", "POST", "join", body); code != http.StatusConflict {
			t.Errorf("a join took another's work: %d", code)
		}
	}
	// Handed to the orchestrator: whichever session of it claims it has it.
	if _, err := rig.e.Release(t.Context(), id, rigRuns["ravi"], work.Actor{Kind: work.Orchestrator}); err != nil {
		t.Fatal(err)
	}
	try("it was handed over", plain)
	for _, step := range [][2]string{{"claim", `{"item":"` + id + `"}`}, {"items/" + id, `{"next_step":"look","watch":"main"}`}, {"done", `{"item":"` + id + `","outcome":"sent","check_passed":false}`}} {
		if code, out := rig.as(t, "op", "POST", step[0], step[1]); code != http.StatusOK {
			t.Fatalf("%s: %d %v", step[0], code, out)
		}
	}
	if it := rig.item(t, id); it.Status != work.Done || it.Outcome != "sent" || it.NextStep != "look" {
		t.Errorf("%+v", it)
	}
}

// Between turns a session finishes what it has, and starts nothing.
func TestBetweenTurnsASessionHasItsOwnItemsOnly(t *testing.T) {
	rig := newWorkRig(t)
	rig.claimed(t, "idle", rig.both)
	for p, body := range map[string]string{"claim": `{"item":"` + rig.dana + `"}`, "note": `{"item":"` + rig.dana + `","text":"x"}`,
		"join": `{"from":"` + rig.both + `","into":"` + rig.dana + `"}`, "split": `{"item":"` + rig.dana + `","event":"e-dana"}`, "dismiss": `{"item":"` + rig.dana + `","reason":"x"}`} {
		if code, out := rig.as(t, "idle", "POST", p, body); code != http.StatusNotFound {
			t.Errorf("%s: %d %v", p, code, out)
		}
	}
	for _, p := range []string{"pack", "recall"} {
		if code, _ := rig.as(t, "idle", "POST", p, `{}`); code != http.StatusForbidden {
			t.Errorf("%s: %d", p, code)
		}
	}
	for _, step := range [][2]string{{"note", `{"item":"` + rig.both + `","text":"half done"}`}, {"done", `{"item":"` + rig.both + `","outcome":"x"}`}} {
		if code, out := rig.as(t, "idle", "POST", step[0], step[1]); code != http.StatusOK {
			t.Errorf("%s of its own: %d %v", step[0], code, out)
		}
	}
}

func TestASessionsNoteIsForItsAsker(t *testing.T) {
	rig := newWorkRig(t)
	if code, out := rig.as(t, "dana", "POST", "note", `{"item":"`+rig.dana+`","text":"called back"}`); code != http.StatusOK {
		t.Fatalf("%d %v", code, out)
	}
	notes, err := rig.e.Notes(t.Context(), work.NoteQuery{Item: rig.dana})
	if err != nil || len(notes) != 1 || notes[0].By != "orchestrator:chat:dana" || notes[0].Audience != memory.ChatSource("gchat", "", "spaces/dana", "", "", time.Now()).Conversation {
		t.Errorf("%+v %v", notes, err)
	}
	if code, _ := rig.as(t, "dana", "POST", "note", `{"boundary":"alpha","text":"x"}`); code != http.StatusForbidden {
		t.Errorf("a chat wrote on a whole company: %d", code)
	}
	if code, _ := rig.as(t, "dana", "POST", "note", `{"item":"`+rig.ravi+`","text":"x"}`); code != http.StatusNotFound {
		t.Errorf("a chat wrote on another's item: %d", code)
	}
}

// A join and a split by a session say who did it, and a session can undo them.
func TestAJoinAndASplitCanBeUndone(t *testing.T) {
	rig := newWorkRig(t)
	join := func(from, into string) (int, map[string]any) {
		return rig.as(t, "op", "POST", "join", `{"from":"`+from+`","into":"`+into+`"}`)
	}
	if code, _ := rig.as(t, "dana", "POST", "join", `{"from":"`+rig.dana+`","into":"`+rig.ravi+`"}`); code != http.StatusNotFound {
		t.Errorf("a chat joined what it cannot see: %d", code)
	}
	if code, out := join(rig.dana, rig.both); code != http.StatusOK {
		t.Fatalf("%d %v", code, out)
	}
	line := func(id, about string) string {
		t.Helper()
		events, err := rig.e.Events(t.Context(), id, "", 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range events {
			if strings.HasPrefix(e.What, about) && strings.Contains(e.What, "orchestrator:main") {
				return e.EventID
			}
		}
		t.Fatalf("no line says who %s: %+v", about, events)
		return ""
	}
	undo := line(rig.both, "joined")
	code, out := rig.as(t, "op", "POST", "split", `{"item":"`+rig.both+`","event":"`+undo+`"}`)
	if code != http.StatusOK {
		t.Fatalf("undoing the join: %d %v", code, out)
	}
	apart := out["item"].(map[string]any)["id"].(string)
	if it := rig.item(t, apart); it.Title != "title e-dana" || it.Count != 1 || rig.item(t, rig.both).Count != 1 {
		t.Errorf("not what it was: %+v", it)
	}
	line(rig.both, "split")
	if code, out := join(apart, rig.both); code != http.StatusOK {
		t.Errorf("undoing the split: %d %v", code, out)
	}
	// Across two companies there is no joining.
	if _, err := rig.e.SetMapping(t.Context(), work.AccountKey("gchat", "other"), "beta"); err != nil {
		t.Fatal(err)
	}
	p, err := rig.e.Create(t.Context(), work.Event{ID: "e-beta", Title: "b", What: "b", Arrival: work.Arrival{Accounts: []string{work.AccountKey("gchat", "other")}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if code, out := join(p.Item.ID, rig.both); code != http.StatusConflict || out["code"] != "boundary" {
		t.Errorf("%d %v", code, out)
	}
}

// map and dismiss are a question to the operator, and nothing else.
func TestAskingTheOperatorChangesNothing(t *testing.T) {
	rig := newWorkRig(t)
	var asked []WorkAsk
	rig.srv.SetWorkAsk(func(_ context.Context, a WorkAsk) (WorkAsked, error) {
		asked = append(asked, a)
		return WorkAsked{Proposal: "p1", Change: "title of the work"}, nil
	})
	before, maps := rig.item(t, rig.dana), func() int { m, _ := rig.e.Mappings(t.Context()); return len(m) }
	mapped := maps()
	for run, shown := range map[string]string{"op": "title of the work", "dana": ""} {
		for p, body := range map[string]string{"map": `{"ref":"chat:conv:gchat:x","boundary":"beta"}`, "dismiss": `{"item":"` + rig.dana + `","reason":"old"}`} {
			code, out := rig.as(t, run, "POST", p, body)
			a, _ := out["asked"].(map[string]any)
			if code != http.StatusAccepted || a["proposal"] != "p1" || a["change"] != shown {
				t.Errorf("%s %s: %d %v", run, p, code, out)
			}
			if by := asked[len(asked)-1].By; by != rigRuns[run] {
				t.Errorf("asked by %+v", by)
			}
		}
	}
	if it := rig.item(t, rig.dana); it.Rev != before.Rev || maps() != mapped {
		t.Errorf("changed before the yes: %+v, %d mappings", it, maps())
	}
}

func TestAPackIsForWhomTheSessionAnswers(t *testing.T) {
	rig := newWorkRig(t)
	var got map[string]any
	h := func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		got = nil
		_ = json.Unmarshal(raw, &got)
		writeJSON(w, http.StatusOK, map[string]any{"mode": "on"})
	}
	rig.srv.SetWorkPack(h)
	rig.srv.SetWorkRecall(h)
	for _, p := range []string{"pack", "recall"} {
		if code, _ := rig.as(t, "op", "POST", p, `{}`); code != http.StatusOK || got["operator"] != true || got["session"] != "main" || got["conversation"] != "" {
			t.Errorf("%s for the operator: %d %v", p, code, got)
		}
		if code, _ := rig.as(t, "dana", "POST", p, `{"has_rules":true}`); code != http.StatusOK || got["operator"] != false || got["conversation"] == "" || got["has_rules"] != true {
			t.Errorf("%s for a chat: %d %v", p, code, got)
		}
		if code, _ := rig.as(t, "dana", "POST", p, `{"operator":true}`); code != http.StatusForbidden {
			t.Errorf("%s: a chat was taken for the operator: %d", p, code)
		}
		if code, _ := rig.as(t, "dana", "POST", p, `{"item":"`+rig.ravi+`"}`); code != http.StatusNotFound {
			t.Errorf("%s: another's item: %d", p, code)
		}
	}
	if code, out := rig.as(t, "op", "POST", "heartbeat", `{"directory":"/home/op/code"}`); code != http.StatusOK || out["session"].(map[string]any)["session"] != "main" {
		t.Errorf("%d %v", code, out)
	}
}

// Nothing a session sends reaches a WorkProposal's decision.
func TestASessionCannotApproveAChangeOfTheRecord(t *testing.T) {
	rig := newWorkRig(t)
	if err := rig.srv.store.CreateProposal(store.StoredProposal{ID: "p-1", Kind: WorkProposal, Title: "x"}); err != nil {
		t.Fatal(err)
	}
	code, _ := askCall(t, rig.h, sessiontoken.ForSession("work-token", "op"), "POST", "/api/proposals/p-1/decision", `{"decision":"approve"}`)
	if p, err := rig.srv.store.GetProposal("p-1"); code != http.StatusForbidden || err != nil || p.Status != "pending" {
		t.Errorf("%d %+v %v", code, p, err)
	}
}
