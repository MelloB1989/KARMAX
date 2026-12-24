# Fleet memory and work items (track I): plan

Spec: `docs/superpowers/specs/2026-12-23-memory-and-work-items-design.md`, section 6, with 1.3, 2, 4, 5, 8 and 11.3.
Everything is off until fleet.yaml has `memory: pack: true`, and does nothing while KARMAX answers "off".

|Task|Files (under `fleet/`)|Tests|
|---|---|---|
|1. KARMAX's work routes|`internal/outbound/work.go`|the exact request fields; off, 501, slow, half an answer, a redirect, too large|
|2. The ledger|`internal/ledger/work.go`: tables `task_work`, `task_work_events`|an old ledger opens; a row is written once|
|3. The pack in the brief|`internal/daemon/work.go`, one line in `run.go` and `Assign`|two made-up companies; a guest; an injection; oversized; a retry|
|4. Events|`internal/daemon/work_events.go`|once each after a restart and after a lost answer; two tasks on one item; closing never finishes the item|
|5. Changes while it runs|`internal/daemon/work_watch.go`|taken over; finished; only one note; a clock that jumps|
|6. Texts|`internal/guide/*.md`, `internal/render/*.tmpl`, `internal/daemon/lead.go`, `packaging/fleet/skills/`|always-loaded addition under 200 words|
|7. What a person sees|`internal/server/work.go`, `cmd/fleetctl/work.go`|`tasks`, `result`, `memory packs`|

## Exported names

```go
// outbound
type KarmaxWork struct{ URL, Token string; Client *http.Client }
func (k KarmaxWork) Pack(ctx context.Context, a WorkAsk) (WorkPack, error)
func (k KarmaxWork) Confirm(ctx context.Context, a WorkAsk, hash string) error
func (k KarmaxWork) Item(ctx context.Context, id string) (WorkView, error)
func (k KarmaxWork) Beat(ctx context.Context, a WorkAsk) (boundary string, err error)
func (k KarmaxWork) Claim(ctx context.Context, item, task string) (won bool, it WorkItem, err error)
func (k KarmaxWork) Release(ctx context.Context, item, task string) error
func (k KarmaxWork) Note(ctx context.Context, item, task, event, text string) error
// daemon
type WorkRecord interface{ /* the methods above */ }
func (f *Fleet) SetWork(w WorkRecord)
func (f *Fleet) WorkNote(ctx context.Context, task, text string, now time.Time) error
func (f *Fleet) PackCount(since time.Time) (ledger.PackCount, error)
// ledger
type TaskWork struct{ ... }   // Task.Work in the task's JSON
type PackCount struct{ ... }
```

Commands: `fleetctl run --work <id>`, `fleetctl work note "<text>"`, `fleetctl memory packs [--since 14d]`.
Routes: `work` in `POST /v1/run`, `POST /v1/work/note`, `GET /v1/memory/packs?since=`.

## Decisions

- **Who gets a pack** is `Task.AdminWork`, the rule that already guards recall, the gateway and secrets. So a guest's,
  a sandbox's and a project lead's tasks get none, and KARMAX is not asked about them.
- **One company.** KARMAX works out the company from the repository. An item of another company than the task's
  repository is not linked: nothing is written to it, and the brief says to leave it alone.
- **Quoted data.** Every line of a pack starts with `> `, control and direction characters are removed and tags are
  escaped, so that nothing in it can end the block or the message that carries it.
- **A pack is whole or absent.** One over the limit is refused, not cut: its hash would no longer say what was given.
- **Two seconds in all**, for every question asked of KARMAX before a brief goes out.
- **Events come from the ledger, not from hooks.** A pass compares each linked task with what was already sent, so a
  close by any route, a restart and an outage are the same case. `/api/work/note` gives every call a new id, so before a
  second try the pass looks for the event's id among the item's notes.
- **No clocks are compared.** A change is a different epoch, owner, status or note id.
- **Agents have no `karmax` command**, so `fleetctl work note` puts progress on the item through fleetd.
- **Closing a task** gives up its claim. It never finishes the item.

## After the review

- **The pack is a file**, `karmax-pack.md` in the task's inbox, named in the brief. A brief is typed out by a small
  model on its way to the agent, which is slow for 9,000 characters and may change them; the file is copied as it is.
- **Each question fails alone.** A refused receipt or note rests by itself and holds up nothing else.
- **Letting go needs proof.** An item is released only when it is read as the task's alone, and at the epoch it was read at.
- **A claim that ran out** is the orchestrator's with no session, one epoch on, with a dead owner counted. That state is
  taken back; anything else is a takeover.
- **Joined items** are followed, unless they lead to another company's.
- **fleetd's word on an item** has the message kind `note`: it does not make an earlier report an old one.
