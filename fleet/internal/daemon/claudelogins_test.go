package daemon

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/hostctl"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

func newLoginFleet(t *testing.T) *tokenFleet {
	r := newTokenFleet(t, config.ClaudeTokens{Required: true, Pool: true})
	r.cfg.Home, r.cfg.EnvFile = t.TempDir(), filepath.Join(r.cfg.StateDir, ".env")
	if err := os.WriteFile(r.cfg.EnvFile, []byte("O=own-o\nT3=own-3\nT5=own-5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *tokenFleet) render(t *testing.T) {
	t.Helper()
	if out, err := r.Render(); err != nil || strings.Contains(out, madeUpMark) {
		t.Fatalf("%s %v", out, err)
	}
}

func (r *tokenFleet) rendered(t *testing.T, agent string) string {
	t.Helper()
	v, err := hostctl.RenderedLogin(r.cfg, agent)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func (r *tokenFleet) refuses(t *testing.T, login, agent string, status int, why string) {
	t.Helper()
	err := r.GiveClaudeToken(login, agent, "op@example.com", time.Now())
	var no *ClaudeTokenError
	if !errors.As(err, &no) || no.Status != status || !strings.Contains(no.Text, why) {
		t.Errorf("%s to %s: %v, want %d %s", login, agent, err, status, why)
	}
}

// told is what is in a person's inbox that has the words.
func (r *tokenFleet) told(t *testing.T, who string, words ...string) bool {
	t.Helper()
	ls, err := r.db.InboxOf(who, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range ls {
		if strings.Contains(l.Text, madeUpMark) {
			t.Errorf("a value is in a message: %s", l.Text)
		}
		all := true
		for _, w := range words {
			all = all && strings.Contains(l.Text, w)
		}
		if all {
			return true
		}
	}
	return false
}

func TestATokenIsTheLoginOfOneAgent(t *testing.T) {
	r, now := newLoginFleet(t), time.Now()
	r.put(t, "asha@example.com", true, now)
	r.put(t, "bela@example.com", true, now)
	r.put(t, "carl@example.com", false, now)
	r.refuses(t, "nobody@example.com", "agent-03", http.StatusNotFound, "no token")
	r.refuses(t, "asha@example.com", "agent-99", http.StatusBadRequest, "no agent")
	r.refuses(t, "carl@example.com", "agent-03", http.StatusConflict, "was not told")
	if err := r.GiveClaudeToken("Asha@example.com", "agent-03", "op@example.com", now); err != nil {
		t.Fatal(err)
	}
	if err := r.GiveClaudeToken("asha@example.com", "agent-03", "op@example.com", now); err != nil {
		t.Errorf("the same again: %v", err)
	}
	r.refuses(t, "asha@example.com", "agent-05", http.StatusConflict, "serves one agent")
	r.refuses(t, "bela@example.com", "agent-03", http.StatusConflict, "take that back first")
	if st, err := os.Stat(filepath.Join(hostctl.LoginDir(r.cfg), "agent-03")); err != nil || st.Mode().Perm() != 0o600 {
		t.Errorf("%v %v", st, err)
	}
	row := func() ClaudeTokenRow {
		l, err := r.ClaudeTokenList(now)
		if err != nil {
			t.Fatal(err)
		}
		return l.Tokens[0]
	}
	if got := row(); got.Agent != "agent-03" || !got.AgentWaits {
		t.Errorf("before the render: %+v", got)
	}
	if r.AgentLogin("agent-03", "own-3") != "own-3" {
		t.Error("its windows are read with a login it does not have yet")
	}
	r.render(t)
	if got := row(); got.Agent != "agent-03" || got.AgentWaits {
		t.Errorf("after the render: %+v", got)
	}
	if r.rendered(t, "agent-03") != madeUpToken("asha") || r.rendered(t, "agent-05") != "own-5" {
		t.Error("the render has other logins")
	}
	if r.AgentLogin("agent-03", "own-3") != madeUpToken("asha") || r.AgentLogin("agent-05", "own-5") != "own-5" {
		t.Error("the windows are read with other logins")
	}
	if us, _ := r.db.ClaudeTokenUses("asha@example.com", 1); len(us) != 1 || us[0].Task != "agent-03" || us[0].Via != viaAgent {
		t.Errorf("uses %+v", us)
	}
	// It never goes into the devpod of somebody else.
	for _, a := range r.devpodRooms(func(string) string { return "x" }) {
		if a.Name == "agent-03" {
			t.Error("devpods get the account of an agent that has a person's token")
		}
	}

	if agent, err := r.TakeClaudeToken("asha@example.com", "op@example.com"); err != nil || agent != "agent-03" {
		t.Errorf("%s %v", agent, err)
	}
	r.render(t)
	if r.rendered(t, "agent-03") != "own-3" {
		t.Error("taken back, and still rendered")
	}
}

// A new agent needs no login of its own in the env file.
func TestANewAgentStartsOnAPersonsToken(t *testing.T) {
	r := newLoginFleet(t)
	if err := os.WriteFile(r.cfg.EnvFile, []byte("O=own-o\nT3=own-3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Render(); err == nil || !strings.Contains(err.Error(), "T5") {
		t.Errorf("rendered without a login: %v", err)
	}
	r.put(t, "asha@example.com", true, time.Now())
	if err := r.GiveClaudeToken("asha@example.com", "agent-05", "op@example.com", time.Now()); err != nil {
		t.Fatal(err)
	}
	r.render(t)
	if r.rendered(t, "agent-05") != madeUpToken("asha") {
		t.Error("it does not have the token")
	}
}

func TestATokenThatChangesUnderAnAgent(t *testing.T) {
	r, now := newLoginFleet(t), time.Now()
	give := func(login, agent string) {
		t.Helper()
		if err := r.GiveClaudeToken(login, agent, "op@example.com", now); err != nil {
			t.Fatal(err)
		}
	}
	r.put(t, "asha@example.com", true, now)
	give("asha@example.com", "agent-03")
	r.render(t)
	next := strings.Replace(madeUpToken("asha"), "asha", "next", 1)
	if _, err := r.PutClaudeToken(context.Background(), "asha@example.com", next, "", true, now); err != nil {
		t.Fatal(err)
	}
	if v, _ := hostctl.GivenLogin(r.cfg, "agent-03"); v != next || !r.told(t, "op@example.com", "asha@example.com", "agent-03", "new Claude token") {
		t.Error("replaced: the agent does not get the new one, or nobody is told")
	}
	if _, err := r.PutClaudeToken(context.Background(), "asha@example.com", next, "", false, now); err != nil { // not told
		t.Fatal(err)
	}
	if r.PersonsLogin("agent-03") || !r.told(t, "op@example.com", "agent-03 does not get") {
		t.Error("the token of somebody who was not told is still given")
	}

	r.put(t, "asha@example.com", true, now)
	r.refuses(t, "asha@example.com", "agent-05", http.StatusConflict, "agent-03") // whose container has it until the next render
	r.render(t)
	give("asha@example.com", "agent-05")
	if err := r.RemoveClaudeToken(context.Background(), "asha@example.com", "eve@example.com"); err != nil {
		t.Fatal(err)
	}
	if r.PersonsLogin("agent-05") || !r.told(t, "op@example.com", "removed by eve@example.com", "agent-05") || !r.told(t, "eve@example.com", "agent-05") {
		t.Error("removed: still given, or not told")
	}
	if ls, err := r.db.ClaudeLogins(); err != nil || len(ls) != 0 {
		t.Errorf("%v %v", ls, err)
	}
}

func TestFleetdSettlesTheLoginsAsItStarts(t *testing.T) {
	r, now := newLoginFleet(t), time.Now()
	r.put(t, "asha@example.com", true, now)
	if err := r.GiveClaudeToken("asha@example.com", "agent-03", "op@example.com", now); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(hostctl.GiveLogin(r.cfg, "agent-03", ""), hostctl.GiveLogin(r.cfg, "agent-05", "nobody's")); err != nil {
		t.Fatal(err)
	}
	r.SetClaudeTokens(r.a)
	if !r.PersonsLogin("agent-03") || r.PersonsLogin("agent-05") {
		t.Error("the files do not follow the ledger")
	}
	dir, _ := os.Stat(hostctl.LoginDir(r.cfg))
	r.SetClaudeTokens(r.a)
	if again, _ := os.Stat(hostctl.LoginDir(r.cfg)); !again.ModTime().Equal(dir.ModTime()) {
		t.Error("a start that changes nothing asks for a render")
	}
	was := r.cfg.ClaudeTokens
	for name, c := range map[string]*config.ClaudeTokens{"switched off": nil, "another organization": {Orgs: []string{"org-another"}}} {
		r.cfg.ClaudeTokens = c
		r.SetClaudeTokens(r.a)
		if r.PersonsLogin("agent-03") {
			t.Errorf("%s: still given", name)
		}
		r.cfg.ClaudeTokens = was
		r.SetClaudeTokens(r.a)
		if !r.PersonsLogin("agent-03") {
			t.Errorf("%s, and back: not given", name)
		}
	}
	a := r.cfg.Agents["agent-05"]
	a.Account = "agent-03"
	r.cfg.Agents["agent-05"] = a
	r.put(t, "bela@example.com", true, now)
	r.refuses(t, "bela@example.com", "agent-05", http.StatusConflict, "account of its own")
	a.Account, a.Sandbox = "agent-05", true
	r.cfg.Agents["agent-05"] = a
	r.refuses(t, "bela@example.com", "agent-05", http.StatusConflict, "sandbox")
}

// leftOut gives agent-05, which has no login of its own, asha's token, renders it and takes the token away again.
func leftOut(t *testing.T, before func(r *tokenFleet)) *tokenFleet {
	t.Helper()
	r := newLoginFleet(t)
	if err := os.WriteFile(r.cfg.EnvFile, []byte("O=own-o\nT3=own-3\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.put(t, "asha@example.com", true, t0)
	if err := r.GiveClaudeToken("asha@example.com", "agent-05", "op@example.com", t0); err != nil {
		t.Fatal(err)
	}
	r.render(t)
	r.checkLeftOut(t0)
	if !r.deadLogin("agent-05").Since().IsZero() {
		t.Fatal("signed out with a token")
	}
	if before != nil {
		before(r)
	}
	if err := r.RemoveClaudeToken(context.Background(), "asha@example.com", "eve@example.com"); err != nil {
		t.Fatal(err)
	}
	return r
}

// A token that is taken away must not keep the others from being rendered.
func TestAnAgentWhoseTokenIsTakenAwayIsLeftOut(t *testing.T) {
	r := leftOut(t, nil)
	if !r.told(t, "op@example.com", "agent-05", "no other login", "no new tasks") {
		t.Error("the admin is not told")
	}
	if signedRow(t, r.Fleet, "agent-05").SignedOut.IsZero() || !signedRow(t, r.Fleet, "agent-03").SignedOut.IsZero() {
		t.Error("agent-05 is to show as signed out, and it alone")
	}
	if err := r.Assign(t.Context(), "agent-05", "T1", "ram@example.com", "", t0); !errors.Is(err, ErrConflict) {
		t.Errorf("it gets a task: %v", err)
	}
	out, err := r.Render()
	if err != nil || strings.Contains(out, madeUpMark) || !strings.Contains(out, "agent-05: LEFT OUT") || strings.Contains(out, "agent-03: LEFT OUT") {
		t.Fatalf("%s %v", out, err)
	}
	if r.rendered(t, "agent-03") != "own-3" || r.rendered(t, "agent-05") != "" {
		t.Error("the others are not rendered, or it is")
	}

	// fleetd started anew knows it still.
	f, err := New(r.cfg, r.db, r.box, r.push, r.notify)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(f.Shutdown)
	if f.deadLogin("agent-05").Gone.IsZero() {
		t.Error("forgotten by a restart")
	}

	// A login of its own lets it back once it is rendered, not before.
	if err := os.WriteFile(r.cfg.EnvFile, []byte("O=own-o\nT3=own-3\nT5=own-5\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.checkLeftOut(t0.Add(time.Minute))
	if r.deadLogin("agent-05").Gone.IsZero() {
		t.Error("let go before the render")
	}
	r.render(t)
	r.checkLeftOut(t0.Add(2 * time.Minute))
	if !signedRow(t, r.Fleet, "agent-05").SignedOut.IsZero() || r.rendered(t, "agent-05") != "own-5" {
		t.Error("it has a login, and is still held")
	}
	if err := r.Assign(t.Context(), "agent-05", "T1", "ram@example.com", "", t0.Add(3*time.Minute)); err != nil {
		t.Error(err)
	}
}

// Another person's token lets it back as well.
func TestALeftOutAgentGetsAnothersToken(t *testing.T) {
	r := leftOut(t, nil)
	if _, err := r.Render(); err != nil {
		t.Fatal(err)
	}
	r.put(t, "bela@example.com", true, t0)
	if err := r.GiveClaudeToken("bela@example.com", "agent-05", "op@example.com", t0); err != nil {
		t.Fatal(err)
	}
	r.render(t)
	r.checkLeftOut(t0)
	if !r.deadLogin("agent-05").Since().IsZero() || r.rendered(t, "agent-05") != madeUpToken("bela") {
		t.Error("still left out")
	}
}

// What runs on it goes on: its container has the token yet, and nothing takes the task away.
func TestATokenTakenAwayWhileATaskRunsOnItsAgent(t *testing.T) {
	r := leftOut(t, func(r *tokenFleet) {
		if err := r.Assign(t.Context(), "agent-05", "T1", "ram@example.com", "", t0); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := r.Render(); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		r.Tick(t.Context(), t0.Add(time.Duration(i+1)*time.Minute))
	}
	row := signedRow(t, r.Fleet, "agent-05")
	if row.Task != "T1" || row.SignedOut.IsZero() {
		t.Errorf("%+v", row)
	}
	if err := r.Assign(t.Context(), "agent-05", "T2", "ram@example.com", "", t0.Add(5*time.Minute)); !errors.Is(err, ErrConflict) {
		t.Errorf("it gets another task: %v", err)
	}
}

// One token serves one agent whatever name it is stored under: the value counts.
func TestTheSameTokenIsNotTheLoginOfTwoAgents(t *testing.T) {
	r, now := newLoginFleet(t), time.Now()
	same := madeUpToken("same")
	put := func(login, value string) {
		t.Helper()
		if _, err := r.PutClaudeToken(context.Background(), login, value, login, true, now); err != nil {
			t.Fatal(err)
		}
	}
	env := func(o, t3 string) {
		t.Helper()
		if err := os.WriteFile(r.cfg.EnvFile, []byte("O="+o+"\nT3="+t3+"\nT5=own-5\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	refused := func(why string) {
		t.Helper()
		err := r.GiveClaudeToken("bela@example.com", "agent-05", "op@example.com", now)
		var no *ClaudeTokenError
		if !errors.As(err, &no) || no.Status != http.StatusConflict || !strings.Contains(no.Text, why) || strings.Contains(no.Text, madeUpMark) {
			t.Errorf("%v, want a conflict with %s", err, why)
		}
		if v, _ := hostctl.GivenLogin(r.cfg, "agent-05"); v != "" {
			t.Error("agent-05 has it all the same")
		}
		if ls, _ := r.db.ClaudeLogins(); slices.ContainsFunc(ls, func(l ledger.ClaudeLogin) bool { return l.Agent == "agent-05" }) {
			t.Error("the ledger says agent-05 has it")
		}
	}
	put("bela@example.com", same)

	env("own-o", same)
	refused("agent-03") // its own token_env
	r.render(t)
	env("own-o", "own-3")
	refused("agent-03") // rendered, and no more in the env file
	r.render(t)
	env(same, "own-3")
	refused(r.cfg.Orchestrator.Name)
	env("own-o", "own-3")
	put("asha@example.com", same)
	if err := r.GiveClaudeToken("asha@example.com", "agent-03", "op@example.com", now); err != nil {
		t.Fatal(err)
	}
	refused("agent-03") // given, not rendered yet

	if err := os.Rename(r.cfg.EnvFile, r.cfg.EnvFile+".away"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(r.cfg.EnvFile, 0o700); err != nil {
		t.Fatal(err)
	}
	r.refuses(t, "bela@example.com", "agent-05", http.StatusServiceUnavailable, "agents' logins") // it cannot be looked at
	if err := errors.Join(os.Remove(r.cfg.EnvFile), os.Rename(r.cfg.EnvFile+".away", r.cfg.EnvFile)); err != nil {
		t.Fatal(err)
	}

	// Its own token_env is no other agent's.
	put("bela@example.com", madeUpToken("bela"))
	env("own-o", "own-3")
	if err := os.WriteFile(r.cfg.EnvFile, []byte("O=own-o\nT3=own-3\nT5="+madeUpToken("bela")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := r.GiveClaudeToken("bela@example.com", "agent-05", "op@example.com", now); err != nil {
		t.Fatal(err)
	}

	// Nor by a new token in place of the one an agent has.
	put("bela@example.com", same)
	if v, _ := hostctl.GivenLogin(r.cfg, "agent-05"); v != "" || !r.told(t, "op@example.com", "bela@example.com", "agent-05 does not get", "agent-03") {
		t.Error("replaced by the token of agent-03: agent-05 has it, or nobody is told")
	}
	if ls, err := r.db.ClaudeLogins(); err != nil || len(ls) != 1 || ls[0].Agent != "agent-03" {
		t.Errorf("%+v %v", ls, err)
	}
}

// A fleet may have no env file, as fleetd starts without one, and nothing
// rendered yet: neither holds a token. One that is there and cannot be read may.
func TestATokenIsGivenWithoutAnEnvFile(t *testing.T) {
	r, now := newLoginFleet(t), time.Now()
	same := madeUpToken("same")
	for _, login := range []string{"asha@example.com", "bela@example.com"} {
		if _, err := r.PutClaudeToken(context.Background(), login, same, login, true, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(os.Remove(r.cfg.EnvFile), os.Mkdir(r.cfg.EnvFile, 0o700)); err != nil { // there, and no file to read
		t.Fatal(err)
	}
	r.refuses(t, "asha@example.com", "agent-03", http.StatusServiceUnavailable, "agents' logins")
	if v, err := hostctl.GivenLogin(r.cfg, "agent-03"); v != "" || err != nil {
		t.Errorf("agent-03 has it all the same, or %v", err)
	}
	if err := os.Remove(r.cfg.EnvFile); err != nil {
		t.Fatal(err)
	}
	if err := r.GiveClaudeToken("asha@example.com", "agent-03", "op@example.com", now); err != nil {
		t.Fatalf("no env file: %v", err)
	}
	r.refuses(t, "bela@example.com", "agent-05", http.StatusConflict, "agent-03") // the other places are still looked in
}

// unread puts a folder where a file is or would be, there and not to be read, until back is called.
func unread(t *testing.T, file string) (back func()) {
	t.Helper()
	err := os.Rename(file, file+".away")
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err = errors.Join(err, os.Mkdir(file, 0o700)); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		if err := errors.Join(os.Remove(file), os.Rename(file+".away", file)); err != nil {
			t.Fatal(err)
		}
	}
}

// A new token that cannot be compared now takes nothing away: the agent keeps
// the login it has, and gets the new one only once it was compared.
func TestANewTokenThatCannotBeComparedTakesNoLoginAway(t *testing.T) {
	r, now := newLoginFleet(t), time.Now()
	r.put(t, "asha@example.com", true, now)
	if err := r.GiveClaudeToken("asha@example.com", "agent-03", "op@example.com", now); err != nil {
		t.Fatal(err)
	}
	r.render(t)
	keeps := func(value, why string) {
		t.Helper()
		if v, err := hostctl.GivenLogin(r.cfg, "agent-03"); v != value || err != nil {
			t.Errorf("%s: agent-03 has another login, or none: %v", why, err)
		}
		if ls, err := r.db.ClaudeLogins(); err != nil || len(ls) != 1 || ls[0].Agent != "agent-03" || ls[0].Login != "asha@example.com" {
			t.Errorf("%s: %+v %v", why, ls, err)
		}
	}
	was, next := madeUpToken("asha"), madeUpToken("next")
	back := unread(t, r.cfg.EnvFile)
	if _, err := r.PutClaudeToken(context.Background(), "asha@example.com", next, "", true, now); err != nil {
		t.Fatal(err)
	}
	keeps(was, "replaced")
	if !r.told(t, "op@example.com", "asha@example.com", "agent-03 keeps", "`fleetctl claude-tokens use asha@example.com agent-03`") {
		t.Error("the admin is not told what to do")
	}
	r.SetClaudeTokens(r.a) // a start compares it too
	keeps(was, "started, and still not to be read")
	back()
	if err := r.GiveClaudeToken("asha@example.com", "agent-03", "op@example.com", now); err != nil {
		t.Fatal(err)
	}
	keeps(next, "given again")
}

// What an agent or the orchestrator was rendered with may be the same token: it is not passed over when it cannot be read.
func TestARenderedLoginThatCannotBeReadIsNoOtherLogin(t *testing.T) {
	r, now := newLoginFleet(t), time.Now()
	r.put(t, "asha@example.com", true, now)
	r.render(t)
	for _, n := range []string{"agent-03", r.cfg.Orchestrator.Container} {
		back := unread(t, filepath.Join(hostctl.RenderDir(r.cfg), "agents", n+".env"))
		r.refuses(t, "asha@example.com", "agent-05", http.StatusServiceUnavailable, "agents' logins")
		back()
	}
	if err := os.RemoveAll(hostctl.RenderDir(r.cfg)); err != nil { // nothing rendered yet
		t.Fatal(err)
	}
	if err := r.GiveClaudeToken("asha@example.com", "agent-05", "op@example.com", now); err != nil {
		t.Fatal(err)
	}
}

// A token whose use cannot be recorded takes no working login away: the agent keeps the one before, and the admin hears what to do.
func TestANewTokenWhoseUseCannotBeRecordedTakesNoLoginAway(t *testing.T) {
	r, now := newLoginFleet(t), time.Now()
	r.put(t, "asha@example.com", true, now)
	if err := r.GiveClaudeToken("asha@example.com", "agent-03", "op@example.com", now); err != nil {
		t.Fatal(err)
	}
	r.render(t)
	raw, err := sql.Open("sqlite", filepath.Join(r.cfg.StateDir, "fleet.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`CREATE TRIGGER uses_down BEFORE INSERT ON claude_token_uses BEGIN SELECT RAISE(FAIL, 'database or disk is full'); END`); err != nil {
		t.Fatal(err)
	}
	if _, err := r.PutClaudeToken(context.Background(), "asha@example.com", madeUpToken("next"), "", true, now); err != nil {
		t.Fatal(err)
	}
	if v, err := hostctl.GivenLogin(r.cfg, "agent-03"); v != madeUpToken("asha") || err != nil {
		t.Errorf("agent-03 has another login, or none: %v", err)
	}
	if ls, err := r.db.ClaudeLogins(); err != nil || len(ls) != 1 || ls[0].Agent != "agent-03" {
		t.Errorf("%+v %v", ls, err)
	}
	r.checkLeftOut(now)
	if !r.deadLogin("agent-03").Since().IsZero() {
		t.Error("agent-03 is signed out")
	}
	if !r.told(t, "op@example.com", "asha@example.com", "agent-03 keeps the one before", "`fleetctl claude-tokens use asha@example.com agent-03`") {
		t.Error("the admin is not told what to do")
	}
}

// A start that cannot give an agent its person's token tells the admin who gave it, not the log alone.
func TestAStartThatCannotGiveALoginTellsWhoGaveIt(t *testing.T) {
	r, now := newLoginFleet(t), time.Now()
	r.put(t, "asha@example.com", true, now)
	if err := r.GiveClaudeToken("asha@example.com", "agent-03", "op@example.com", now); err != nil {
		t.Fatal(err)
	}
	r.render(t)
	const started = "As fleetd started"

	back := unread(t, r.cfg.EnvFile) // it cannot be compared
	r.SetClaudeTokens(r.a)
	back()
	if !r.told(t, "op@example.com", started, "asha@example.com", "agent-03", "agents' logins") {
		t.Error("an unreadable env file: nobody is told")
	}

	// asha's new token cannot be compared, so agent-03 keeps the one before; then bela gives the same token to agent-05.
	next := madeUpToken("next")
	back = unread(t, r.cfg.EnvFile)
	if _, err := r.PutClaudeToken(context.Background(), "asha@example.com", next, "", true, now); err != nil {
		t.Fatal(err)
	}
	back()
	if _, err := r.PutClaudeToken(context.Background(), "bela@example.com", next, "bela@example.com", true, now); err != nil {
		t.Fatal(err)
	}
	if err := r.GiveClaudeToken("bela@example.com", "agent-05", "ed@example.com", now); err != nil {
		t.Fatal(err)
	}
	r.render(t)
	r.SetClaudeTokens(r.a)
	if v, _ := hostctl.GivenLogin(r.cfg, "agent-03"); v != madeUpToken("asha") {
		t.Error("agent-03 does not keep the one before")
	}
	if !r.told(t, "op@example.com", started, "asha@example.com", "agent-03", "agent-05 logs in with the same token") {
		t.Error("a conflict at the start: the admin who gave asha's token is not told")
	}
}

// A start that takes a person's token from its agent, as it may not log in with it any more, tells the admin who gave it, once.
func TestAStartThatTakesALoginAwayTellsWhoGaveIt(t *testing.T) {
	r, now := newLoginFleet(t), time.Now()
	r.put(t, "asha@example.com", true, now)
	if err := r.GiveClaudeToken("asha@example.com", "agent-03", "op@example.com", now); err != nil {
		t.Fatal(err)
	}
	r.render(t)
	count := func() int {
		t.Helper()
		ls, err := r.db.InboxOf("op@example.com", 0)
		if err != nil {
			t.Fatal(err)
		}
		n := 0
		for _, l := range ls {
			if strings.Contains(l.Text, "As fleetd started, agent-03 stopped logging in with the Claude token of asha@example.com") {
				n++
			}
		}
		return n
	}
	was := r.cfg.ClaudeTokens
	r.cfg.ClaudeTokens = &config.ClaudeTokens{Required: true, Pool: true, Orgs: []string{"org-another"}}
	r.SetClaudeTokens(r.a)
	if r.PersonsLogin("agent-03") {
		t.Error("still given")
	}
	if count() != 1 || !r.told(t, "op@example.com", "agent-03 stopped logging in", "claude_tokens.orgs") {
		t.Errorf("told %d times, want once with why", count())
	}
	r.SetClaudeTokens(r.a) // nothing more is taken away
	if count() != 1 {
		t.Errorf("a second start told it again: %d", count())
	}
	r.cfg.ClaudeTokens = was
	r.SetClaudeTokens(r.a)
	if !r.PersonsLogin("agent-03") || count() != 1 {
		t.Errorf("back: given %v, told %d", r.PersonsLogin("agent-03"), count())
	}
}
