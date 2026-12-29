# A fleet of your own: extensions

A private fork adds its own fleetd routes and its own fleetctl screens by adding files, never by changing KARMAX's. It
is a Go module of its own that has this repository as a git submodule, registers its extensions and builds both programs.

- **Package `fleet/ext`** gives fleetd routes below `/v1/x/<extension>/`.
- **Package `fleet/ext/screen`** gives fleetctl a tab that reads them. `fleet/ext/kit` has the lists, pagers and
  timelines that the tabs are made of.
- **`fleet/app/fleetd` and `fleet/app/fleetctl`** are the programs, each with `Main()`.

`fleet/ext/testdata/fork` is the example below, whole; a test builds and runs it.

## The files

```
my-fleet/
  karmax/                 git submodule add https://github.com/MelloB1989/karmax karmax
  go.mod  go.work
  releases/releases.go    the extension
  cmd/fleetd/main.go      three lines each
  cmd/fleetctl/main.go
```

After adding the submodule, and after every clone: `git submodule update --init --recursive`. fleetctl is built from a
submodule of KARMAX's own.

`go.mod`:

```
module example.com/my-fleet

go 1.26.11

require github.com/MelloB1989/karmax/fleet v0.0.0

replace github.com/MelloB1989/karmax/fleet => ./karmax/fleet
```

`go.work`:

```
go 1.26.11

use (
	.
	./karmax/fleet
)
```

The workspace is needed: only through it do the `replace` lines of KARMAX's own `go.mod` hold for your build. Your code
can import what fleetctl is made of (`charm.land/bubbletea/v2`) without a `require`. `go mod tidy` does not know the
workspace, so do not run it here. `go` in both files is at least that of `karmax/fleet/go.mod`.

`cmd/fleetd/main.go`, and `cmd/fleetctl/main.go` in the same way:

```go
package main

import (
	_ "example.com/my-fleet/releases"
	"github.com/MelloB1989/karmax/fleet/app/fleetd"
)

func main() { fleetd.Main() }
```

`releases/releases.go`:

```go
package releases

type Config struct {
	Names []string `yaml:"names"`
}

func init() {
	ext.Register(ext.Extension{
		Name: "releases", About: "what is shipped", Screen: "Releases",
		APIs:   []ext.API{{Name: "releases.view", About: "see the releases", Routes: []string{"GET board"}}},
		Config: func() any { return new(Config) },
		Start:  start,
	})
	screen.Register(screen.Spec{Name: "Releases", Extension: "releases", New: func() screen.Screen { return &tab{} }})
}

func start(ctx context.Context, h ext.Host) (map[string]http.Handler, error) {
	var c Config
	if err := h.Config(&c); err != nil {
		return nil, err
	}
	return map[string]http.Handler{"GET board": http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"for": h.Who(r).Login, "names": c.Names})
	})}, nil
}
```

A screen may have a letter that opens it from every tab: `Key: "V"` in its
`Spec`, a capital that fleetctl does not use itself. Without one it has the
number of its place.

`tab` implements `screen.Screen`; the example has a small one.

## Build

```sh
go build -o bin/ ./cmd/fleetd ./cmd/fleetctl
```

People install fleetctl from fleetd, so the files in fleetd's `tailnet.dist` directory must be your fleetctl too. Build
one `fleetctl-<os>-<arch>` for each system, as `karmax/fleet/scripts/dist.sh` does, from your own `./cmd/fleetctl`.
`-ldflags "-X github.com/MelloB1989/karmax/fleet/internal/server.Version=<version>"` names the version in both programs.

## Switch it on, and give a group the right

In `customize.yaml`, beside `fleet.yaml`:

```yaml
groups:
  crew:
    logins: [ada@example.com]
    allow:
      - api: releases.view

extensions:
  releases:                 # its name alone is enough, if it needs no settings
    names: [v1.4, v1.5]
```

`fleetd -check` and `fleetctl access check` read both parts. A key that the extension does not have is an error with its
line. Then restart fleetd: the groups' rights change while it runs, an extension's settings only with a start.

**The order matters.** An API that fleetd does not know makes the whole of `customize.yaml` wrong, and every group loses
its rights with it, not only the one that names it. So start the fleetd that has the extension first, and only then name
the extension and its APIs. The other way round, before going back to a fleetd without it: take its APIs and its part of
`extensions:` out first. `fleetd -check`, run with the binary that is to be started, tells beforehand.

**To stop an extension at once, take the right away from the groups; to end it, restart fleetd.** Taking it out of
`extensions:` alone changes nothing until the restart. Admins have its routes until then.

- An extension that is not under `extensions:` does not run, and its routes answer 404.
- Its routes are closed until a group is given their API. Admin devices and the operator's token have them all. A guest,
  an agent and a project lead have none.
- `fleetctl access explain <login> releases.view` says who has the right and why. `fleetctl access log` has every use
  by a group.
- `GET /v1/x` lists the extensions that are on, each with the APIs that the caller has.

## What fleetd gives an extension, and what it holds it to

`Start(ctx, host)` returns a handler for each route. The host has:

| | |
|---|---|
| `Config(&c)` | the extension's part of `customize.yaml` |
| `StateDir()` | a private directory in fleetd's state directory |
| `Who(r)` | who asks: login, name, device, admin or not, groups |
| `Projects(ctx)` | the open projects, their leads, their plans' tasks, and who works on what since when |
| `Notify(notice)` | tell people (logins) that something of theirs changed: in their inbox, and on their phones as they set it ([FLEET-ACCESS.md](FLEET-ACCESS.md#notifications)). Who the fleet does not know, or who has none of the extension's APIs now, is left out; the same `Key` is told once, and every notice needs one. It wakes no agent |
| `Request(request)` | ask people something, or tell them, as `Notify` does and under the same rules, `Reads` too: with a kind, choices, what it is about and where it is decided ([FLEET-ACCESS.md](FLEET-ACCESS.md#requests)). With `Project`, that project's contacts are asked one after the other: of `Role`, its backup, then who is asked about `Topic`; who may not use the extension is left out, and with nobody left the operators are asked, and without one it is `ext.ErrNobodyAsked` (code `nobody_asked`, for `errors.Is`). The extension is not told of an answer given in the fleet |
| `Waits(key)` | whether somebody can still answer what `Request` asked under a key. `nil`: yes, or it is answered or settled. `ext.ErrNobodyLeft` (code `nobody_left`): it is open, no operator was asked and nobody more will be, as when the others are in `Except`; tell a person in another way. `ext.ErrExpired` (code `expired`): its deadline passed without an answer; ask again under another key. fleetd does not call the extension: ask now and then |
| `Settle(key, answer)` | end what `Request` or `Notify` told under a key, for everybody: a request shows who decided and where, a notice is read. Again is no error; a key that nothing was told under is `ext.ErrUnknownKey` (code `unknown_key`), and settles no request that comes later |
| `Reads(f)` | set in `Start`: `f` says which notices, by their `Key`, somebody may still read. fleetd asks it as it pushes and each time an inbox is read, and shows none of the others. Without an answer in two seconds, or without `f`, a notice is only "Something changed" |
| `Go(what, f)` | background work, started again 10 seconds after a panic |
| `Log(format, ...)` | fleetd's log |

It has no secrets, no tokens and no way to give an agent work. The caller's token is taken off a request before a
handler sees it. An extension is code in fleetd's process all the same, with fleetd's user and its files: these limits
are against mistakes, not against an extension that means harm.

- A panic in `Start`, in a handler or in `Go` is caught and logged. One in a goroutine that you start with a bare `go`
  is not, and ends fleetd: use `Go`.
- One person may have 10 requests to extensions open at a time; one more is answered with 429. Admins have no such bound.
- Line breaks and escape codes in what an extension logs are written out, so nothing it passes on can forge a line.
- fleetd does not wait for `Start`. Until it returns, the routes answer 503.
- A request ends after 90 seconds (504), so hold a long poll for 60 at most, and watch `r.Context()`: it also ends when
  the caller loses the right, or fleetd stops.
- A request's body may have 1 MB, an answer 16 MB. An answer is sent when the handler returns, so nothing can be
  streamed. An extension has at most 128 requests open.

## Say who may read a repo

An extension with `MayRead` can decide which repos a person sees in a chat with an agent
([FLEET-ACCESS.md](FLEET-ACCESS.md), "More repos"). `repo_rights: <extension>` in `customize.yaml` has fleetd ask it; one
extension alone is asked.

```go
MayRead: func(ctx context.Context, h ext.Host, who ext.Person, repos []string) (map[string]bool, error) {
	return onTheCodeHost(ctx, who.Login, repos)
},
```

- It is given the login, the groups and whether the person is an admin, and all repos of the profile at once. Answer for
  each: one that is not in the map is a no.
- It has 5 seconds. An error, a panic or no answer is a no to everything: chats lose what they had open and the session
  that read it. So keep your own copy of the rights for when the code host is away, as long as you would trust it. An
  extension that is starting or failed to start is not asked: the chats wait and lose nothing. So have `Start` fail when it cannot
  answer for the rights.
- A yes or no is kept for 5 minutes for the person, a failure for 20 seconds.

## Ask about a lead that was ended

When somebody ends the lead of an open project, fleetd tells the operator once. An extension that asks people itself
what becomes of the project says so with `AsksOfLead`, and fleetd is silent while the answer is yes. After a no
fleetd asks again for 20 minutes before it tells the operator, so that a question may be filed late. With an error or no
answer within five seconds it tells at once, and after six hours of yes anyway. A lead that went with a dead tmux server or a
reboot is not asked about: the desk brings it back.

```go
AsksOfLead: func(ctx context.Context, h ext.Host, project string) (bool, error) {
	return isMine(project), nil
},
```

## Add to a project's time

`fleetctl project time` shows how long a project took and where the time went. An extension adds what it knows, a CI run
or a review, with `Spans`, within five seconds. The kind is shown as `<extension>.<kind>`, and whoever may see the
project sees the labels too. With an error or no answer the output names the extension as missing.

```go
Spans: func(ctx context.Context, h ext.Host, project string) ([]ext.Span, error) {
	return []ext.Span{{Kind: "ci", Label: "run 4", From: began, To: ended, Wait: true}}, nil
},
```

## The screen

The tab shows while the followed fleet has the extension for the person who looks. It goes when the right is taken or
another fleet is followed. Somebody whose groups give them the extension and not the fleet sees that tab alone.

Of what `View` returns, only text, colours and styles reach the terminal: every other escape sequence, control character
and bidirectional override is taken out. A link keeps its text alone; to open an address use `Ctx`.

A fleetctl without the screen says once that the fleet has one, and which command gets the fleet's own fleetctl. For
that, `Screen` in the extension names the tab.
