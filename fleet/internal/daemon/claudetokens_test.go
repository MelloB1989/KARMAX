package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/quotaprobe"
)

func madeUpToken(who string) string {
	return "sk-ant-" + "oat01-made-up-" + who + strings.Repeat("-Zq7", 8)
}

const madeUpMark = "-Zq7-Zq7"

// anthropic answers as it is told to, and never the real one.
type anthropic struct {
	mu    sync.Mutex
	err   error
	r     quotaprobe.Reading
	asked []string
}

func (a *anthropic) Read(_ context.Context, tok string) (quotaprobe.Reading, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, tok)
	return a.r, a.err
}

func (a *anthropic) says(err error) { a.mu.Lock(); a.err = err; a.mu.Unlock() }
func (a *anthropic) count() int     { a.mu.Lock(); defer a.mu.Unlock(); return len(a.asked) }

type tokenFleet struct {
	*Fleet
	a    *anthropic
	mu   sync.Mutex
	said strings.Builder
}

func newTokenFleet(t *testing.T, c config.ClaudeTokens) *tokenFleet {
	f, _, _ := newFleet(t)
	r := &tokenFleet{Fleet: f, a: &anthropic{r: quotaprobe.Reading{Status: 200, Org: "org-company"}}}
	f.cfg.ClaudeTokens = &c
	f.SetClaudeTokens(r.a)
	f.Log = func(format string, args ...any) {
		r.mu.Lock()
		defer r.mu.Unlock()
		fmt.Fprintf(&r.said, format+"\n", args...)
	}
	t.Cleanup(func() {
		r.mu.Lock()
		defer r.mu.Unlock()
		if strings.Contains(r.said.String(), madeUpMark) {
			t.Errorf("a value is in the log:\n%s", r.said.String())
		}
	})
	return r
}

func (r *tokenFleet) put(t *testing.T, login string, told bool, now time.Time) {
	t.Helper()
	if _, err := r.PutClaudeToken(context.Background(), login, madeUpToken(login[:4]), login, told, now); err != nil {
		t.Fatal(err)
	}
}

func (r *tokenFleet) state(t *testing.T, login string, now time.Time) string {
	t.Helper()
	i, err := r.ClaudeTokenOf(login, now)
	if err != nil {
		t.Fatal(err)
	}
	return i.State
}

func (r *tokenFleet) check(now time.Time) {
	r.checkClaudeTokens(now)
	r.ctokens.wg.Wait()
}

func TestAClaudeTokenIsKeptAndNeverSaid(t *testing.T) {
	r := newTokenFleet(t, config.ClaudeTokens{Required: true})
	r.put(t, "Asha@example.com", false, t0)
	r.put(t, "bela@example.com", false, t0)
	v, _, err := r.openClaudeToken("asha@example.com", "T1", viaDevpod, t0)
	if err != nil || v != madeUpToken("Asha") {
		t.Fatalf("opened: %v", err)
	}
	us, err := r.db.ClaudeTokenUses("ASHA@example.com", 5)
	if err != nil || len(us) != 1 || us[0] != (ledger.ClaudeTokenUse{At: t0.UTC(), Login: "asha@example.com", Task: "T1", Via: viaDevpod}) {
		t.Errorf("uses %+v %v", us, err)
	}
	// None of the ways to a secret leads to it.
	for _, name := range []string{"asha@example.com", claudeTokenVault("asha@example.com"), "claude-token"} {
		if _, err := r.openSecret(name); err == nil {
			t.Errorf("%s is a secret", name)
		}
		if err := r.SecretGrant(name, "", "agent-03", "operator", 0, t0); err == nil {
			t.Errorf("%s was granted", name)
		}
	}
	if s, err := r.Secrets(t0); err != nil || len(s) != 0 {
		t.Errorf("secrets %v %v", s, err)
	}
	for _, in := range []string{"it is " + madeUpToken("Asha") + ".", "x=" + madeUpToken("bela")} {
		if out := r.redactSecrets(in); strings.Contains(out, madeUpMark) || !strings.Contains(out, "[secret:claude-token]") || strings.Contains(out, "example.com") {
			t.Errorf("a message goes out as %q", out)
		}
	}
	// One moved to another's row does not open.
	_, sealed, _ := r.db.ClaudeToken("asha@example.com")
	b, _, _ := r.db.ClaudeToken("bela@example.com")
	if err := r.db.PutClaudeToken(b, sealed); err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.openClaudeToken("bela@example.com", "", viaCheck, t0); err == nil {
		t.Error("asha's opens as bela's")
	}
	list, err := r.ClaudeTokenList(t0)
	if s := fmt.Sprintf("%+v", list); err != nil || len(list.Tokens) != 2 || strings.Contains(s, madeUpMark) {
		t.Errorf("%s %v", s, err)
	}
	files, _ := filepath.Glob(filepath.Join(r.cfg.StateDir, "*"))
	for _, p := range files {
		if b, _ := os.ReadFile(p); bytes.Contains(b, []byte(madeUpMark)) {
			t.Errorf("a value is in %s", p)
		}
	}
	// What a client reports is an address or nothing.
	for in, want := range map[string]string{"x@example.com": "x@example.com", madeUpToken("x"): "", madeUpToken("x") + "@example.com": "", "a\nb@example.com": "", strings.Repeat("a", 99) + "@example.com": ""} {
		r.ctokens.tries = nil
		if i, err := r.PutClaudeToken(context.Background(), "carl@example.com", madeUpToken("carl"), in, false, t0); err != nil || i.Account != want {
			t.Errorf("%q: %q %v", in, i.Account, err)
		}
	}
}

func TestTheStatesOfAClaudeToken(t *testing.T) {
	r := newTokenFleet(t, config.ClaudeTokens{Required: true})
	who := "asha@example.com"
	r.put(t, who, false, t0)
	day := 24 * time.Hour
	for at, want := range map[time.Duration]string{0: ClaudeTokenOK, 335*day - 1: ClaudeTokenOK, 335 * day: ClaudeTokenEndsNow, 365*day - 1: ClaudeTokenEndsNow, 365 * day: ClaudeTokenEnded} {
		if got := r.state(t, who, t0.Add(at)); got != want {
			t.Errorf("after %s: %s, want %s", at, got, want)
		}
	}
	n := r.a.count()
	r.check(t0.Add(time.Hour))
	if r.a.count() != n {
		t.Error("checked before it was due")
	}
	at := t0.Add(7 * time.Hour)
	r.a.says(errors.New("unreachable")) // no answer is no refusal
	r.check(at)
	r.a.says(fmt.Errorf("%w (HTTP 401)", quotaprobe.ErrDenied))
	at = at.Add(claudeTokenAgain)
	r.check(at)
	if got := r.state(t, who, at); got != ClaudeTokenOK {
		t.Errorf("one refusal: %s", got)
	}
	at = at.Add(claudeTokenConfirm)
	r.check(at)
	if got := r.state(t, who, at); got != ClaudeTokenRefused || r.ownToken(who) != devpods.OwnNo {
		t.Errorf("two refusals: %s", got)
	}
	n = r.a.count()
	if r.check(at.Add(claudeTokenAgain - time.Second)); r.a.count() != n {
		t.Error("checked too soon")
	}
	r.a.says(nil) // Anthropic takes it again: a check finds that soon
	at = at.Add(claudeTokenAgain)
	r.check(at)
	if got := r.state(t, who, at); got != ClaudeTokenOK {
		t.Errorf("taken again: %s", got)
	}
	n = r.a.count()
	r.doubtClaudeToken(who) // a turn failed on it
	r.check(at.Add(time.Second))
	if r.a.count() != n+1 {
		t.Error("a doubted token is not checked")
	}
	r.check(t0.Add(366 * day))
	if r.a.count() != n+1 {
		t.Error("an ended token is checked")
	}
}

func TestTheOrganizationOfAClaudeToken(t *testing.T) {
	r := newTokenFleet(t, config.ClaudeTokens{Required: true})
	who, now := "asha@example.com", time.Now()
	r.a.r.Org = "org-private"
	r.put(t, who, false, now) // taken while no organization is named
	r.cfg.ClaudeTokens.Orgs = []string{"ORG-company"}
	if r.state(t, who, now) != ClaudeTokenRefused || r.ownToken(who) != devpods.OwnNo || r.devpodToken(who) != "" {
		t.Error("a private account's token is used once the organization is named")
	}
	_, err := r.PutClaudeToken(context.Background(), who, madeUpToken("asha"), who, false, now)
	var no *ClaudeTokenError
	if !errors.As(err, &no) || no.Code != "wrong_account" {
		t.Errorf("a private account's: %v", err)
	}
	r.a.r.Org = "org-company"
	r.put(t, who, false, now)
	if r.state(t, who, now) != ClaudeTokenOK || r.ownToken(who) != devpods.OwnYes {
		t.Error("the company's is not taken")
	}

	// A later check that finds another organization refuses it, one that finds none changes nothing.
	at := now.Add(claudeTokenEvery)
	r.a.r.Org = ""
	r.check(at)
	if got := r.state(t, who, at); got != ClaudeTokenOK {
		t.Errorf("an answer without an organization: %s", got)
	}
	r.a.r.Org = "org-private"
	for range 2 {
		at = at.Add(claudeTokenAgain)
		r.check(at)
	}
	if got := r.state(t, who, at); got != ClaudeTokenRefused || r.ownToken(who) != devpods.OwnNo {
		t.Errorf("another organization at a later check: %s", got)
	}

	// One that was taken without an organization is checked at once, and not used before.
	r.cfg.ClaudeTokens.Orgs, r.a.r.Org, r.ctokens.tries = nil, "", nil
	r.put(t, "bela@example.com", false, now)
	r.cfg.ClaudeTokens.Orgs, r.a.r.Org = []string{"org-company"}, "org-company"
	if r.ownToken("bela@example.com") != devpods.OwnNo {
		t.Error("used without a known organization")
	}
	r.check(now.Add(time.Second))
	if r.ownToken("bela@example.com") != devpods.OwnYes {
		t.Error("not checked")
	}

	// Once it is refused it is asked about like any other that was, not at every tick.
	r.cfg.ClaudeTokens.Orgs, r.a.r.Org, r.ctokens.tries = nil, "", nil
	r.put(t, "chandra@example.com", false, now)
	r.cfg.ClaudeTokens.Orgs = []string{"org-company"}
	r.a.says(fmt.Errorf("%w (HTTP 401)", quotaprobe.ErrDenied))
	at = now.Add(time.Second)
	for range 3 { // it is believed when it is refused again
		r.check(at)
		at = at.Add(claudeTokenConfirm)
	}
	if got := r.state(t, "chandra@example.com", at); got != ClaudeTokenRefused {
		t.Fatalf("%q", got)
	}
	r.check(at)
	n := r.a.count()
	for range 5 {
		at = at.Add(time.Second)
		r.check(at)
	}
	if got := r.a.count() - n; got != 0 {
		t.Errorf("a refused token without an organization was asked about %d times in 5 ticks", got)
	}
}

func TestAClaudeTokenRemovedMeanwhileStaysAway(t *testing.T) {
	r := newTokenFleet(t, config.ClaudeTokens{})
	who := "asha@example.com"
	r.put(t, who, false, time.Now())
	if r.ownToken(who) != devpods.OwnYes || r.devpodToken(who) != madeUpToken("asha") {
		t.Error("it does not serve its owner's devpod")
	}
	old, _, _ := r.db.ClaudeToken(who)
	r.put(t, who, false, time.Now().Add(time.Second))
	old.Refused = time.Now()
	if err := r.db.ClaudeTokenChecked(old); err != nil || r.ownToken(who) != devpods.OwnYes {
		t.Errorf("a check of the last token counts for this one: %v", err)
	}
	if err := r.RemoveClaudeToken(context.Background(), "ASHA@example.com", "op@example.com"); err != nil {
		t.Fatal(err)
	}
	if err := r.db.ClaudeTokenChecked(old); err != nil {
		t.Fatal(err)
	}
	if r.ownToken(who) != devpods.OwnNone || r.devpodToken(who) != "" {
		t.Error("it is still there")
	}
	if _, _, err := r.openClaudeToken(who, "", viaDevpod, time.Now()); !errors.Is(err, ledger.ErrNoClaudeToken) {
		t.Errorf("opened: %v", err)
	}
	r.put(t, who, false, time.Now())
	r.cfg.ClaudeTokens = nil // switched off
	if r.ownToken(who) != devpods.OwnNo || r.devpodToken(who) != "" {
		t.Error("switched off, it is still used")
	}
	r.db.Close()
	if r.ownToken(who) != devpods.OwnUnknown {
		t.Error("a ledger that cannot be read ends devpods")
	}
}
