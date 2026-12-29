// Package ext is how a fork of KARMAX adds to its fleet without changing the
// fleet's own files: an extension gives fleetd routes below /v1/x/<name>/, and
// package ext/screen gives fleetctl a tab that reads them. A fork's own main
// imports its extension (which registers itself in an init) and calls
// fleet/app/fleetd's Main. See docs/FLEET-EXTENSIONS.md.
package ext

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/allow"
)

// Prefix is where every extension's routes are.
const Prefix = "/v1/x/"

// Extension is one addition to fleetd. It runs when customize.yaml has its
// name under extensions:, and is closed to everybody but admins until a group
// is given one of its APIs.
type Extension struct {
	// Name is lower-case letters, digits and dashes: "releases".
	Name string
	// About says what it is for, in a few words.
	About string
	// Screen names its tab in the fork's fleetctl (package ext/screen), if it
	// has one: a fleetctl without that tab tells where to get it.
	Screen string
	// APIs are what a group can be given, each with its routes.
	APIs []API
	// Config, when there is one, returns a pointer to a new configuration with
	// its defaults. The extension's part of customize.yaml must fit it: a key
	// it does not have is an error, and so is what its Validate() error, if it
	// has that method, returns.
	Config func() any
	// Start starts it and returns a handler for each route of its APIs, by
	// the route as the API writes it ("GET board"). It ends with ctx. Until
	// it has returned, the routes answer 503. Work that goes on in the
	// background is started with Host.Go, never with a bare go: a panic there
	// would end fleetd.
	Start func(ctx context.Context, h Host) (map[string]http.Handler, error)
	// MayRead, when there is one, says which of some repos a person may read:
	// customize.yaml's repo_rights names the one extension that is asked. It
	// is asked before each answer of a chat with an agent, and when the chat
	// opens a repo; a yes or no is kept for five minutes. It has five
	// seconds. A repo that is not in its answer, an error and no answer are a
	// no. Always the whole list is asked about, so that how long it takes
	// tells nobody which name is one they may not read. who has no Name and no
	// Device.
	MayRead func(ctx context.Context, h Host, who Person, repos []string) (map[string]bool, error)
	// AsksOfLead, when there is one, says that the extension itself asks people
	// what becomes of an open project whose lead was ended by somebody: fleetd
	// then does not tell the operator of it. It is asked again and
	// again while the lead is gone, and has five seconds. After a
	// no fleetd asks again for twenty minutes before it tells the operator;
	// with an error or no answer it tells at once, and after six hours of yes
	// anyway.
	AsksOfLead func(ctx context.Context, h Host, project string) (bool, error)
	// Spans, when there is one, gives the times this extension knows of a
	// project (its CI runs, its reviews) for "fleetctl project time". It has
	// five seconds. Whoever may see the project sees them, labels too.
	Spans func(ctx context.Context, h Host, project string) ([]Span, error)
}

// Span is a stretch of time in a project.
type Span struct {
	Kind  string // what went on, one lower-case word: "ci", "review"
	Label string // which one, for the list of the longest waits
	From  time.Time
	To    time.Time // zero while it goes on
	Wait  bool      // the project waited for it: it may be among the longest waits
}

// API is one right that a group can be given in customize.yaml.
type API struct {
	// Name is "<extension>.<what>": "releases.view".
	Name  string
	About string
	// Routes are a method and a path below /v1/x/<extension>/, as
	// http.ServeMux takes them: "GET board", "GET items/{id}".
	Routes []string
}

// Host is what fleetd gives a running extension. It has no secrets and no
// tokens in it, and no way to give an agent work.
type Host interface {
	// Config reads the extension's part of customize.yaml into a pointer, as
	// it was when fleetd started. A key that into lacks is an error.
	Config(into any) error
	// StateDir is a private directory of the extension's own, which exists.
	StateDir() string
	Log(format string, a ...any)
	// Projects are the fleet's open projects.
	Projects(ctx context.Context) ([]Project, error)
	// Who is the person who made a request, as Tailscale and customize.yaml
	// say. Use it with the request that the handler was given.
	Who(r *http.Request) Person
	// Notify tells people that something of theirs changed: it is in their
	// inbox, and on their devices as they set it. It wakes no agent and no
	// assistant. Who the fleet does not know, or who may not use the
	// extension, is left out. What they read is asked of Reads each time.
	Notify(n Notice) error
	// Request asks people something, or tells them, as Notify does and under the
	// same rules, Reads too. It stays open until somebody answers it in the
	// fleet, or Settle says how it ended elsewhere. A Key that was used is not
	// sent again. With nobody to ask it is ErrNobodyAsked. fleetd does not tell the extension of an answer in the fleet.
	Request(r Request) error
	// Waits says whether what Request asked under a key can still be answered by somebody whom it was brought to. nil
	// says yes, or that it was answered or settled. ErrNobodyLeft is one that is open, and nobody more is asked:
	// tell a person in another way. ErrExpired is one that nobody answered before its deadline: it is over, and is
	// asked again under another key. Ask now and then: fleetd does not call.
	Waits(key string) error
	// Settle ends what Request or Notify told under a key, for everybody: it is
	// read, and a request shows who decided and where. Doing it
	// again is no error; a key that nothing was told under is ErrUnknownKey.
	Settle(key string, a Answer) error
	// Reads sets what says which notices somebody may still read, by their
	// keys: f returns those of keys that p may. fleetd asks when it pushes and
	// each time p looks into their inbox, and shows none of the others. Set it
	// in Start. While there is none, or it fails or takes more than two
	// seconds, a notice is "Something changed", without its words and link.
	Reads(f func(ctx context.Context, p Person, keys []string) ([]string, error))
	// Go runs f in the background until the extension ends. When f panics it
	// is logged and f is started again after a while; when f returns, it is done.
	Go(what string, f func(ctx context.Context))
}

// Notice is one thing to tell people.
type Notice struct {
	To []string // logins
	// Title goes through the servers of others to a phone's lock screen, Body
	// stays with fleetd unless fleet.yaml says otherwise. Link is a path of the
	// app ("/intent/7") or an https address.
	Title, Body, Link string
	// Key names what is told: "7:approved". It is required, and told to a
	// person once.
	Key string
}

// Error is a code of what Request and Settle refuse, for errors.Is: the words
// around it may change, the code does not.
type Error string

func (e Error) Error() string { return string(e) }

const (
	// ErrNobodyAsked is a request that nobody may read who was to be asked, nor
	// an operator: nothing was filed.
	ErrNobodyAsked Error = "nobody_asked"
	// ErrNobodyLeft is an open request that has not reached an operator, with nobody left to ask.
	ErrNobodyLeft Error = "nobody_left"
	// ErrExpired is a request that nobody answered in time.
	ErrExpired Error = "expired"
	// ErrUnknownKey is a key to settle under which nothing was told, or so long
	// ago that it is forgotten. A Request that comes later is not settled by it.
	ErrUnknownKey Error = "unknown_key"
)

// Request is one thing to ask people.
type Request struct {
	Notice
	// Kind is question, approval, uat, review or blocked, which wait for an
	// answer; or update, deploy or live, which do not.
	Kind string
	// Project, when set, asks that project's contacts, one after the other:
	// those of Role, their backup, then who is asked about Topic or the kind.
	// Who may not use the extension is left out, and with nobody left the
	// operators are asked. Logins in To, which may be empty then, come first.
	Project, Role, Topic string
	// Except are logins or emails of those who are never asked, whoever is asked later too: who may not decide it, as
	// the author of a change its approval. With nobody else to ask it is ErrNobodyAsked.
	Except []string

	Choices []Choice
	About   About
	// Authority is where it is decided: github, karmax, or fleet for here.
	Authority string
	Deadline  time.Time // zero for fleet.yaml's requests.expire
	Urgent    bool      // it is not held back at night
}

// Choice is one answer that a request offers.
type Choice struct {
	ID, Label   string
	NeedsReason bool
	Danger      bool // it cannot be undone (delete, deploy, send, pay, merge): refused in a question, ask for an approval
}

// About is what a request is about: a type, its name and e.g. a head commit.
type About struct{ Type, Ref, Version string }

// Answer is how a request ended: what By chose on a Surface ("github").
// Withdrawn says that nobody has to answer any more.
type Answer struct {
	Choice, Text, By, Surface string
	Withdrawn                 bool
}

// Person is who made a request, or whose device a notice is for.
type Person struct {
	// Login is the Tailscale login; "" for the operator's own token on
	// fleetd's machine, which has no login.
	Login  string
	Name   string
	Device string
	Admin  bool
	// Groups are the groups of customize.yaml that let the person in here.
	Groups []string
}

// Project is a project of the fleet.
type Project struct {
	ID, Repo, Base string
	State          string // planning, active, ..., as fleetctl project shows it
	Lead           string // the desk session that leads it
	LeadState      string
	Tasks          []Task // its plan's
	Updated        time.Time
}

// Task is one task of a project's plan.
type Task struct {
	ID, Title, Milestone string
	State                string // planned ready working blocked parked review queued merged cancelled
	Repo, Branch         string
	WaitsOn              []string
	// Agent works on it, or did last; FleetTask is the fleet task it got, and
	// Since when it got it.
	Agent, FleetTask string
	Since            time.Time
	Updated          time.Time
}

// Working says an agent is on the task now.
func (t Task) Working() bool { return t.State == "working" && t.Agent != "" }

var (
	registered []Extension
	nameOK     = regexp.MustCompile(`^[a-z][a-z0-9-]{0,30}$`)
	whatOK     = regexp.MustCompile(`^[a-z][a-z0-9_-]{0,30}$`)
)

// Register adds an extension; call it from an init. Its APIs become rows of
// the table of rights beside fleetd's own. A mistake in it panics: that is one
// of the program's, seen at its first start.
func Register(e Extension) {
	rows, err := e.rows()
	if err == nil {
		err = allow.Add(rows...)
	}
	if err != nil {
		panic(fmt.Sprintf("ext.Register(%q): %v", e.Name, err))
	}
	registered = append(registered, e)
}

// All are the registered extensions, in the order they registered.
func All() []Extension { return slices.Clone(registered) }

// Find is the registered extension of a name.
func Find(name string) (Extension, bool) {
	i := slices.IndexFunc(registered, func(e Extension) bool { return e.Name == name })
	if i < 0 {
		return Extension{}, false
	}
	return registered[i], true
}

// Pattern is a route of the extension's as fleetd's mux has it.
func (e Extension) Pattern(route string) string {
	method, p, _ := strings.Cut(route, " ")
	return method + " " + Prefix + e.Name + "/" + p
}

// rows are the extension's APIs as the table has them.
func (e Extension) rows() ([]allow.API, error) {
	if !nameOK.MatchString(e.Name) {
		return nil, errors.New("the name wants lower-case letters, digits and dashes")
	}
	if _, ok := Find(e.Name); ok {
		return nil, errors.New("there is one of that name already")
	}
	if e.Start == nil {
		return nil, errors.New("it has no Start")
	}
	if len(e.APIs) == 0 {
		return nil, errors.New("it has no APIs")
	}
	var out []allow.API
	for _, a := range e.APIs {
		if what, ok := strings.CutPrefix(a.Name, e.Name+"."); !ok || !whatOK.MatchString(what) {
			return nil, fmt.Errorf("API %q: want %s.<what>", a.Name, e.Name)
		}
		if len(a.Routes) == 0 {
			return nil, fmt.Errorf("API %s has no routes", a.Name)
		}
		row := allow.API{Name: a.Name, About: a.About}
		for _, r := range a.Routes {
			method, p, ok := strings.Cut(r, " ")
			if !ok || !slices.Contains([]string{"GET", "POST", "PUT", "PATCH", "DELETE"}, method) ||
				p == "" || path.Clean("/"+p) != "/"+p || strings.ContainsAny(p, " ?#") {
				return nil, fmt.Errorf("API %s: route %q: want a method and a path below %s%s/, as in \"GET board\"", a.Name, r, Prefix, e.Name)
			}
			row.Routes = append(row.Routes, e.Pattern(r))
		}
		out = append(out, row)
	}
	return out, nil
}
