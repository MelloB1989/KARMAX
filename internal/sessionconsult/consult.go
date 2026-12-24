package sessionconsult

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/circle"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/pkg/loopkit"
)

// Query is what someone asked the operator, and who.
type Query struct {
	Question string `json:"question"`
	Asker    string `json:"asker,omitempty"`
	// Account is the account they wrote to: whose business the question is.
	Account string `json:"account,omitempty"`
	Where   string `json:"where,omitempty"`
}

// Decider is Jev: typed questions answered in one cheap pass.
type Decider func(ctx context.Context, state any, qs loopkit.Questions) (*loopkit.Decision, error)

// Pick is a session chosen as relevant, with how sure the choice was.
type Pick struct {
	Session
	Relevance float64 `json:"relevance"`
}

// relevantAt is the Jev probability at which a session is worth reading.
const relevantAt = 0.5

// Select asks Jev which sessions bear on the question; none when Jev cannot answer.
func Select(ctx context.Context, decide Decider, q Query, list []Session, max int) ([]Pick, error) {
	if len(list) == 0 {
		return nil, nil
	}
	if decide == nil {
		return nil, errors.New("no decider to choose sessions with")
	}
	type view struct {
		Key    string    `json:"key"`
		Name   string    `json:"name,omitempty"`
		Title  string    `json:"title,omitempty"`
		Repo   string    `json:"repo,omitempty"`
		Branch string    `json:"branch,omitempty"`
		Cwd    string    `json:"cwd,omitempty"`
		Status string    `json:"status"`
		Last   time.Time `json:"last_activity"`
		Asks   []string  `json:"recent_asks,omitempty"`
	}
	views := make([]view, len(list))
	qs := loopkit.Questions{}
	for i, s := range list {
		key := fmt.Sprintf("s%d", i+1)
		views[i] = view{Key: key, Name: s.Name, Title: s.Title, Repo: s.Repo, Branch: s.Branch,
			Cwd: s.Cwd, Status: s.Status, Last: s.Last, Asks: s.Asks}
		qs[key] = loopkit.Noul(fmt.Sprintf("Would the work in session %s help answer the question, for the account it was asked on?", key)).
			When("Its repo, title or recent asks are about what the question is about, and that work belongs to the same company or account the person wrote to",
				"It is about something else, or about another company or account's business: the operator keeps his companies and accounts apart")
	}
	account := q.Account
	if strings.TrimSpace(account) == "" {
		account = "unknown: judge whose business it is by who asked and what about"
	}
	state := map[string]any{
		"question": clip(q.Question, 1500), "asker": q.Asker, "asked_on_account": account,
		"where": q.Where, "sessions": views,
	}
	d, err := decide(ctx, state, qs)
	if err != nil {
		return nil, err
	}
	var picks []Pick
	for i, s := range list {
		if p := d.Noul(fmt.Sprintf("s%d", i+1)); p >= relevantAt {
			picks = append(picks, Pick{Session: s, Relevance: p})
		}
	}
	sort.SliceStable(picks, func(i, j int) bool { return picks[i].Relevance > picks[j].Relevance })
	if max > 0 && len(picks) > max {
		picks = picks[:max]
	}
	return picks, nil
}

// Finding is what one session contributes, and where it came from.
type Finding struct {
	Session   string    `json:"session"`
	Name      string    `json:"name,omitempty"`
	Title     string    `json:"title,omitempty"`
	Repo      string    `json:"repo,omitempty"`
	Cwd       string    `json:"cwd,omitempty"`
	Status    string    `json:"status"`
	Relevance float64   `json:"relevance"`
	Via       string    `json:"via"` // "transcript" or "asked"
	From      time.Time `json:"from,omitzero"`
	To        time.Time `json:"to,omitzero"`
	Text      string    `json:"text"`
	Note      string    `json:"note,omitempty"`
}

// Excerpt is the end of what was said in a session, newest kept, within maxChars.
func Excerpt(p Pick, maxChars int) Finding {
	f := finding(p, "transcript")
	said := p.tail.Said
	var lines []string
	used := 0
	for i := len(said) - 1; i >= 0; i-- {
		who := "operator"
		if said[i].Role == "assistant" {
			who = "claude"
		}
		line := fmt.Sprintf("[%s] %s: %s", said[i].At.Format("2 Jan 15:04"), who, clip(said[i].Text, 1200))
		if used+len(line) > maxChars && len(lines) > 0 {
			break
		}
		used += len(line)
		lines = append(lines, line)
		if f.To.IsZero() {
			f.To = said[i].At
		}
		f.From = said[i].At
	}
	for i, j := 0, len(lines)-1; i < j; i, j = i+1, j-1 {
		lines[i], lines[j] = lines[j], lines[i]
	}
	f.Text = strings.Join(lines, "\n")
	if f.Text == "" {
		f.Note = "nothing readable in the end of its transcript"
	}
	return f
}

func finding(p Pick, via string) Finding {
	return Finding{Session: p.ID, Name: p.Name, Title: p.Title, Repo: p.Repo, Cwd: p.Cwd,
		Status: p.Status, Relevance: p.Relevance, Via: via}
}

// Runner runs a command in dir with stdin, returning its output.
type Runner func(ctx context.Context, dir string, env []string, name string, args []string, stdin string) (string, error)

// ErrNotIdle is a session that is working, waiting on him, or gone: it is never asked.
var ErrNotIdle = errors.New("the session is not idle")

// ErrHomeDir is a session with no directory of its own: claude never runs in the operator's home, so it is read instead.
var ErrHomeDir = errors.New("the session ran in the home directory")

// homeOrUnknown reports whether dir is empty, relative, or the operator's home, by HOME in env or the process's own.
func homeOrUnknown(dir string, env []string) bool {
	if dir == "" || !filepath.IsAbs(dir) {
		return true
	}
	dir = filepath.Clean(dir)
	homes := []string{}
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, "HOME="); ok {
			homes = append(homes, v)
		}
	}
	if h, err := os.UserHomeDir(); err == nil {
		homes = append(homes, h)
	}
	for _, h := range homes {
		if h != "" && filepath.Clean(h) == dir {
			return true
		}
	}
	return false
}

// Asker puts a question to an idle session through a forked copy with no tools.
type Asker struct {
	Binary  string        // claude
	Timeout time.Duration // 90s
	Run     Runner
	// Fresh re-reads a session's status right before asking.
	Fresh func(Session) (status string, alive bool)
}

// notInSession is what a session answers when it does not know.
const notInSession = "NOT IN THIS SESSION"

// Ask asks one idle session; the original conversation is never written to.
func (a Asker) Ask(ctx context.Context, p Pick, q Query) (Finding, error) {
	f := finding(p, "asked")
	if !p.Live || p.Status != StatusIdle {
		return f, ErrNotIdle
	}
	if a.Fresh != nil {
		if st, alive := a.Fresh(p.Session); !alive || st != StatusIdle {
			return f, ErrNotIdle
		}
	}
	env := safety.HarnessEnv()
	if homeOrUnknown(p.Cwd, env) {
		return f, ErrHomeDir
	}
	run, bin, timeout := a.Run, a.Binary, a.Timeout
	if run == nil {
		run = execRun
	}
	if bin == "" {
		bin = "claude"
	}
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out, err := run(ctx, p.Cwd, env, bin, ForkArgs(p.ID), AskPrompt(q))
	if err != nil {
		return f, err
	}
	out = strings.TrimSpace(out)
	f.To = time.Now()
	if out == "" || strings.Contains(strings.ToUpper(out), notInSession) {
		f.Note = "the session does not know"
		return f, nil
	}
	f.Text = clip(out, 2000)
	return f, nil
}

// ForkArgs resume a session as a new, unsaved copy that has no tools, no MCP servers and no hooks.
func ForkArgs(id string) []string {
	return []string{"-p", "--resume", id, "--fork-session", "--no-session-persistence",
		"--tools", "", "--strict-mcp-config", "--disable-slash-commands",
		"--settings", `{"disableAllHooks":true}`, "--output-format", "text"}
}

// AskPrompt frames the question as answer-only, with the asker's words fenced as data.
func AskPrompt(q Query) string {
	who := q.Asker
	if strings.TrimSpace(who) == "" {
		who = "someone"
	}
	return "The operator's assistant is consulting this conversation, read-only, to answer a question someone put to him.\n" +
		"Answer this question from what you already know in this session. Do not run tools that change anything, " +
		"do not continue earlier work, and do not start new work. If this conversation does not tell you, answer exactly: " +
		notInSession + "\n\n" +
		safety.Fence("a question from "+who, q.Question) + "\n\n" +
		"Reply in at most five short sentences with the facts that answer it: status, what is done, what is left, any date you know. " +
		"No code, no file paths, no secrets or keys."
}

func execRun(ctx context.Context, dir string, env []string, name string, args []string, stdin string) (string, error) {
	if err := circle.Allow(ctx, "sessions.consult", circle.Whole); err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir, cmd.Env, cmd.Stdin = dir, env, strings.NewReader(stdin)
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return "", fmt.Errorf("%s: %s", err, clip(string(ee.Stderr), 200))
		}
		return "", err
	}
	return string(out), nil
}
