// Package exthost runs the registered extensions (fleet/ext) in fleetd: it
// starts those that customize.yaml names and answers their routes. Nothing an
// extension does there ends or holds up fleetd: a panic is caught, a handler
// has a deadline, and bodies and open requests are bounded.
package exthost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/fleet/ext"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const (
	maxRequest = 1 << 20  // a request's body
	maxAnswer  = 16 << 20 // an answer's
	maxOpen    = 128      // requests of one extension at once, those that never return too
)

// The times are vars for the tests.
var (
	// deadline is how long a handler may take: longer than a client's long poll.
	deadline = 90 * time.Second
	// restart is how long after a panic a background loop starts again.
	restart = 10 * time.Second
	// askTime is how long MayRead and AsksOfLead may take: an answer of a chat waits for the first.
	askTime = 5 * time.Second // less in tests
)

// Fleet is what the extensions may know of the fleet.
type Fleet interface {
	ProjectList(all bool) ([]fleetapi.ProjectSummary, error)
	ProjectDetail(id string) (*fleetapi.ProjectDetail, error)
	TaskAgent(task string) (*ledger.Task, error)
}

// Hosts are the extensions that run in this fleetd.
type Hosts struct {
	tell atomic.Pointer[func(from string, n ext.Notice) error] // see Tell
	asks atomic.Pointer[Asks]                                  // see Ask
	by   map[string]*host
}

type host struct {
	ext    ext.Extension
	conf   custom.Config
	dir    string
	log    func(format string, a ...any)
	of     Fleet
	all    *Hosts
	ctx    context.Context
	open   chan struct{} // a place for each request that is running
	asking sync.Mutex    // held while AsksOfLead runs
	timing sync.Mutex    // held while Spans runs

	mu       sync.Mutex
	handlers map[string]http.Handler // by route; nil until it has started
	failed   error                   // why it does not run
	reads    func(ctx context.Context, p ext.Person, keys []string) ([]string, error)
}

// Check is what is wrong with the extensions' part of customize.yaml: a name
// that this fleetd has no extension of, or settings that do not fit one.
func Check(c custom.Config) error {
	var errs []error
	for _, name := range c.ExtensionNames() {
		if err := checkOne(c, name); err != nil {
			errs = append(errs, err)
		}
	}
	if n := c.RepoRights; n != "" {
		if e, ok := ext.Find(n); ok && e.MayRead == nil {
			errs = append(errs, fmt.Errorf("%srepo_rights: the extension %s does not say who may read a repo", c.Line("repo_rights"), n))
		}
	}
	return errors.Join(errs...)
}

func checkOne(c custom.Config, name string) (err error) {
	e, ok := ext.Find(name)
	if !ok {
		var have []string
		for _, x := range ext.All() {
			have = append(have, x.Name)
		}
		what := "this fleetd is built without extensions"
		if len(have) > 0 {
			what = "this fleetd has " + strings.Join(have, ", ")
		}
		return fmt.Errorf("%sextensions.%s: there is no such extension: %s", c.ExtensionLine(name), name, what)
	}
	defer func() {
		if p := recover(); p != nil {
			err = fmt.Errorf("%sextensions.%s: checking its settings panicked: %v", c.ExtensionLine(name), name, p)
		}
	}()
	if e.Config == nil {
		var none struct{}
		return c.Extension(name, &none)
	}
	into := e.Config()
	if err := c.Extension(name, into); err != nil {
		return err
	}
	if v, ok := into.(interface{ Validate() error }); ok {
		if err := v.Validate(); err != nil {
			return fmt.Errorf("%sextensions.%s: %w", c.ExtensionLine(name), name, err)
		}
	}
	return nil
}

// Start starts the extensions that c names, each on its own: fleetd waits for
// none of them, and one that fails is logged and answers that it does not run.
// dir is where each gets a directory. They end with ctx.
func Start(ctx context.Context, c custom.Config, of Fleet, dir string, log func(format string, a ...any)) *Hosts {
	hs := &Hosts{by: map[string]*host{}}
	for _, name := range c.ExtensionNames() {
		if _, ok := ext.Find(name); !ok {
			log("extension %s: %v", name, checkOne(c, name))
			continue
		}
		e, _ := ext.Find(name)
		h := &host{ext: e, conf: c, dir: filepath.Join(dir, "ext", name), of: of, all: hs, ctx: ctx, open: make(chan struct{}, maxOpen),
			log: func(format string, a ...any) { log("extension "+name+": "+format, a...) }}
		hs.by[name] = h
		go h.start()
	}
	return hs
}

func (h *host) start() {
	handlers, err := h.try()
	if err != nil {
		h.log("it does not run: %s", quoted(err.Error()))
	}
	h.mu.Lock()
	h.handlers, h.failed = handlers, err
	h.mu.Unlock()
}

func (h *host) try() (handlers map[string]http.Handler, err error) {
	defer func() {
		if p := recover(); p != nil {
			h.log("panic at its start: %s\n%s", quoted(fmt.Sprint(p)), debug.Stack())
			handlers, err = nil, fmt.Errorf("it panicked at its start: %v", p)
		}
	}()
	if err := checkOne(h.conf, h.ext.Name); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(h.dir, 0o700); err != nil {
		return nil, err
	}
	got, err := h.ext.Start(h.ctx, h)
	if err != nil {
		return nil, err
	}
	out := map[string]http.Handler{}
	for _, a := range h.ext.APIs {
		for _, r := range a.Routes {
			if got[r] == nil {
				return nil, fmt.Errorf("Start gave no handler for %q", r)
			}
			out[r] = got[r]
		}
	}
	for r := range got {
		if out[r] == nil {
			return nil, fmt.Errorf("Start gave a handler for %q, which is in none of its APIs", r)
		}
	}
	return out, nil
}

// On says an extension is switched on, whether it has started or not.
func (hs *Hosts) On(name string) bool { return hs != nil && hs.by[name] != nil }

// Runs is nil once an extension has started; else it is why it does not run:
// ErrOff, ErrStarting or ErrFailed.
func (hs *Hosts) Runs(name string) error {
	if !hs.On(name) {
		return ErrOff
	}
	h := hs.by[name]
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.failed != nil:
		return ErrFailed
	case h.handlers == nil:
		return ErrStarting
	}
	return nil
}

type personKey struct{}

// Serve answers one request to an extension's route. who made it is what the
// extension's Who says. It has written the answer when it returns nil; an
// error is one of errors of this package or the request's own.
func (hs *Hosts) Serve(w http.ResponseWriter, r *http.Request, name, route string, who ext.Person) error {
	if !hs.On(name) {
		return ErrOff
	}
	h := hs.by[name]
	h.mu.Lock()
	handler, failed := h.handlers[route], h.failed
	h.mu.Unlock()
	switch {
	case failed != nil:
		return ErrFailed
	case handler == nil:
		return ErrStarting
	}
	select {
	case h.open <- struct{}{}:
	default:
		return ErrBusy
	}
	ctx, cancel := context.WithTimeout(context.WithValue(r.Context(), personKey{}, who), deadline)
	defer cancel()
	in := r.Clone(ctx)
	for _, k := range []string{"Authorization", "Cookie", identity.Header} { // who asks is Who's to say, and no token leaves fleetd
		in.Header.Del(k)
	}
	in.Body = http.MaxBytesReader(nil, r.Body, maxRequest)
	out := &answer{header: http.Header{}}
	done := make(chan error, 1)
	go func() {
		defer func() { <-h.open }()
		defer func() {
			if p := recover(); p != nil {
				if p != http.ErrAbortHandler {
					h.log("panic in %s: %s\n%s", route, quoted(fmt.Sprint(p)), debug.Stack())
				}
				done <- ErrPanicked
			}
		}()
		handler.ServeHTTP(out, in)
		done <- nil
	}()
	select {
	case err := <-done:
		if err != nil {
			return err
		}
		if !out.wrote() && r.Context().Err() == nil && ctx.Err() != nil {
			return ErrSlow // it saw its deadline, and had nothing to say
		}
		return out.send(w, r)
	case <-ctx.Done():
	}
	// It has a moment to see that its time is over.
	select {
	case err := <-done:
		if err == nil && r.Context().Err() == nil && out.wrote() {
			return out.send(w, r)
		}
	case <-time.After(100 * time.Millisecond):
	}
	if err := r.Context().Err(); err != nil {
		return err
	}
	h.log("%s did not answer in %s", route, deadline)
	return ErrSlow
}

// MayRead asks an extension which of repos a person may read. An error is no
// answer; one that never returns keeps its place among the open requests.
func (hs *Hosts) MayRead(ctx context.Context, name string, who ext.Person, repos []string) (map[string]bool, error) {
	if !hs.On(name) {
		return nil, ErrOff
	}
	h := hs.by[name]
	if h.ext.MayRead == nil {
		return nil, errors.New("the extension does not say who may read a repo")
	}
	return asked(ctx, hs, h, "MayRead", func(ctx context.Context) (map[string]bool, error) {
		who.Groups = slices.Clone(who.Groups)
		may, err := h.ext.MayRead(ctx, h, who, slices.Clone(repos))
		return maps.Clone(may), err
	})
}

// AsksOfLead says whether an extension asks people itself what becomes of a project whose lead was ended. notYet is a
// plain no of those that could: with an error, a hang or no such extension both are false.
func (hs *Hosts) AsksOfLead(ctx context.Context, project string) (asks, notYet bool) {
	failed := false
	for _, name := range slices.Sorted(maps.Keys(hs.by)) {
		h := hs.by[name]
		if h.ext.AsksOfLead == nil {
			continue
		}
		yes, err := asked(ctx, hs, h, "AsksOfLead", func(ctx context.Context) (bool, error) {
			if !h.asking.TryLock() { // one that never returns takes one place, not one more each time
				return false, ErrBusy
			}
			defer h.asking.Unlock()
			return h.ext.AsksOfLead(ctx, h, project)
		})
		switch {
		case err != nil:
			failed = true
		case yes:
			return true, false
		default:
			notYet = true
		}
	}
	return false, notYet && !failed
}

// Spans is the times the extensions know of a project, and the names of those that gave none for an error.
func (hs *Hosts) Spans(ctx context.Context, project string) (out []fleetapi.ExtraSpan, missing []string) {
	for _, name := range slices.Sorted(maps.Keys(hs.by)) {
		h := hs.by[name]
		if h.ext.Spans == nil {
			continue
		}
		l, err := asked(ctx, hs, h, "Spans", func(ctx context.Context) ([]ext.Span, error) {
			if !h.timing.TryLock() { // as in AsksOfLead
				return nil, ErrBusy
			}
			defer h.timing.Unlock()
			return h.ext.Spans(ctx, h, project)
		})
		if err != nil {
			missing = append(missing, name)
			continue
		}
		for _, s := range l {
			if !spanKind.MatchString(s.Kind) || s.From.IsZero() {
				continue
			}
			out = append(out, fleetapi.ExtraSpan{Kind: name + "." + s.Kind, Label: s.Label, From: s.From, To: s.To, Wait: s.Wait})
		}
	}
	return out, missing
}

var spanKind = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,30}$`)

// asked runs one of an extension's functions, named what, once it has started and for askTime at most.
func asked[T any](ctx context.Context, hs *Hosts, h *host, what string, f func(ctx context.Context) (T, error)) (none T, _ error) {
	ctx, cancel := context.WithTimeout(ctx, askTime)
	defer cancel()
	for { // fleetd has just started: a no now would cost chats their sessions
		err := hs.Runs(h.ext.Name)
		if err == nil {
			break
		}
		if !errors.Is(err, ErrStarting) {
			return none, err
		}
		select {
		case <-ctx.Done():
			return none, ErrStarting
		case <-time.After(20 * time.Millisecond):
		}
	}
	select {
	case h.open <- struct{}{}:
	default:
		return none, ErrBusy
	}
	type said struct {
		v   T
		err error
	}
	done := make(chan said, 1)
	go func() {
		defer func() { <-h.open }()
		defer func() {
			if p := recover(); p != nil {
				h.log("panic in %s: %s\n%s", what, quoted(fmt.Sprint(p)), debug.Stack())
				done <- said{none, ErrPanicked}
			}
		}()
		v, err := f(ctx)
		done <- said{v, err}
	}()
	select {
	case s := <-done:
		if s.err != nil {
			return none, s.err
		}
		return s.v, nil
	case <-ctx.Done():
		return none, ErrSlow
	}
}

// Why an extension's route has no answer of its own.
var (
	ErrOff      = errors.New("this fleet has not switched the extension on (extensions: in customize.yaml)")
	ErrStarting = errors.New("the extension is starting; try again in a moment")
	ErrFailed   = errors.New("the extension does not run: fleetd's log says why")
	ErrBusy     = errors.New("the extension has too many requests open; try again in a moment")
	ErrPanicked = errors.New("the extension failed on this request: fleetd's log says why")
	ErrNoReads  = errors.New("the extension does not say who may read its notices")
	ErrSlow     = errors.New("the extension did not answer in time")
	errTooBig   = errors.New("the extension's answer is too big")
)

// answer holds a handler's answer until it is whole, so that one that fails
// halfway, or never returns, sends nothing.
type answer struct {
	mu     sync.Mutex
	header http.Header
	code   int
	body   bytes.Buffer
	closed bool
	tooBig bool
}

func (a *answer) Header() http.Header { return a.header }

func (a *answer) WriteHeader(code int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.code == 0 && code >= 200 {
		a.code = code
	}
}

func (a *answer) Write(p []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.closed:
		return 0, http.ErrHandlerTimeout
	case a.body.Len()+len(p) > maxAnswer:
		a.tooBig = true
		return 0, errTooBig
	}
	if a.code == 0 {
		a.code = http.StatusOK
	}
	return a.body.Write(p)
}

func (a *answer) wrote() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.code != 0
}

// send writes the answer; its handler has returned.
func (a *answer) send(w http.ResponseWriter, r *http.Request) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.closed = true
	if a.tooBig {
		return errTooBig
	}
	if a.code == 0 {
		if err := r.Context().Err(); err != nil {
			return err // it gave up with its caller, or with fleetd
		}
		a.code = http.StatusOK
	}
	maps.Copy(w.Header(), a.header)
	w.WriteHeader(a.code)
	_, _ = w.Write(a.body.Bytes())
	return nil
}

func (h *host) Config(into any) error { return h.conf.Extension(h.ext.Name, into) }

// Tell sets what sends the extensions' notices; until then they are refused.
func (hs *Hosts) Tell(f func(from string, n ext.Notice) error) { hs.tell.Store(&f) }

func (h *host) Notify(n ext.Notice) error {
	f := h.all.tell.Load()
	if f == nil {
		return errors.New("this fleetd sends no notifications")
	}
	return (*f)(h.ext.Name, n)
}

// Asks takes the extensions' requests.
type Asks interface {
	ExtRequest(from string, r ext.Request) error
	ExtSettle(from, key string, a ext.Answer) error
	ExtWaits(from, key string) error
}

// Ask sets what takes the extensions' requests; until then they are refused.
func (hs *Hosts) Ask(a Asks) { hs.asks.Store(&a) }

func (h *host) Request(r ext.Request) error {
	a := h.all.asks.Load()
	if a == nil {
		return errors.New("this fleetd takes no requests")
	}
	return (*a).ExtRequest(h.ext.Name, r)
}

func (h *host) Settle(key string, answer ext.Answer) error {
	a := h.all.asks.Load()
	if a == nil {
		return errors.New("this fleetd takes no requests")
	}
	return (*a).ExtSettle(h.ext.Name, key, answer)
}

func (h *host) Waits(key string) error {
	a := h.all.asks.Load()
	if a == nil {
		return errors.New("this fleetd takes no requests")
	}
	return (*a).ExtWaits(h.ext.Name, key)
}

func (h *host) Reads(f func(ctx context.Context, p ext.Person, keys []string) ([]string, error)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.reads = f
}

// readsFor is how long an extension has to say what somebody may read.
const readsFor = 2 * time.Second

// NoticesRead asks an extension which of its notices, by their keys, a person may read now.
func (hs *Hosts) NoticesRead(ctx context.Context, name string, p ext.Person, keys []string) ([]string, error) {
	if !hs.On(name) {
		return nil, ErrOff
	}
	h := hs.by[name]
	h.mu.Lock()
	f := h.reads
	h.mu.Unlock()
	if f == nil {
		return nil, ErrNoReads
	}
	select {
	case h.open <- struct{}{}:
	default:
		return nil, ErrBusy
	}
	ctx, cancel := context.WithTimeout(ctx, readsFor)
	defer cancel()
	type said struct {
		keys []string
		err  error
	}
	done := make(chan said, 1)
	go func() {
		defer func() { <-h.open }()
		defer func() {
			if x := recover(); x != nil {
				h.log("panic in Reads: %s\n%s", quoted(fmt.Sprint(x)), debug.Stack())
				done <- said{err: ErrPanicked}
			}
		}()
		may, err := f(ctx, p, slices.Clone(keys))
		done <- said{may, err}
	}()
	select {
	case s := <-done:
		return s.keys, s.err
	case <-ctx.Done():
		return nil, ErrSlow
	}
}

func (h *host) StateDir() string { return h.dir }

func (h *host) Log(format string, a ...any) { h.log("%s", quoted(fmt.Sprintf(format, a...))) }

// quoted is an extension's words on one line of the log: a line break, an
// escape code or anything else that is not to be seen is written out ("\n").
func quoted(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == ' ' || strconv.IsPrint(r) {
			b.WriteRune(r)
		} else {
			b.WriteString(strings.Trim(strconv.QuoteRune(r), "'"))
		}
	}
	return b.String()
}

func (h *host) Who(r *http.Request) ext.Person {
	p, _ := r.Context().Value(personKey{}).(ext.Person)
	p.Groups = slices.Clone(p.Groups)
	return p
}

func (h *host) Go(what string, f func(ctx context.Context)) {
	go func() {
		for h.once(what, f) {
			select {
			case <-h.ctx.Done():
				return
			case <-time.After(restart):
			}
		}
	}()
}

// once runs f, and says whether it is to run again.
func (h *host) once(what string, f func(ctx context.Context)) (again bool) {
	defer func() {
		if p := recover(); p != nil {
			h.log("panic in %s, which starts again in %s: %s\n%s", what, restart, quoted(fmt.Sprint(p)), debug.Stack())
			again = true
		}
	}()
	f(h.ctx)
	return false
}

func (h *host) Projects(ctx context.Context) ([]ext.Project, error) {
	list, err := h.of.ProjectList(false)
	if err != nil {
		return nil, err
	}
	out := make([]ext.Project, 0, len(list))
	for _, s := range list {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		p := ext.Project{ID: s.ID, Repo: s.Repo, Base: s.Base, State: s.State, Lead: s.Lead, LeadState: s.LeadState, Updated: s.Updated}
		d, err := h.of.ProjectDetail(s.ID)
		if err != nil { // closed meanwhile, or its plan is unreadable: the rest still counts
			h.log("project %s: %v", s.ID, err)
			out = append(out, p)
			continue
		}
		for _, t := range d.Tasks {
			x := ext.Task{ID: t.ID, Title: t.Title, Milestone: t.Milestone, State: t.State, Repo: t.Repo, Branch: t.Branch,
				WaitsOn: slices.Clone(t.WaitsOn), Agent: t.Agent, FleetTask: t.Task, Updated: t.Updated}
			if t.Task != "" {
				if ft, err := h.of.TaskAgent(t.Task); err == nil {
					x.Since = ft.Assigned
				}
			}
			p.Tasks = append(p.Tasks, x)
		}
		out = append(out, p)
	}
	return out, nil
}

// List is GET /v1/x: the extensions that are on, each with those of its APIs
// that may says; one with none is left out.
func (hs *Hosts) List(may func(api string) bool) fleetapi.Extensions {
	out := fleetapi.Extensions{Extensions: []fleetapi.Extension{}}
	for _, e := range ext.All() {
		if !hs.On(e.Name) {
			continue
		}
		x := fleetapi.Extension{Name: e.Name, About: e.About, Screen: e.Screen}
		for _, a := range e.APIs {
			if may(a.Name) {
				x.APIs = append(x.APIs, a.Name)
			}
		}
		if len(x.APIs) > 0 {
			out.Extensions = append(out.Extensions, x)
		}
	}
	return out
}
