package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	ghconn "github.com/MelloB1989/karmax/internal/connectors/github"
	"github.com/MelloB1989/karmax/internal/sources"
)

var t0 = time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)

// hub is a GitHub serving several accounts, each under /<login>/.
type hub struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	notes    map[string][]map[string]any
	lastMod  map[string]string
	tokens   map[string]string
	interval string
	reqs     []hubReq
	authors  map[string]string // thread id → subject author outside contoso/app; "!" fails the read
}

type hubReq struct{ login, path, query, ims string }

func newHub(t *testing.T) *hub {
	h := &hub{t: t, notes: map[string][]map[string]any{}, lastMod: map[string]string{},
		tokens: map[string]string{}, interval: "60", authors: map[string]string{}}
	h.srv = httptest.NewServer(http.HandlerFunc(h.serve))
	t.Cleanup(h.srv.Close)
	return h
}

func (h *hub) base(login string) string { return h.srv.URL + "/" + login }

func (h *hub) account(login string) ghconn.Account {
	return ghconn.Account{Host: "github.com", Login: login, State: "success", API: h.base(login)}
}

// add puts a thread in login's inbox and moves its Last-Modified on.
func (h *hub) add(login, id, reason string, updated time.Time) {
	h.addIn(login, id, "contoso/app", reason, updated)
}

// addIn puts a thread from repo (owner/name) in login's inbox.
func (h *hub) addIn(login, id, repo, reason string, updated time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	b := h.base(login)
	owner := strings.SplitN(repo, "/", 2)[0]
	n := map[string]any{"id": id, "unread": true, "reason": reason, "updated_at": updated.Format(time.RFC3339),
		"subject": map[string]any{"title": "Thread " + id, "type": "PullRequest",
			"url":                b + "/repos/" + repo + "/pulls/" + id,
			"latest_comment_url": b + "/repos/" + repo + "/issues/comments/" + id},
		"repository": map[string]any{"full_name": repo, "html_url": "https://github.com/" + repo,
			"owner": map[string]any{"login": owner}}}
	kept := h.notes[login][:0]
	for _, old := range h.notes[login] {
		if old["id"] != id {
			kept = append(kept, old)
		}
	}
	h.notes[login] = append(kept, n)
	h.lastMod[login] = updated.Add(time.Second).Format(http.TimeFormat)
}

// addCI puts a finished workflow run in login's inbox: no subject URL to read.
func (h *hub) addCI(login, id, repo string, updated time.Time) {
	h.addIn(login, id, repo, "ci_activity", updated)
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, n := range h.notes[login] {
		if n["id"] == id {
			n["subject"] = map[string]any{"title": "CI failed", "type": "CheckSuite"}
		}
	}
}

// clear empties an inbox, as marking everything done on github.com does.
func (h *hub) clear(login string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.notes[login] = nil
	h.lastMod[login] = time.Now().Format(http.TimeFormat)
}

func (h *hub) requests(login, path string) []hubReq {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []hubReq
	for _, r := range h.reqs {
		if r.login == login && r.path == path {
			out = append(out, r)
		}
	}
	return out
}

func (h *hub) serve(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		// PATCH /notifications/threads/:id would mark a thread read; that is
		// the operator's inbox, and nothing here may touch it.
		h.t.Errorf("%s %s: the source wrote to GitHub", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	login, rest, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/"), "/")
	rest = "/" + rest
	h.mu.Lock()
	h.reqs = append(h.reqs, hubReq{login: login, path: rest, query: r.URL.RawQuery, ims: r.Header.Get("If-Modified-Since")})
	want, notes, lastMod, interval := h.tokens[login], append([]map[string]any(nil), h.notes[login]...), h.lastMod[login], h.interval
	_, id, isPull := strings.Cut(rest, "/pulls/")
	author, hasAuthor := h.authors[id]
	h.mu.Unlock()

	if want == "" || r.Header.Get("Authorization") != "Bearer "+want {
		w.WriteHeader(http.StatusUnauthorized)
		fmt.Fprint(w, `{"message":"Bad credentials"}`)
		return
	}
	switch {
	case rest == "/notifications":
		if r.URL.Query().Get("all") != "true" {
			h.t.Errorf("notifications asked without all=true: %s", r.URL.RawQuery)
		}
		w.Header().Set("X-Poll-Interval", interval)
		w.Header().Set("Last-Modified", lastMod)
		if ims := r.Header.Get("If-Modified-Since"); ims != "" && ims == lastMod {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		sort.Slice(notes, func(i, j int) bool { return notes[i]["updated_at"].(string) > notes[j]["updated_at"].(string) })
		per, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page < 1 {
			page = 1
		}
		lo, hi := (page-1)*per, page*per
		if lo > len(notes) {
			lo = len(notes)
		}
		if hi > len(notes) {
			hi = len(notes)
		}
		if hi < len(notes) {
			q := r.URL.Query()
			q.Set("page", strconv.Itoa(page+1))
			w.Header().Set("Link", fmt.Sprintf(`<%s/notifications?%s>; rel="next"`, h.base(login), q.Encode()))
		}
		_ = json.NewEncoder(w).Encode(notes[lo:hi])
	case isPull && hasAuthor && author == "!":
		w.WriteHeader(http.StatusBadGateway)
	case isPull && hasAuthor:
		fmt.Fprintf(w, `{"number":%s,"state":"open","user":{"login":%q}}`, id, author)
	case strings.HasPrefix(rest, "/repos/contoso/app/pulls/"):
		n := strings.TrimPrefix(rest, "/repos/contoso/app/pulls/")
		fmt.Fprintf(w, `{"number":%s,"state":"open","html_url":"https://github.com/contoso/app/pull/%s","user":{"login":"alice"}}`, n, n)
	case strings.HasPrefix(rest, "/repos/contoso/app/issues/comments/"):
		n := strings.TrimPrefix(rest, "/repos/contoso/app/issues/comments/")
		fmt.Fprintf(w, `{"body":"comment on %s","html_url":"https://github.com/contoso/app/pull/%s#c","user":{"login":"bob"}}`, n, n)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

type fakeLogins struct {
	mu       sync.Mutex
	accounts []ghconn.Account
	tokens   map[string]string
}

func (f *fakeLogins) set(a ...ghconn.Account) {
	f.mu.Lock()
	f.accounts = a
	f.mu.Unlock()
}

func (f *fakeLogins) Accounts(context.Context) ([]ghconn.Account, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]ghconn.Account(nil), f.accounts...), nil
}

func (f *fakeLogins) Token(_ context.Context, a ghconn.Account) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if tok, ok := f.tokens[a.Name()]; ok {
		return tok, nil
	}
	return "", errors.New("no oauth token found for " + a.Name())
}

type rig struct {
	hub         *hub
	logins      *fakeLogins
	kv          map[string]string
	now         time.Time
	events      []sources.Event
	failPublish int
	p           *Poller
}

func newRig(t *testing.T, logins ...string) *rig {
	r := &rig{hub: newHub(t), logins: &fakeLogins{tokens: map[string]string{}}, kv: map[string]string{}, now: t0}
	var accts []ghconn.Account
	for _, l := range logins {
		r.hub.tokens[l] = "tok-" + l
		r.logins.tokens[l] = "tok-" + l
		accts = append(accts, r.hub.account(l))
	}
	r.logins.set(accts...)
	r.p = &Poller{
		Logins: r.logins,
		KV: KV{
			Get: func(g, k string) (string, bool, error) { v, ok := r.kv[g+"/"+k]; return v, ok, nil },
			Set: func(g, k, v string, _ time.Duration) error { r.kv[g+"/"+k] = v; return nil },
		},
		Publish: func(e sources.Event) error {
			if r.failPublish > 0 {
				r.failPublish--
				return errors.New("bus is down")
			}
			r.events = append(r.events, e)
			return nil
		},
		Now: func() time.Time { return r.now },
	}
	return r
}

func (r *rig) tick(t *testing.T) Result {
	t.Helper()
	res, err := r.p.Tick(context.Background())
	if err != nil {
		t.Fatalf("tick: %v", err)
	}
	return res
}

func (r *rig) take() []sources.Event {
	out := r.events
	r.events = nil
	return out
}

func keys(es []sources.Event) []string {
	var out []string
	for _, e := range es {
		out = append(out, e.Account+":"+strings.SplitN(e.Key, "@", 2)[0])
	}
	return out
}

func TestFirstSightPublishesTheLastDayOldestFirstAndNothingOlderEver(t *testing.T) {
	r := newRig(t, "octo-user")
	r.hub.add("octo-user", "1", "mention", t0.Add(-1*time.Hour))
	r.hub.add("octo-user", "2", "review_requested", t0.Add(-2*time.Hour))
	r.hub.add("octo-user", "3", "subscribed", t0.Add(-30*time.Hour))

	r.tick(t)
	got := r.take()
	if fmt.Sprint(keys(got)) != "[octo-user:2 octo-user:1]" {
		t.Fatalf("published %v, want the last day's two, oldest first", keys(got))
	}
	e := got[0]
	if e.Account != "octo-user" || e.Type != "review_requested.PullRequest" || !e.Urgent {
		t.Errorf("event = %+v", e)
	}
	// The first look at an account is its backlog: context for the agent,
	// never a page to the operator at deploy, however urgent each item is.
	for _, b := range got {
		if !b.Backlog {
			t.Errorf("a first-sight item was published as news: %+v", b)
		}
	}
	if e.Data["state"] != "open" || e.Data["author"] != "alice" || !strings.Contains(e.Summary, "comment on 2") {
		t.Errorf("the event was not filled in from the subject and its latest comment: %v\n%s", e.Data, e.Summary)
	}
	if e.URL != "https://github.com/contoso/app/pull/2" {
		t.Errorf("url = %q", e.URL)
	}

	// The operator clears their inbox: what was behind the first page moves up.
	// None of it is new.
	r.hub.clear("octo-user")
	r.hub.add("octo-user", "4", "subscribed", t0.Add(-40*time.Hour))
	r.hub.add("octo-user", "3", "subscribed", t0.Add(-30*time.Hour))
	r.now = t0.Add(5 * time.Minute)
	r.tick(t)
	if got := r.take(); len(got) != 0 {
		t.Errorf("old threads were published as new: %v", keys(got))
	}
}

func TestAnUnchangedInboxIsOneConditionalRequest(t *testing.T) {
	r := newRig(t, "octo-user")
	r.hub.add("octo-user", "1", "mention", t0.Add(-time.Hour))
	r.tick(t)
	r.take()

	r.now = t0.Add(3 * time.Minute)
	res := r.tick(t)
	if len(r.take()) != 0 {
		t.Error("an unchanged inbox published again")
	}
	reqs := r.hub.requests("octo-user", "/notifications")
	if len(reqs) != 2 || reqs[1].ims == "" {
		t.Fatalf("requests = %+v, want a second one carrying If-Modified-Since", reqs)
	}
	if len(res.Accounts) != 1 || !res.Accounts[0].NotModified {
		t.Errorf("result = %+v, want the account reported as unchanged", res)
	}
}

func TestGitHubsPollIntervalIsHonoured(t *testing.T) {
	r := newRig(t, "octo-user")
	r.hub.interval = "600"
	r.hub.add("octo-user", "1", "mention", t0.Add(-time.Hour))
	r.tick(t)

	r.now = t0.Add(3 * time.Minute)
	res := r.tick(t)
	if n := len(r.hub.requests("octo-user", "/notifications")); n != 1 {
		t.Errorf("polled %d times inside GitHub's ten-minute interval", n)
	}
	if !res.Accounts[0].Waiting {
		t.Errorf("result = %+v, want the account reported as waiting", res.Accounts[0])
	}

	r.now = t0.Add(11 * time.Minute)
	r.tick(t)
	if n := len(r.hub.requests("octo-user", "/notifications")); n != 2 {
		t.Errorf("polled %d times once the interval had passed, want 2", n)
	}
}

func TestAThreadWithNewActivityIsPublishedAgain(t *testing.T) {
	r := newRig(t, "octo-user")
	r.hub.add("octo-user", "1", "author", t0.Add(-time.Hour))
	r.tick(t)
	first := r.take()

	r.now = t0.Add(5 * time.Minute)
	r.hub.add("octo-user", "1", "author", t0.Add(4*time.Minute))
	r.tick(t)
	again := r.take()
	if len(first) != 1 || len(again) != 1 || first[0].Key == again[0].Key {
		t.Fatalf("first %v then %v, want the thread twice under two keys", first, again)
	}
	// Each version of the thread has its own deterministic bus id, so a
	// republish after a crash is absorbed while new activity is not.
	if first[0].ID == "" || first[0].ID != first[0].Stable().ID || first[0].ID == again[0].ID {
		t.Errorf("bus ids %q then %q, want stable and distinct per version", first[0].ID, again[0].ID)
	}
	// Activity after the first look is news.
	if again[0].Backlog {
		t.Errorf("new activity was published as backlog: %+v", again[0])
	}
}

func TestABrokenAccountIsReportedAndNeverHoldsUpTheOthers(t *testing.T) {
	r := newRig(t, "octo-user", "octo-work")
	delete(r.logins.tokens, "octo-work") // gh lost this login's token
	broken := r.hub.account("octo-gone")
	broken.State, broken.Error = "error", "The token in keyring is invalid."
	r.logins.set(append(r.logins.accounts, broken)...)
	r.hub.add("octo-user", "1", "mention", t0.Add(-time.Hour))

	res := r.tick(t)
	if got := keys(r.take()); fmt.Sprint(got) != "[octo-user:1]" {
		t.Errorf("published %v, want octo-user's event despite the others", got)
	}
	failed := map[string]string{}
	for _, a := range res.Failed() {
		failed[a.Account] = a.Err.Error()
	}
	// Each result carries its login, so whoever reads it can check or
	// register that login without listing them again.
	for _, a := range res.Accounts {
		if a.Login.Name() != a.Account || a.Login.APIBase() == "" {
			t.Errorf("result %q carries login %+v", a.Account, a.Login)
		}
	}
	if !strings.Contains(failed["octo-work"], "token") || !strings.Contains(failed["octo-gone"], "invalid") {
		t.Errorf("failures = %v, want both broken accounts named with why", failed)
	}

	// Every account broken is the source not working at all, which is an error.
	r.logins.set(broken)
	if _, err := r.p.Tick(context.Background()); err == nil {
		t.Error("a tick in which no account could be read reported success")
	}
}

func TestEachAccountIsReadWithItsOwnToken(t *testing.T) {
	r := newRig(t, "octo-user", "octo-work")
	r.hub.add("octo-user", "1", "mention", t0.Add(-time.Hour))
	r.hub.add("octo-work", "7", "assign", t0.Add(-time.Hour))
	r.tick(t)
	got := keys(r.take())
	sort.Strings(got)
	if fmt.Sprint(got) != "[octo-user:1 octo-work:7]" {
		t.Errorf("published %v, want one from each account", got)
	}

	// A token GitHub rejects is that account's failure, and the token itself
	// is never in the report.
	r.hub.tokens["octo-work"] = "rotated"
	r.hub.add("octo-work", "8", "assign", t0.Add(time.Minute))
	r.now = t0.Add(5 * time.Minute)
	res := r.tick(t)
	for _, a := range res.Failed() {
		if strings.Contains(a.Err.Error(), "tok-octo-work") {
			t.Errorf("the error carries the token: %v", a.Err)
		}
	}
	if len(res.Failed()) != 1 || res.Failed()[0].Account != "octo-work" {
		t.Errorf("failed = %+v, want octo-work alone", res.Failed())
	}
}

func TestALoginAddedWhileRunningIsPolledNextTick(t *testing.T) {
	r := newRig(t, "octo-user")
	r.hub.add("octo-work", "9", "review_requested", t0.Add(-time.Hour))
	r.tick(t)
	r.take()

	// `gh auth login` as octo-work, no restart.
	r.hub.tokens["octo-work"] = "tok-octo-work"
	r.logins.tokens["octo-work"] = "tok-octo-work"
	r.logins.set(r.hub.account("octo-user"), r.hub.account("octo-work"))
	r.now = t0.Add(3 * time.Minute)
	r.tick(t)
	if got := keys(r.take()); fmt.Sprint(got) != "[octo-work:9]" {
		t.Errorf("published %v, want the new login's recent thread", got)
	}
}

func TestAnEventThatCouldNotBePublishedIsTriedAgain(t *testing.T) {
	r := newRig(t, "octo-user")
	r.hub.add("octo-user", "1", "mention", t0.Add(-time.Hour))
	r.failPublish = 1
	res, _ := r.p.Tick(context.Background())
	if len(res.Failed()) != 1 {
		t.Errorf("a failed publish was not reported: %+v", res)
	}

	r.now = t0.Add(3 * time.Minute)
	r.tick(t)
	if got := keys(r.take()); fmt.Sprint(got) != "[octo-user:1]" {
		t.Errorf("published %v on the retry, want the event exactly once", got)
	}
}

func TestOlderPagesAreReadOnlyWhileTheyStillHoldNewThreads(t *testing.T) {
	r := newRig(t, "octo-user")
	r.p.PerPage = 2
	for i, age := range []time.Duration{1, 2, 3, 30, 40, 50} {
		r.hub.add("octo-user", strconv.Itoa(i+1), "subscribed", t0.Add(-age*time.Hour))
	}
	r.tick(t)
	if got := keys(r.take()); fmt.Sprint(got) != "[octo-user:3 octo-user:2 octo-user:1]" {
		t.Errorf("published %v, want the three from the last day", got)
	}
	pages := r.hub.requests("octo-user", "/notifications")
	if len(pages) != 2 {
		t.Errorf("read %d pages, want 2: the second already reaches past the last day", len(pages))
	}
}

// A notification names its subject by URL. A token goes only to the account's
// own API, never to a host a payload pointed at.
func TestATokenIsNeverSentToAnotherHost(t *testing.T) {
	other := 0
	elsewhere := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		other++
		if r.Header.Get("Authorization") != "" {
			t.Errorf("a token was sent to %s", r.URL)
		}
	}))
	defer elsewhere.Close()

	r := newRig(t, "octo-user")
	r.hub.add("octo-user", "1", "mention", t0.Add(-time.Hour))
	r.hub.mu.Lock()
	subj := r.hub.notes["octo-user"][0]["subject"].(map[string]any)
	subj["url"] = elsewhere.URL + "/repos/contoso/app/pulls/1"
	subj["latest_comment_url"] = elsewhere.URL + "/repos/contoso/app/issues/comments/1"
	r.hub.mu.Unlock()

	r.tick(t)
	if got := r.take(); len(got) != 1 {
		t.Fatalf("published %d events, want the thread even unread", len(got))
	}
	if other != 0 {
		t.Errorf("%d requests went to a host that is not the account's", other)
	}
}

// An account can be scoped to the repositories the operator cares about. A
// notification from any other repository is never an event, so the agent never
// acts on it, now or when the thread moves again; an account the scope does not
// name is not limited.
func TestAnAccountsScopeKeepsOutOtherRepositories(t *testing.T) {
	r := newRig(t, "octo-work", "octo-user")
	r.p.Scope = ParseScope("octo-work=contoso/eval-*,contoso/*-grader")
	r.hub.addIn("octo-work", "1", "contoso/eval-api", "mention", t0.Add(-3*time.Hour))
	r.hub.addIn("octo-work", "2", "contoso/billing", "mention", t0.Add(-2*time.Hour))
	r.hub.addIn("octo-work", "3", "Contoso/Essay-Grader", "review_requested", t0.Add(-time.Hour))
	r.hub.addIn("octo-user", "4", "contoso/billing", "mention", t0.Add(-time.Hour))
	r.tick(t)
	got := strings.Join(keys(r.take()), " ")
	for _, want := range []string{"octo-work:1", "octo-work:3", "octo-user:4"} {
		if !strings.Contains(got, want) {
			t.Errorf("in-scope thread %s was not published: %s", want, got)
		}
	}
	if strings.Contains(got, "octo-work:2") {
		t.Errorf("a thread outside the account's scope was published: %s", got)
	}

	// The out-of-scope thread moves again: still not news.
	r.now = t0.Add(5 * time.Minute)
	r.hub.addIn("octo-work", "2", "contoso/billing", "mention", t0.Add(4*time.Minute))
	r.tick(t)
	if again := r.take(); len(again) != 0 {
		t.Errorf("an out-of-scope thread with new activity was published: %v", keys(again))
	}
}

// In an own-only repository a thread someone else opened is never an event,
// even a review requested of the account; its own PRs and runs still are.
func TestOwnOnlyKeepsOutThreadsTheAccountDidNotOpen(t *testing.T) {
	r := newRig(t, "octo-work", "octo-user")
	r.p.OwnOnly = ParseScope("octo-work=contoso/*")
	r.hub.authors["1"], r.hub.authors["2"], r.hub.authors["3"] = "octo-work", "carol", "carol"
	r.hub.authors["5"], r.hub.authors["6"] = "!", "dave"
	r.hub.addIn("octo-work", "1", "contoso/api", "mention", t0.Add(-5*time.Hour))
	r.hub.addIn("octo-work", "2", "contoso/api", "review_requested", t0.Add(-4*time.Hour))
	r.hub.addIn("octo-work", "3", "contoso/web", "mention", t0.Add(-3*time.Hour))
	r.hub.addCI("octo-work", "4", "contoso/api", t0.Add(-2*time.Hour))
	r.hub.addIn("octo-work", "5", "contoso/api", "comment", t0.Add(-90*time.Minute))
	r.hub.addIn("octo-work", "6", "northwind/app", "review_requested", t0.Add(-time.Hour))
	r.hub.addIn("octo-user", "7", "contoso/app", "review_requested", t0.Add(-time.Hour))
	r.tick(t)
	if got := fmt.Sprint(keys(r.take())); got != "[octo-work:1 octo-work:4 octo-work:6 octo-user:7]" {
		t.Fatalf("published %s, want the account's own PR and run, an unnamed owner's thread, and another login's", got)
	}

	// Others' threads move again: still not news. The unread one is read again and, once known, decided.
	r.now = t0.Add(5 * time.Minute)
	r.hub.mu.Lock()
	r.hub.authors["5"] = "octo-work"
	r.hub.mu.Unlock()
	r.hub.addIn("octo-work", "2", "contoso/api", "review_requested", t0.Add(4*time.Minute))
	r.tick(t)
	if got := fmt.Sprint(keys(r.take())); got != "[octo-work:5]" {
		t.Errorf("second tick published %s, want only the thread whose author is now known to be the account", got)
	}
}

// A thread whose author could not be read is read again even when the inbox has not changed, and dropped if it stays unreadable.
func TestOwnOnlyRereadsAnUndecidedThreadThenGivesUp(t *testing.T) {
	r := newRig(t, "octo-work")
	r.p.OwnOnly = ParseScope("octo-work=contoso/*")
	r.hub.authors["1"], r.hub.authors["2"] = "!", "!"
	r.hub.addIn("octo-work", "1", "contoso/api", "comment", t0.Add(-3*time.Hour))
	r.hub.addIn("octo-work", "2", "contoso/web", "comment", t0.Add(-150*time.Minute))
	r.hub.addIn("octo-work", "3", "northwind/app", "mention", t0.Add(-time.Hour))
	r.tick(t)
	if got := fmt.Sprint(keys(r.take())); got != "[octo-work:3]" {
		t.Fatalf("first tick published %s", got)
	}

	r.hub.mu.Lock()
	r.hub.authors["1"] = "octo-work"
	r.hub.mu.Unlock()
	r.now = t0.Add(5 * time.Minute)
	r.tick(t)
	if got := fmt.Sprint(keys(r.take())); got != "[octo-work:1]" {
		t.Fatalf("unchanged inbox: published %s, want the thread whose author is now readable", got)
	}

	r.now = t0.Add(5 * time.Hour)
	r.tick(t)
	if got := r.take(); len(got) != 0 {
		t.Fatalf("published %v", keys(got))
	}
	var st state
	_ = json.Unmarshal([]byte(r.kv[stateGroup+"/octo-work"]), &st)
	if st.Floor.Before(t0.Add(-2 * time.Hour)) {
		t.Errorf("floor %v is still held by a thread unreadable for over %v", st.Floor, holdUndecided)
	}
}

func TestParseScope(t *testing.T) {
	if sc := ParseScope("  "); !sc.Allows("anyone", "any/repo") {
		t.Error("an empty scope must allow everything")
	}
	// A login's patterns limit only the owners they name; "*" is every login.
	sc := ParseScope(" octo-work = contoso/eval-* , contoso/web ; Octo-Ops=ops/* ; *=fabrikam/grade-* ")
	for _, c := range []struct {
		account, repo string
		want          bool
	}{
		{"octo-work", "contoso/eval-api", true},
		{"octo-work", "CONTOSO/Eval-Web", true},
		{"octo-work", "contoso/web", true},
		{"octo-work", "contoso/billing", false},
		{"octo-work", "northwind/app", true}, // an owner its patterns don't name
		{"octo-ops", "ops/infra", true},
		{"octo-ops", "contoso/billing", true},     // contoso is limited for octo-work only
		{"octo-user", "contoso/billing", true},    // a login with no patterns of its own
		{"octo-user", "fabrikam/grade-api", true}, // "*" applies to every login
		{"octo-user", "fabrikam/payroll", false},
		{"octo-work", "fabrikam/payroll", false},
	} {
		if got := sc.Allows(c.account, c.repo); got != c.want {
			t.Errorf("Allows(%q, %q) = %v, want %v", c.account, c.repo, got, c.want)
		}
	}
	// Names is a plain match: an owner no pattern names is not named.
	for _, c := range []struct {
		account, repo string
		want          bool
	}{
		{"Octo-Work", "Contoso/Eval-API", true},
		{"octo-work", "contoso/billing", false},
		{"octo-work", "northwind/app", false},
		{"octo-user", "fabrikam/grade-x", true},
		{"octo-user", "contoso/web", false},
	} {
		if got := sc.Names(c.account, c.repo); got != c.want {
			t.Errorf("Names(%q, %q) = %v, want %v", c.account, c.repo, got, c.want)
		}
	}
	if (Scope)(nil).Names("anyone", "any/repo") {
		t.Error("a nil scope must name nothing")
	}
}
