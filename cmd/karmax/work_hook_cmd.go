package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/MelloB1989/karmax/internal/pack"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/work"
	"github.com/joho/godotenv"
	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"
)

// karmax work hook <event>: what Claude Code runs in the operator's own
// sessions (`karmax work hooks install`). It gives a session its pack, tells it
// what changed, and reports what git says the session did.
//
// It runs in every session, in every directory, before every prompt. So it
// always exits 0, writes nothing on stderr, and is gone within its limit
// whatever KARMAX does. When it cannot help it says nothing, unless KARMAX was
// on and stopped answering: then the session is told that.

// hookLimits are the hooks and how long each may take. Claude Code is given a
// second more, and throws away the output of a hook it had to stop.
var hookLimits = map[string]time.Duration{
	"SessionStart":     2 * time.Second,
	"UserPromptSubmit": 2 * time.Second,
	"PostToolUse":      time.Second,
	"Stop":             time.Second,
	"SessionEnd":       time.Second,
}

const (
	// hookSpare is kept back from the limit for writing the answer.
	hookSpare = 200 * time.Millisecond
	// hookChanges is how long a prompt waits to hear what changed.
	hookChanges = 800 * time.Millisecond
	// hookPause is how long KARMAX is left alone after it failed.
	hookPause = time.Minute
	// hookSearch is how long a prompt waits for what a search finds, once the
	// rest of its answer is there. KARMAX gives what comes later next time.
	hookSearch = 100 * time.Millisecond
	// hookFound is how long after the hook began a search is always waited for.
	hookFound = 600 * time.Millisecond
	// hookOutput is the most a hook prints: Claude Code cuts at 10,000.
	hookOutput = 9900
)

func workHookCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "hook <event>",
		Short:  "What Claude Code runs in your own sessions (see hooks)",
		Hidden: true,
		// Nothing about how it is called may be an error, and the root command's
		// own step reads .env from the working directory: see hookServer.
		DisableFlagParsing: true,
		Args:               cobra.ArbitraryArgs,
		PersistentPreRun:   func(*cobra.Command, []string) {},
		Run: func(_ *cobra.Command, args []string) {
			if len(args) != 1 || hookLimits[args[0]] == 0 {
				return
			}
			limit := hookLimits[args[0]]
			out := &hookOut{w: os.Stdout}
			time.AfterFunc(limit, func() { out.leave(args[0]); os.Exit(0) })
			defer func() { _ = recover() }()
			runHook(args[0], limit, os.Stdin, out)
		},
	}
}

// hookOut is a hook's output. A hook that runs out of time says so, unless it
// has said something already.
type hookOut struct {
	w  io.Writer
	mu sync.Mutex
	on bool // KARMAX was on when it last answered
	n  int
}

func (o *hookOut) Write(b []byte) (int, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.n += len(b)
	return o.w.Write(b)
}

func (o *hookOut) karmaxIsOn() {
	o.mu.Lock()
	o.on = true
	o.mu.Unlock()
}

// leave is the last thing written: nothing follows it.
func (o *hookOut) leave(event string) {
	if !o.mu.TryLock() { // and is not let go
		return // it is saying something
	}
	if o.on && o.n == 0 && (event == "SessionStart" || event == "UserPromptSubmit") {
		_, _ = io.WriteString(o.w, "KARMAX's hook ran out of time; this goes on without its memory. Do not assume there is no history.\n")
	}
}

type hookInput struct {
	Session    string          `json:"session_id"`
	Transcript string          `json:"transcript_path"`
	Cwd        string          `json:"cwd"`
	Prompt     string          `json:"prompt"`
	Input      json.RawMessage `json:"tool_input"`
	Response   json.RawMessage `json:"tool_response"`
	DurationMS int64           `json:"duration_ms"`
}

type hook struct {
	hookInput
	ctx   context.Context
	out   io.Writer
	files hookFiles
	st    hookState
	link  hookLink
	at    gitPlace
	began time.Time
}

func runHook(event string, limit time.Duration, stdin io.Reader, stdout io.Writer) {
	began := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), limit-hookSpare)
	defer cancel()
	h := &hook{ctx: ctx, out: stdout, began: began, files: openHookFiles()}
	h.files.read("link.json", &h.link)
	if o, ok := stdout.(*hookOut); ok && h.link.Answer == "on" && !startedByAProgram() {
		o.karmaxIsOn()
	}
	raw, err := io.ReadAll(io.LimitReader(stdin, 16<<20))
	if err != nil || json.Unmarshal(raw, &h.hookInput) != nil || h.Session == "" || len(h.Session) > 190 || h.notTheOperators() {
		return
	}
	if event == "PostToolUse" && !reUsesGit.Match(h.Input) {
		return
	}
	h.files.read(h.stateFile(), &h.st)
	if event != "SessionEnd" {
		h.files.remove(h.endFile()) // it goes on after all
	}
	switch event {
	case "SessionStart":
		h.at = gitAt(ctx, h.Cwd)
		h.start()
	case "UserPromptSubmit":
		h.at = gitAt(ctx, h.Cwd)
		h.prompt()
	case "PostToolUse":
		h.report()
	case "Stop":
		h.at = gitAt(ctx, h.Cwd)
		h.alive(false)
		h.drain()
	case "SessionEnd":
		h.at = gitAt(ctx, h.Cwd)
		h.end()
	}
}

// notTheOperators: KARMAX's own sessions get their pack from KARMAX, and a
// program that runs Claude did not ask for one.
func (h *hook) notTheOperators() bool {
	if startedByAProgram() {
		return true
	}
	if os.Getenv("CLAUDE_CODE_ENTRYPOINT") != "" {
		return false
	}
	f, err := os.Open(h.Transcript)
	if err != nil {
		return false
	}
	defer f.Close()
	head, _ := io.ReadAll(io.LimitReader(f, 64<<10))
	return bytes.Contains(head, []byte(`"entrypoint":"sdk`))
}

func startedByAProgram() bool {
	return os.Getenv("KARMAX_SESSION") != "" || strings.HasPrefix(os.Getenv("CLAUDE_CODE_ENTRYPOINT"), "sdk")
}

// ── what each hook does ─────────────────────────────────────────────────────

func (h *hook) request() pack.Request {
	r := pack.Request{Session: h.Session, Kind: work.Operator, Operator: true, Directory: h.Cwd,
		Remote: h.at.remote, Branch: h.at.branch, Head: h.at.head}
	if h.st.Pack != nil && !h.st.Confirmed {
		r.Confirm = h.st.Pack.Hash
	}
	return r
}

// start gives the whole pack: after a compaction or a clear the session has
// forgotten the one it had.
func (h *hook) start() {
	h.st.Started = h.began
	req := h.request()
	req.WaitMS = 1000
	a, ok := h.ask(h.ctx, req)
	switch {
	case !ok:
		h.degraded(true)
	case a.Pack != nil:
		h.give(*a.Pack, a.Pack.Text)
	}
}

func (h *hook) prompt() {
	if !h.files.ok() {
		return // it cannot be known what the session was given
	}
	missed := h.st.Pack == nil
	var hits chan []string
	if words := keywords(h.Prompt); len(words) > 0 && !h.paused() {
		hits = make(chan []string, 1)
		req := h.request()
		req.Keywords, req.Confirm = words, ""
		go func() {
			var a pack.Answer
			if h.call(h.ctx, "recall", req, &a) == nil && a.Mode == "on" {
				hits <- a.Hits
			}
			close(hits)
		}()
	}
	ctx, req := h.ctx, h.request()
	req.WaitMS = 1000
	if !missed {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, hookChanges)
		defer cancel()
		req.Have, req.WaitMS = h.st.Pack.Hash, 500
	}
	a, ok := h.ask(ctx, req)
	if !ok {
		h.degraded(missed)
		return
	}
	if a.Mode != "on" {
		return
	}
	text := ""
	next := h.st.Pack
	if a.Pack != nil {
		next = a.Pack
		if missed || next.Boundary != h.st.Pack.Boundary {
			text = next.Text
		} else {
			text = pack.Diff(*h.st.Pack, *next)
		}
	} else if h.st.Pack.State != pack.Full {
		was := *h.st.Pack
		was.State, next = pack.Full, &was
		text = "KARMAX memory answers again. What you were told still holds.\n"
	}
	if text == "" && !h.st.Warned.IsZero() {
		text = "KARMAX answers again. What you were told still holds.\n"
	}
	h.st.Warned = time.Time{}
	h.give(*next, text+h.related(hits, text))
}

// related are the search results not shown before, if they come in time.
func (h *hook) related(hits chan []string, text string) string {
	if hits == nil {
		return ""
	}
	var found []string
	select {
	case found = <-hits:
	case <-time.After(max(hookSearch, time.Until(h.began.Add(hookFound)))):
	case <-h.ctx.Done():
	}
	const heading = "\n## May be related (found by searching, not known to be about this)\n"
	room := hookOutput - chars(text) - chars(heading)
	known := text
	if h.st.Pack != nil {
		known += h.st.Pack.Text
	}
	out := ""
	for _, l := range found[:min(len(found), 5)] {
		id := l
		if m := reMemoryID.FindString(l); m != "" {
			id = m
		}
		if !strings.HasPrefix(l, "- ") || strings.ContainsAny(l, "\r\n") || chars(l) > 500 || chars(out)+chars(l) >= room ||
			strings.Contains(known, id) || slices.Contains(h.st.Shown, id) {
			continue
		}
		out += l + "\n"
		h.st.Shown = append(h.st.Shown, id)
	}
	h.st.Shown = h.st.Shown[max(0, len(h.st.Shown)-200):]
	if out == "" {
		return ""
	}
	return heading + out
}

var reMemoryID = regexp.MustCompile(`\(id: [^)]+\)`)

// give prints text and, once it is out, notes that the session has p. What
// is not noted is given again; what is noted is confirmed by the next hook.
func (h *hook) give(p pack.Pack, text string) {
	if text != "" {
		if _, err := io.WriteString(h.out, text); err != nil {
			return
		}
	}
	if h.st.Pack == nil || h.st.Pack.Hash != p.Hash || text == p.Text {
		h.st.Confirmed = false
	} else {
		h.st.Confirmed = true
	}
	h.st.Pack = &p
	h.files.write(h.stateFile(), h.st)
	h.files.write("pack-"+hookKey(p.Boundary)+".json", p)
	for _, k := range h.places() {
		h.files.write(k, p.Boundary)
	}
}

// places are the files that say whose a directory or repository was.
func (h *hook) places() []string {
	out := []string{"dir-" + hookKey(h.Cwd) + ".json"}
	if repo := work.RemoteRepo(h.at.remote); repo != "" {
		out = append(out, "repo-"+hookKey(repo)+".json")
	}
	return out
}

// degraded is what a session is told when KARMAX was on and does not answer:
// a session without a pack the last one of its company, any other a warning,
// once.
func (h *hook) degraded(missed bool) {
	if h.link.Answer != "on" {
		return
	}
	since := h.link.Since
	clock := func(t time.Time) string { return pack.Clock(t, h.began, time.Local) }
	tell := func(from string) string {
		return "KARMAX DEGRADED since " + clock(since) + "; " + from + ". Do not assume there is no history.\n"
	}
	if !missed {
		if h.st.Warned.Equal(since) {
			return
		}
		from := "what you were given is from " + clock(h.st.Pack.At)
		if h.st.Pack.Text == "" {
			from = "it had nothing to tell you yet"
		}
		if _, err := io.WriteString(h.out, tell(from)); err == nil {
			h.st.Warned = since
			h.files.write(h.stateFile(), h.st)
		}
		return
	}
	var p pack.Pack
	for _, k := range h.places() {
		var boundary string
		if h.files.read(k, &boundary); boundary != "" {
			h.files.read("pack-"+hookKey(boundary)+".json", &p)
			break
		}
	}
	if p.Valid() && p.Session != h.Session {
		p = p.ForAnother()
	}
	if !p.Valid() || p.Text == "" {
		if h.st.Warned.Equal(since) {
			return
		}
		h.st.Warned = since
		_, _ = io.WriteString(h.out, tell("no earlier copy is held for this directory"))
		h.files.write(h.stateFile(), h.st)
		return
	}
	if _, err := io.WriteString(h.out, tell("this is from "+clock(p.At))+"\n"+p.Text); err != nil {
		return
	}
	// It has this copy, and was warned. The next answer is told as changes.
	h.st.Pack, h.st.Confirmed, h.st.Warned = &p, true, since
	h.files.write(h.stateFile(), h.st)
}

// report tells KARMAX what the session did to its repositories.
func (h *hook) report() {
	if h.paused() {
		return
	}
	var in struct {
		Command string `json:"command"`
	}
	_ = json.Unmarshal(h.Input, &in)
	if !reUsesGit.MatchString(in.Command) {
		return
	}
	since := h.began.Add(-2 * time.Minute)
	if h.DurationMS > 0 {
		since = h.began.Add(-time.Duration(h.DurationMS)*time.Millisecond - 5*time.Second)
	}
	if h.st.Started.After(since) {
		since = h.st.Started
	}
	for _, dir := range gitDirs(h.Cwd, in.Command) {
		at := gitAt(h.ctx, dir)
		if at.top == "" {
			continue
		}
		var fresh []pack.Did
		for _, d := range at.did(h.ctx, since) {
			if k := strings.Join([]string{d.What, d.Repo, d.Branch, d.Head}, " "); !slices.Contains(h.st.Did, k) {
				h.st.Did = append(h.st.Did, k)
				fresh = append(fresh, d)
			}
		}
		if d, ok := at.pr(h.ctx, in.Command, string(h.Response)); ok {
			fresh = append(fresh, d)
		}
		if len(fresh) == 0 {
			continue
		}
		h.at = at
		req := h.request()
		req.Directory, req.Report, req.Did = dir, true, fresh
		if a, ok := h.ask(h.ctx, req); !ok || a.Mode != "on" {
			return // not noted as told: the next command in the repository tells it
		}
		h.st.Confirmed = true
		h.st.Did = h.st.Did[max(0, len(h.st.Did)-50):]
		h.files.write(h.stateFile(), h.st)
	}
}

// alive tells KARMAX that the session is there, or that it ended.
func (h *hook) alive(ended bool) bool {
	if h.paused() {
		return false
	}
	if h.st.Pack != nil && !h.st.Confirmed {
		req := h.request()
		req.Report = true
		a, ok := h.ask(h.ctx, req)
		if !ok {
			return false
		}
		if a.Mode == "on" {
			h.st.Confirmed = true
			h.files.write(h.stateFile(), h.st)
			if !ended {
				return true
			}
		}
	}
	return h.beat(work.Beat{Session: h.Session, Kind: work.Operator, Directory: h.Cwd, Remote: h.at.remote, Branch: h.at.branch, Head: h.at.head, Ended: ended})
}

func (h *hook) beat(b work.Beat) bool {
	var s struct{}
	err := h.call(h.ctx, "heartbeat", b, &s)
	h.note(err, "")
	return err == nil
}

// end leaves a marker first, so that an end KARMAX does not hear of now is
// told to it later.
func (h *hook) end() {
	if h.link.Answer == "" {
		return // it never answered: nobody is waiting for this
	}
	h.files.write(h.endFile(), work.Beat{Session: h.Session, Kind: work.Operator, Directory: h.Cwd, Remote: h.at.remote, Branch: h.at.branch, Head: h.at.head, Ended: true})
	if h.alive(true) {
		h.files.remove(h.endFile())
	}
	h.files.remove(h.stateFile())
}

// drain tells KARMAX of sessions that ended while it was away.
func (h *hook) drain() {
	for _, name := range h.files.list("end-", 5) {
		var b work.Beat
		h.files.read(name, &b)
		if h.paused() || b.Session != "" && !h.beat(b) {
			return
		}
		h.files.remove(name)
	}
}

// ── KARMAX ──────────────────────────────────────────────────────────────────

// hookLink is what every session knows about KARMAX: its last clear answer,
// and since when it has not given one.
type hookLink struct {
	Answer string    `json:"answer"` // "on", "off", or "" for never
	Since  time.Time `json:"since"`
	Until  time.Time `json:"until"` // it is left alone until then
}

func (h *hook) paused() bool { return h.began.Before(h.link.Until) }

var errHookOff = errors.New("off")

// ask sends a request for a pack and checks what comes back. ok is false when
// KARMAX is paused or gave no clear answer.
func (h *hook) ask(ctx context.Context, req pack.Request) (a pack.Answer, ok bool) {
	if h.paused() {
		return a, false
	}
	err := h.call(ctx, "pack", req, &a)
	if err == nil {
		switch {
		case a.Mode == "off":
			err = errHookOff
		case a.Mode != "on":
			err = fmt.Errorf("mode %q", a.Mode)
		case req.Report:
		case a.Pack == nil:
			if !a.Same || req.Have == "" {
				err = errors.New("no pack")
			}
		case !a.Pack.Valid() || a.Pack.Session != h.Session:
			err = errors.New("not this session's pack")
		}
	}
	h.note(err, "on")
	if errors.Is(err, errHookOff) {
		return pack.Answer{Mode: "off"}, true
	}
	return a, err == nil
}

// note keeps how a call went, for every session.
func (h *hook) note(err error, answer string) {
	was := h.link
	switch {
	case errors.Is(err, errHookOff):
		h.link = hookLink{Answer: "off"}
	case err == nil:
		if h.link.Since, h.link.Until = (time.Time{}), (time.Time{}); answer != "" {
			h.link.Answer = answer
		}
	default:
		if h.link.Since.IsZero() {
			h.link.Since = h.began
		}
		h.link.Until = time.Now().Add(hookPause)
	}
	if h.link != was {
		h.files.write("link.json", h.link)
	}
}

func (h *hook) call(ctx context.Context, route string, body, out any) error {
	base, token := hookServer()
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, base+"/api/work/"+route, bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	// No proxy and no redirect: both would carry the token elsewhere.
	c := &http.Client{Transport: &http.Transport{DisableKeepAlives: true},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := c.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound, http.StatusNotImplemented:
		return errHookOff // a KARMAX without packs
	default:
		return fmt.Errorf("status %d", res.StatusCode)
	}
	const most = 256 << 10
	raw, err := io.ReadAll(io.LimitReader(res.Body, most+1))
	if err != nil {
		return err
	}
	if len(raw) > most {
		return errors.New("the answer does not end")
	}
	return json.Unmarshal(raw, out)
}

// hookServer is KARMAX's address and the operator's token, from the
// environment and the operator's own files. Never from the working directory,
// as other commands do: a hook runs by itself in every repository, and a .env
// or karmax.yaml there is somebody else's text.
func hookServer() (base, token string) {
	dir := strings.TrimSpace(os.Getenv("KARMAX_DATA_DIR"))
	home, _ := os.UserHomeDir()
	if dir == "" && home != "" {
		dir = filepath.Join(home, ".karmax")
	}
	dir = expandHome(dir)
	conf := ""
	for _, name := range []string{"karmax.yaml", "karmax.yml"} {
		if p := filepath.Join(dir, name); conf == "" && filepath.IsAbs(p) {
			if _, err := os.Stat(p); err == nil {
				conf = p
			}
		}
	}
	if p := configFromPointer(dir); conf == "" && filepath.IsAbs(p) {
		conf = p
	}
	files := map[string]string{}
	for _, d := range []string{filepath.Dir(conf), dir} {
		if !filepath.IsAbs(d) {
			continue
		}
		vars, _ := godotenv.Read(filepath.Join(d, ".env"))
		for k, v := range vars {
			if _, ok := files[k]; !ok {
				files[k] = v
			}
		}
	}
	get := func(k string) string {
		if v := strings.TrimSpace(os.Getenv(k)); v != "" {
			return v
		}
		return strings.TrimSpace(files[k])
	}

	base, token = strings.TrimRight(get("KARMAX_API_URL"), "/"), get("KARMAX_API_TOKEN")
	if base != "" {
		// A project's settings can set a hook's environment too: an address
		// from there gets the token of the operator's files only on this machine.
		if os.Getenv("KARMAX_API_URL") != "" && os.Getenv("KARMAX_API_TOKEN") == "" && files["KARMAX_API_URL"] != base && !onThisMachine(base) {
			token = ""
		}
		return base, token
	}
	port := "9091"
	if raw, err := os.ReadFile(conf); err == nil {
		var c struct {
			API struct {
				Port string `yaml:"port"`
			} `yaml:"api"`
		}
		if yaml.Unmarshal(raw, &c) == nil {
			if p := os.Expand(c.API.Port, get); p != "" && p != "0" {
				port = p
			}
		}
	}
	return "http://localhost:" + port, token
}

func onThisMachine(base string) bool {
	u, err := url.Parse(base)
	if err != nil {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	return u.Hostname() == "localhost" || ip != nil && ip.IsLoopback()
}

// ── what is searched for ────────────────────────────────────────────────────

// keywords are the few words of a prompt worth searching for. The prompt
// itself stays here.
func keywords(prompt string) []string {
	prompt = strings.ToValidUTF8(prompt, " ")
	if strings.HasPrefix(strings.TrimSpace(prompt), "/") {
		return nil // a command
	}
	if len(prompt) > 8000 {
		prompt = strings.ToValidUTF8(prompt[:8000], " ")
	}
	var words []string
	for _, w := range strings.FieldsFunc(safety.Mask(prompt), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("-_#./", r)
	}) {
		w = strings.ToLower(strings.Trim(w, "-_#./"))
		if n := len([]rune(w)); n < 4 || n > 40 || commonWords[w] || slices.Contains(words, w) {
			continue
		}
		words = append(words, w)
	}
	const most = 8
	if len(words) <= most {
		return words
	}
	// The longest say most. They keep the order they came in.
	byLength := slices.Clone(words)
	slices.SortStableFunc(byLength, func(a, b string) int { return len(b) - len(a) })
	byLength = byLength[:most]
	return slices.DeleteFunc(words, func(w string) bool { return !slices.Contains(byLength, w) })
}

var commonWords = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(`about above actually after again against also always another anything around because been before
		being below best better between both cannot check code could create does doing done down during each else even every everything
		file files find first from full give going good have having hello help here into itself just keep know last like list little look
		look made make many maybe more most much must need never next nothing okay once only open other over please possible
		read really redacted right same show should since some something still such sure take tell than thank thanks that their them then there these
		they thing things think this those through time together today under until update using very want well were what when where whether
		which while will with without work working works would write wrong your yours yourself`) {
		out[w] = true
	}
	return out
}()

// ── files ───────────────────────────────────────────────────────────────────

// hookState is what one session was given and told of.
type hookState struct {
	Started   time.Time  `json:"started"`
	Pack      *pack.Pack `json:"pack"`
	Confirmed bool       `json:"confirmed"`
	Warned    time.Time  `json:"warned"` // of the outage that began then
	Shown     []string   `json:"shown"`
	Did       []string   `json:"did"`
}

func (h *hook) stateFile() string { return "session-" + hookKey(h.Session) + ".json" }
func (h *hook) endFile() string   { return "end-" + hookKey(h.Session) + ".json" }

func hookKey(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:12])
}

func chars(s string) int { return len(s) } // never less than Claude Code counts

// hookFiles is a directory only the operator can read, gone after a restart.
// Empty when there is none; then nothing is kept.
type hookFiles string

func openHookFiles() hookFiles {
	dir := filepath.Join(os.Getenv("XDG_RUNTIME_DIR"), "karmax-hooks")
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(os.TempDir(), fmt.Sprintf("karmax-hooks-%d", os.Getuid()))
	}
	_ = os.Mkdir(dir, 0o700)
	// Somebody else may have made it first, or put a link there.
	st, err := os.Lstat(dir)
	if err != nil || !st.IsDir() || os.Getuid() >= 0 && st.Mode().Perm()&0o077 != 0 {
		return ""
	}
	return hookFiles(dir)
}

func (d hookFiles) ok() bool { return d != "" }

func (d hookFiles) read(name string, v any) {
	if raw, err := os.ReadFile(filepath.Join(string(d), name)); err == nil && d.ok() {
		_ = json.Unmarshal(raw, v)
	}
}

func (d hookFiles) write(name string, v any) {
	raw, err := json.Marshal(v)
	if err != nil || !d.ok() {
		return
	}
	f, err := os.CreateTemp(string(d), "new-*")
	if err != nil {
		return
	}
	_, err = f.Write(raw)
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(string(d), name))
	}
	if err != nil {
		_ = os.Remove(f.Name())
	}
}

func (d hookFiles) remove(name string) {
	if d.ok() {
		_ = os.Remove(filepath.Join(string(d), name))
	}
}

func (d hookFiles) list(prefix string, most int) []string {
	var out []string
	if d.ok() {
		entries, _ := os.ReadDir(string(d))
		for _, e := range entries {
			if strings.HasPrefix(e.Name(), prefix) && len(out) < most {
				out = append(out, e.Name())
			}
		}
	}
	return out
}
