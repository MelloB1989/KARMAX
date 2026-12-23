# Fleet Switch Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** A machine with two or more saved fleets switches between them from `fleetctl tui` (key `F`) or `fleetctl fleets use <fleet>` by asking Tailscale to switch accounts, while each fleet's operator token and state files stay its own.

**Architecture:**
- `internal/tailnet` learns to list and switch Tailscale profiles through the `tailscale` CLI.
- `cmd/fleetctl` keeps each fleet's files under `<config>/fleets/<key>/` and binds the operator token to its own fleet.
- A switch has four steps: find the profile, run `tailscale switch <id>`, wait until the followed fleet is the one asked for, then wait until its `whoami` answers. The whole switch gets at most 30 s.
- The TUI only asks. The follower that already exists sees the new tailnet, swaps the client and closes its generation channel. The app turns that into `FleetChangedMsg`: work bound to the old fleet is cancelled and the tabs start over.

**Tech Stack:** Go 1.26 (module in `fleet/`), bubbletea v2 (`charm.land/bubbletea/v2`), lipgloss v2, `net/http/httptest`, and POSIX `sh` scripts as the fake `tailscale` in tests.

**Spec:** `docs/superpowers/specs/2026-12-23-fleet-switch-design.md`. Read it first.

## Global Constraints

**Where you work and what you touch**
- Before Task 1, record the starting point: `BASE=$(git rev-parse HEAD)`. The final verification diffs against it.
- Run every `go` and `git` command from `fleet/`. The **Files** lists give repo-root paths (`fleet/…`); the `git add` lines are relative to `fleet/`, so docs are `../docs/…`.
- Quick checks: `go test ./<pkg> -run <Name>`. The full `go vet ./... && go test -race ./...` runs on the build host through `kbuild`.
- **Files you may modify:**
  - `cmd/fleetctl/{fleets.go, tui_fleet.go, tui.go, operator.go, connect.go, discover.go}`
  - `cmd/fleetctl/main.go`, only for the `fleets use/name` usage lines
  - `internal/tailnet/*`
  - `internal/tui/{app.go, tui.go, tab_sessions.go}`
  - new files in `internal/tui/`, and new `_test.go` files
  - `internal/guide/guide.md` line 183, and `docs/AGENT-FLEET.md` at the two sentences named in Tasks 3 and 7
- **Files you must not modify:**
  - `internal/tui/{project.go, leads.go, desk_view.go}`
  - `cmd/fleetctl/{project.go, tui_projects.go}`
  - the ledger, daemon, server and desk packages
- **Read-only, though no track owns them:** `cmd/fleetctl/{tui_desk.go, tui_files.go, testmain_test.go, discover_test.go}` and `internal/tui/{tab_files.go, files_xfer.go, desk_paste.go, desk_form.go}`. Reuse the `discover_test.go` helpers as they are: `laptopEnv`, `newSwitchingTailscaled`, `newTailnetFleetd`, `probes`, `fakePeer`. Reuse `captureStdout` from `connect_test.go`.

**Safety**
- **No real Tailscale, anywhere.** No test runs a real `tailscale` or asks the real tailscaled.
  - The CLI is reached only through `FLEETCTL_TAILSCALE_CLI`. An `init()` in `cmd/fleetctl/fleets_switch_test.go` sets it to `off`; tests point it at a fake `sh` script in `t.TempDir()`.
  - tailscaled is reached only through `FLEETCTL_TAILSCALED`. `TestMain` already sets it to `off`; tests point it at `newSwitchingTailscaled`'s socket.
  - Do not run `tailscale` yourself.
- **No test reads the machine's real operator token.**
  - `laptopEnv` does not set `HOME`, and the build host is a fleet host with a real `~/.karmax/fleet/operator.token`.
  - So the migration reads the single token only through the seam `legacyTokenFile` (Task 2). An `init()` in `cmd/fleetctl/fleets_test.go` points it at a path that does not exist, and `legacyFiles` points it at a temp file per test.
  - Every new test that reaches `newClient`, `connect` or the follower starts with `laptopEnv`, which gives a temp `FLEETCTL_SERVER_FILE`.
- **Public repo: no personal data** in code, tests, docs or commit messages. That means no real person, host, account, tailnet or client names, no real IPs, and no home paths. Use:
  - tailnets `example-a.ts.net`, `example-b.ts.net`, `example-c.ts.net`
  - accounts `alice@example.com`
  - hosts `build-a`, `runner-b`
  - addresses in `192.0.2.0/24`
  - Tailscale profile IDs `a1a1`, `b2b2`, `c3c3`
- Never run `rm`, `kill` or `git clean` outside `t.TempDir()`. Tests may remove files only inside their own temp dirs.

**Rules from the spec**
- Tailscale is the source of truth. Nothing swaps fleetctl's client by hand, because the follower would revert it within 2 s. The follower polls every 2 s (`followEvery`, existing).
- A switch is pending until the new fleet answers `GET /v1/whoami`, and becomes an error after `switchWait = 30 * time.Second`.
- The switch is offered only when more than one fleet is saved (counted live, on each use) and this machine is not a fleet host.
  - A fleet host has `fleet.yaml` at `FLEET_CONFIG`, default `~/.karmax/fleet/fleet.yaml`, or a non-empty `FLEETD_URL`.
  - On a fleet host the TUI key does not exist and `fleets use` refuses, saying why.
- A token is only ever sent to the fleet it came from.

**CLI and code**
- CLI lookup order:
  1. `FLEETCTL_TAILSCALE_CLI` (`off` = none)
  2. `tailscale` on `PATH`
  3. on macOS only, `/Applications/Tailscale.app/Contents/MacOS/Tailscale`
- No new third-party Go modules; `go.mod` and `go.sum` stay unchanged.
- Comments are sparse and one line at most.
- `internal/guide/guide.md` is at its 250-line test cap (`TestTextStatesTheRulesAndExitCodes`). Edit line 183 in place and add no lines.
- Every commit message ends with a blank line, then `Co-Authored by MelloB's coding agent <build@mellob.in>`.

## Review Focus

1. **Two saved fleets with one URL,** such as the same MagicDNS short name `http://fleet.example.com:7878` on both tailnets. The migration and the no-Tailscale fallback must pick neither, so no token or UI state goes to the wrong fleet.
   - Task 2: `TestTwoFleetsOnOneURLGetNoSingleFiles`
   - Task 3: `TestTwoFleetsOnOneURLSendNoTokenWithoutTailscale`
2. **A fleet's own `operator.token` that others can read.** It is refused with its path, and there is never a fallback to the single file or to another fleet's file.
   - Task 3: `TestAFleetsOwnTokenMustBePrivate`
3. **Tailscale lands on a third tailnet during a switch,** because the app menu or another tool moved it. This is an error at once, naming where it is, not a 30 s wait. The follower follows it.
   - Task 4: `TestASwitchThatLandsElsewhereSaysWhere`
4. **esc while a switch is pending.** The switch goes on and the header says so. If it fails, the picker reopens with the command to run.
   - Task 6: `TestEscKeepsASwitchGoing`
5. **A Files-tab transfer running when the fleet changes.** It is cancelled and queued ones never start, so no chunk goes to the new fleet.
   - Task 5: `TestAFleetChangeStopsTheOldFleetsWork`

## On-disk layout (decided here; the spec left it to the builder)

```
<config> = filepath.Dir(serverFile()): os.UserConfigDir()/fleetctl, or FLEETCTL_SERVER_FILE's directory
<config>/fleets.json                 saved fleets, one per tailnet; new optional "label", "profile"
<config>/server                      connect's URL, still written for older fleetctl; read only by the migration and the no-Tailscale fallback
<config>/desk-ui.json, files-ui.json the single files: still used where no tailnet is followed (fleet host, FLEETD_URL)
<config>/fleets/legacy               line 1: the URL the single files belong to (captured once); line 2 "applied" once copied
<config>/fleets/last                 the tailnet last used through Tailscale: the no-Tailscale fallback, per fleet
<config>/fleets/<key>/operator.token 0600; the only file token ever sent to that fleet
<config>/fleets/<key>/desk-ui.json
<config>/fleets/<key>/files-ui.json
~/.karmax/fleet/operator.token       the single token: read on a fleet host or with FLEETD_URL, and once by the migration
```

`<key>` is `fleetKey(tailnet)` (Task 2). A client's fleet is its `c.tailnet`. When Tailscale is down, the fallback now sets `c.tailnet` too (Task 2), so no new field is added to `client` in `main.go`.

---

### Task 1: Tailscale profiles through the CLI

**Files:**
- Create: `fleet/internal/tailnet/profiles.go`
- Modify: `fleet/internal/tailnet/status.go:216-238` (`Find` uses `FindCLI` for its CLI fallback)
- Test: `fleet/internal/tailnet/profiles_test.go`

**Interfaces:**
- Consumes: nothing new.
- Produces:
  ```go
  type Profile struct {
      ID      string // what `tailscale switch` takes, e.g. a1a1
      Tailnet string // as the CLI shows it: the tailnet's display name, else its domain
      Account string // the login, without the current marker
      Current bool   // the account in use
  }
  var ErrNoCLI = errors.New("no tailscale command found")
  func FindCLI() (string, error)                              // PATH, then the macOS app's bundled CLI; ErrNoCLI
  func ParseProfiles(out string) ([]Profile, error)           // `tailscale switch --list`'s table
  func Profiles(ctx context.Context, cli string) ([]Profile, error) // --list --json, else the table
  func Switch(ctx context.Context, cli, id string) error      // `cli switch <id>`
  // unexported, for tests:
  var cliGOOS = runtime.GOOS
  var macAppCLI = "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
  ```

**What the CLI prints.** This was checked against `cmd/tailscale/cli/switch.go` on main.
- `--list` runs `tabwriter.NewWriter(w, 2, 2, 2, ' ', 0)` with the header `ID  Tailnet  Account`.
  - Tailnet is `NetworkProfile.DisplayNameOrDefault()`: the display name, else the domain.
  - Account is the login. The profile in use gets a trailing `*`.
- `--list --json` prints `[{"id","nickname","tailnet","account","selected"}]` and does not exist in older CLIs.
- tabwriter aligns in runes, so slice the table by rune offsets.

- [ ] **Step 1: Write the failing tests**

```go
// table is what the CLI prints: its own tabwriter settings.
func table(rows ...[]string) string {
	var b strings.Builder
	tw := tabwriter.NewWriter(&b, 2, 2, 2, ' ', 0)
	for _, r := range rows {
		fmt.Fprintln(tw, strings.Join(r, "\t"))
	}
	tw.Flush()
	return b.String()
}

func TestParseProfiles(t *testing.T) {
	head := []string{"ID", "Tailnet", "Account"}
	for _, c := range []struct {
		name, out string
		want      []Profile
		err       string
	}{
		{"two accounts, the second in use", table(head, []string{"a1a1", "example-a.ts.net", "alice@example.com"}, []string{"b2b2", "example-b.ts.net", "alice@example.org*"}),
			[]Profile{{ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com"}, {ID: "b2b2", Tailnet: "example-b.ts.net", Account: "alice@example.org", Current: true}}, ""},
		{"a display name with a space", table(head, []string{"c3c3", "Example Org", "carol@example.com*"}),
			[]Profile{{ID: "c3c3", Tailnet: "Example Org", Account: "carol@example.com", Current: true}}, ""},
		{"letters past ASCII, aligned in runes", table(head, []string{"d4d4", "Exämple Co", "dave@example.com"}, []string{"a1a1", "example-a.ts.net", "alice@example.com"}),
			[]Profile{{ID: "d4d4", Tailnet: "Exämple Co", Account: "dave@example.com"}, {ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com"}}, ""},
		{"CRLF and blank lines", "\r\n" + strings.ReplaceAll(table(head, []string{"a1a1", "example-a.ts.net", "alice@example.com*"}), "\n", "\r\n") + "\r\n",
			[]Profile{{ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com", Current: true}}, ""},
		{"a column this parser does not know", table([]string{"ID", "Tailnet", "Account", "Nickname"}, []string{"a1a1", "example-a.ts.net", "alice@example.com*", "home"}),
			[]Profile{{ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com", Current: true}}, ""},
		{"header only: no accounts", table(head), []Profile{}, ""},
		{"not the table", "flag provided but not defined: -list\n", nil, "not the table"},
		{"nothing", "", nil, "printed nothing"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, err := ParseProfiles(c.out)
			if c.err != "" {
				if err == nil || !strings.Contains(err.Error(), c.err) {
					t.Fatalf("err %v, want %q", err, c.err)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Fatalf("got %+v, %v; want %+v", got, err, c.want)
			}
		})
	}
}

// fakeCLI is a tailscale command running script under sh; it logs each run's arguments, one line each.
func fakeCLI(t *testing.T, script string) (cli string, runs func() []string) // skips on windows

func TestProfilesPrefersJSON(t *testing.T) {
	cli, runs := fakeCLI(t, `[ "$*" = "switch --list --json" ] && echo '[{"id":"a1a1","nickname":"alice","tailnet":"example-a.ts.net","account":"alice@example.com","selected":true}]'`)
	got, err := Profiles(context.Background(), cli)
	if err != nil || !reflect.DeepEqual(got, []Profile{{ID: "a1a1", Tailnet: "example-a.ts.net", Account: "alice@example.com", Current: true}}) {
		t.Fatalf("%+v %v", got, err)
	}
	if r := runs(); !reflect.DeepEqual(r, []string{"switch --list --json"}) {
		t.Fatalf("ran %q", r)
	}
}

func TestProfilesFallsBackToTheTable(t *testing.T) { // an older CLI: --json is an unknown flag
	cli, runs := fakeCLI(t, `case "$*" in "switch --list --json") echo 'flag provided but not defined: -json' >&2; exit 2;; "switch --list") printf 'ID    Tailnet           Account\na1a1  example-a.ts.net  alice@example.com*\n';; esac`)
	got, err := Profiles(context.Background(), cli)
	// want: one profile a1a1 example-a.ts.net, current; runs() == {"switch --list --json", "switch --list"}
}

func TestProfilesSaysWhatTheCLISaid(t *testing.T) { // both forms fail: the error carries the CLI's stderr
	cli, _ := fakeCLI(t, `echo 'Tailscale is stopped.' >&2; exit 1`)
	if _, err := Profiles(context.Background(), cli); err == nil || !strings.Contains(err.Error(), "Tailscale is stopped.") {
		t.Fatal(err)
	}
}

func TestSwitchRunsTheCLI(t *testing.T) {
	cli, runs := fakeCLI(t, `[ "$2" = b2b2 ] || { echo "No profile named \"$2\"" >&2; exit 1; }`)
	if err := Switch(context.Background(), cli, "b2b2"); err != nil || !reflect.DeepEqual(runs(), []string{"switch b2b2"}) {
		t.Fatalf("%v %q", err, runs())
	}
	if err := Switch(context.Background(), cli, "zzzz"); err == nil || !strings.Contains(err.Error(), `No profile named "zzzz"`) {
		t.Fatal(err)
	}
}

func TestFindCLI(t *testing.T) {
	dir := t.TempDir() // holds an executable "tailscale" (0755)
	// PATH=dir: FindCLI() == filepath.Join(dir, "tailscale")
	// PATH=empty dir, cliGOOS="darwin", macAppCLI=<temp file>: FindCLI() == macAppCLI
	// PATH=empty dir, cliGOOS="linux": errors.Is(err, ErrNoCLI)
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/tailnet -run 'TestParseProfiles|TestProfiles|TestSwitchRunsTheCLI|TestFindCLI'`
Expected: FAIL, build failed with `undefined: ParseProfiles` (and the others).

- [ ] **Step 3: Implement `profiles.go`, and make `Find()` use `FindCLI()`**

- **`ParseProfiles`:**
  - Split on `\n`, trim `\r` and skip blank lines.
  - The header is the first line. Its columns are the rune offsets where each run of non-spaces starts after two or more spaces (or at 0).
  - Require `ID`, `Tailnet` and `Account`, matched case-insensitively. Otherwise return `not the table: <first line>`.
  - Each row is sliced in runes between its column's start and the next column's start, then trimmed. If a row is too short, or the slice leaves ID or Account empty, split it on runs of 2+ spaces instead.
  - A trailing `*` on any of the three cells means Current; strip it.
  - Empty input: `tailscale switch --list printed nothing`. Header only: an empty non-nil slice.
- **`Profiles`:** run `cli switch --list --json` with `exec.CommandContext`. Use it if it exits 0 and unmarshals as a JSON array. Otherwise run `cli switch --list` and call `ParseProfiles`. On a failure, return `tailscale switch --list: <err>: <stderr trimmed>`.
- **`Switch`:** run `cli switch <id>` with `CombinedOutput`. On a failure, return `<err>: <output trimmed>`.
- **`FindCLI`:** `exec.LookPath("tailscale")`, then `macAppCLI` when `cliGOOS == "darwin"` and the file exists, else `ErrNoCLI`. `Find()`'s last two branches become one call to `FindCLI`, so its behaviour is unchanged.

- [ ] **Step 4: Run the tests to verify they pass**

Run: `go test ./internal/tailnet`
Expected: `ok  github.com/MelloB1989/karmax/fleet/internal/tailnet`

- [ ] **Step 5: Commit**

```bash
git add internal/tailnet/profiles.go internal/tailnet/profiles_test.go internal/tailnet/status.go
git commit -m "tailnet: list and switch Tailscale accounts through the CLI" -m "Co-Authored by MelloB's coding agent <build@mellob.in>"
```

---

### Task 2: Each fleet's own files, and the one-time migration

**Files:**
- Modify: `fleet/cmd/fleetctl/fleets.go` (new helpers after `touchFleet`)
- Modify: `fleet/cmd/fleetctl/discover.go:275-292` (`tailnetFleet`)
- Modify: `fleet/cmd/fleetctl/connect.go:41-69` (`connectCmd`)
- Modify: `fleet/cmd/fleetctl/tui.go:87-94` (state paths)
- Test: `fleet/cmd/fleetctl/fleets_test.go` (new)

**Interfaces:**
- Consumes: `serverFile`, `savedServer`, `loadFleets`, `saveFleet`, `operatorTokenFile`, `readOperatorToken` (existing).
- Produces:
  ```go
  const (deskUIFile = "desk-ui.json"; filesUIFile = "files-ui.json"; tokenFile = "operator.token")
  func configDir() (string, error)                     // filepath.Dir(serverFile())
  func fleetKey(tailnet string) string                  // tailnet as one safe path element
  func fleetDir(tailnet string) (string, error)         // <config>/fleets/<fleetKey>
  func fleetFile(tailnet, name string) (string, error)  // runs migrateSingleFiles first
  func migrateSingleFiles() error
  func statePaths(tailnet string) (desk, files string)  // "" tailnet: the single files
  func saveLast(tailnet string)                         // "" clears
  func lastFleet() (savedFleet, bool)
  func fleetWithURL(u string) (savedFleet, bool)        // true only when exactly one saved fleet has u
  var legacyTokenFile = operatorTokenFile               // the single token the migration reads; tests repoint it
  ```

- [ ] **Step 1: Write the failing tests** (`fleets_test.go`)

```go
const (
	netA = "example-a.ts.net"
	netB = "example-b.ts.net"
	netC = "example-c.ts.net"
)

// twoFleets is laptopEnv with HOME inside it and fleets A and B saved at urlA and urlB.
func twoFleets(t *testing.T, urlA, urlB string) string
// no test copies the machine's real operator token
func init() { legacyTokenFile = func() string { return filepath.Join(os.TempDir(), "fleetctl-tests-none", "operator.token") } }

// legacyFiles writes the single files: <dir>/cfg/desk-ui.json {"active":"ws-a"}, files-ui.json {"shown":"~"},
// and <dir>/.karmax/fleet/operator.token "op-legacy\n" (0600), and points legacyTokenFile there until the test ends.
func legacyFiles(t *testing.T, dir string)
func writeServer(t *testing.T, dir, u string) // <dir>/cfg/server
func readOr(p string) string                  // "" when there is none
func fileOf(t *testing.T, tailnet, name string) string // fleetFile, failing the test on error

func TestFleetKeyIsOneSafePathElement(t *testing.T) {
	for in, want := range map[string]string{netA: netA, "alice@example.com": "alice@example.com", "Example_Org": "Example_Org"} {
		if got := fleetKey(in); got != want {
			t.Errorf("fleetKey(%q) = %q, want %q", in, got, want)
		}
	}
	seen := map[string]string{}
	for _, in := range []string{"Example Org", "a/b", "a_b", "../x", "..", ".", "", `a\b`, "a:b", netA} {
		k := fleetKey(in)
		if k == "" || k == "." || k == ".." || strings.ContainsAny(k, `/\:`) || filepath.Base(k) != k {
			t.Errorf("fleetKey(%q) = %q: not one safe element", in, k)
		}
		if prev, ok := seen[k]; ok {
			t.Errorf("%q and %q share %q", prev, in, k)
		}
		seen[k] = in
	}
	if k := fleetKey("Example Org"); !strings.HasPrefix(k, "Example_Org-") || len(k) != len("Example_Org-")+8 {
		t.Errorf("a changed name keeps its letters and gains 8 hex: %q", k)
	}
}

func TestEachFleetHasItsOwnFiles(t *testing.T) {
	cfg := filepath.Join(laptopEnv(t), "cfg")
	dA, fA := statePaths(netA)
	dB, _ := statePaths(netB)
	d0, f0 := statePaths("")
	// dA == cfg/fleets/example-a.ts.net/desk-ui.json, fA == …/files-ui.json, dB under cfg/fleets/example-b.ts.net,
	// d0 == cfg/desk-ui.json, f0 == cfg/files-ui.json
}

func TestTheSingleFilesGoToTheServersFleet(t *testing.T) {
	dir := twoFleets(t, "http://192.0.2.10:7878", "http://192.0.2.20:7878")
	legacyFiles(t, dir)
	writeServer(t, dir, "http://192.0.2.10:7878")
	if err := migrateSingleFiles(); err != nil {
		t.Fatal(err)
	}
	if readOr(fileOf(t, netA, deskUIFile)) != `{"active":"ws-a"}` || readOr(fileOf(t, netA, filesUIFile)) != `{"shown":"~"}` || readOr(fileOf(t, netA, tokenFile)) != "op-legacy\n" {
		t.Fatal("A did not get the single files")
	}
	if fi, err := os.Stat(fileOf(t, netA, tokenFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("A's token %v %v", fi, err)
	}
	for _, n := range []string{deskUIFile, filesUIFile, tokenFile} {
		if readOr(fileOf(t, netB, n)) != "" {
			t.Fatalf("B got %s", n)
		}
	}
	if readOr(filepath.Join(dir, "cfg", deskUIFile)) == "" || readOr(legacyTokenFile()) == "" {
		t.Fatal("the single files were moved, not copied (an older fleetctl still reads them)")
	}
}

func TestTheSingleFilesGoToTheOnlyFleet(t *testing.T)           // no server file, one saved fleet: A gets op-legacy
func TestTheSingleFilesStayWhenNoFleetIsTheirs(t *testing.T)    // no server, two fleets: neither; then writeServer(A) and migrate again: still neither
func TestTwoFleetsOnOneURLGetNoSingleFiles(t *testing.T)        // A and B both "http://fleet.example.com:7878", server that: neither gets a file
func TestConnectingElsewhereFirstLeavesTheFilesWithTheOldServer(t *testing.T) {
	// fleets.json empty, server = "http://192.0.2.10:7878" (an older fleetctl's, A's), legacyFiles;
	// b := newTailnetFleetd; newSwitchingTailscaled on netB with peer {runner-b, 127.0.0.1}; run("connect", b.srv.URL);
	// then saveFleet(A at that URL) as discovery would, and migrateSingleFiles():
	// readOr(fileOf(netA, tokenFile)) == "op-legacy\n", readOr(fileOf(netB, tokenFile)) == "", lastFleet().Tailnet == netB
}
func TestTheSingleFilesMoveOnce(t *testing.T) {
	// A's desk-ui.json already {"active":"ws-kept"}: migrate keeps it; the token is copied;
	// os.Remove(A's token) (in the temp dir), migrate again: A's token stays gone
}
func TestNoTailscaleUsesTheLastFleet(t *testing.T) {
	// a, b := two newTailnetFleetd; twoFleets(a.srv.URL, b.srv.URL); writeServer(a.srv.URL); saveLast(netB)
	// newClient() (FLEETCTL_TAILSCALED is off): c.base == b.srv.URL && c.tailnet == netB
	// saveLast(""): newClient(): c.base == a.srv.URL && c.tailnet == netA (the one fleet with server's URL)
}
func TestACommandOnATailnetRemembersItsFleet(t *testing.T) // newSwitchingTailscaled on netA, A saved: newClient(); lastFleet().Tailnet == netA
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./cmd/fleetctl -run 'TestFleetKey|TestEachFleetHasItsOwnFiles|TestTheSingleFiles|TestTwoFleetsOnOneURLGetNoSingleFiles|TestConnectingElsewhereFirst|TestNoTailscaleUsesTheLastFleet|TestACommandOnATailnetRemembersItsFleet'`
Expected: FAIL, build failed with `undefined: fleetKey`.

- [ ] **Step 3: Implement the helpers in `fleets.go`**

- **`fleetKey`** keeps the bytes `[A-Za-z0-9._@-]` and maps every other byte to `_`.
  - If anything was mapped, or the result is `""`, `.` or `..` (those become `_`), append `-` plus the first 8 hex digits of `sha256(tailnet)`.
- **`migrateSingleFiles`** works in two steps.
  1. If `fleets/legacy` is absent, write it with one line: the owner URL.
     - The owner URL is `savedServer()`.
     - If the server file is empty and exactly one fleet is saved, it is that fleet's URL.
     - Otherwise it is `""`. The decision is final.
  2. If line 2 is not `applied` and the owner URL is not `""`, call `fleetWithURL(owner)`. If exactly one fleet matches, copy into its `fleetDir` (made with mode 0700), never overwriting a file that exists:
     - `<config>/desk-ui.json`
     - `<config>/files-ui.json`
     - `legacyTokenFile()`, only when `readOperatorToken` accepts it and it is non-empty, written with mode 0600

     Then append `applied`. Every write goes through a temp file and a rename, as `saveFleets` does.
- **`fleetFile`** calls `migrateSingleFiles()` and ignores its error, so that migration never blocks a command. It then joins `fleetDir`.
- **`saveLast`** writes `fleets/last` (`tailnet + "\n"`, or empty).
- **`lastFleet`** returns `fleetOn(<content>)`.

Wire the helpers into the existing commands:
- **`tailnetFleet`, with Tailscale up:** after `fleetFor`, call `migrateSingleFiles()`, then `saveLast(f.Tailnet)` when it differs.
- **`tailnetFleet`, with Tailscale down:**
  - If `lastFleet()` is found, set `c.base, c.tailnet, c.host, c.reached` from it.
  - Otherwise use `c.base = savedServer()`, as today. Then, if `fleetWithURL(c.base)` is found, set `c.tailnet` and `c.host` from it.
- **`connectCmd`:** call `migrateSingleFiles()` before it writes `server`. After `saveFleet`, call `saveLast(st.Tailnet)`. When `currentTailnet` fails, call `saveLast("")`.
- **`tuiCmd`:** in the non-demo branch, set `opts.DeskState, opts.FilesState = statePaths(c.tailnet)`. The demo keeps `""` and `SplashState` is unchanged.

- [ ] **Step 4: Run the tests to verify they pass, together with the existing fleet tests**

Run: `go test ./cmd/fleetctl -run 'TestFleetKey|TestEachFleet|TestTheSingleFiles|TestTwoFleetsOnOneURL|TestConnecting|TestNoTailscale|TestACommandOnATailnet|TestCommandsGoTo|TestTheOldSavedServerMigrates|TestConnectSaves|TestFleetsLists|TestTheTUIFollows'`
Expected: `ok  github.com/MelloB1989/karmax/fleet/cmd/fleetctl`

- [ ] **Step 5: Commit**

```bash
git add cmd/fleetctl/fleets.go cmd/fleetctl/discover.go cmd/fleetctl/connect.go cmd/fleetctl/tui.go cmd/fleetctl/fleets_test.go
git commit -m "fleetctl: each fleet keeps its own desk, files and token files; the single ones go to the fleet they were for, once" -m "Co-Authored by MelloB's coding agent <build@mellob.in>"
```

---

### Task 3: An operator token is only ever sent to its own fleet

This closes the security bug. Today `asOperator` reads one file for every fleet, and after a tailnet change it sends fleet A's token to fleet B's fleetd.

**Files:**
- Modify: `fleet/cmd/fleetctl/operator.go:51-61` (`asOperator`, plus the new code)
- Modify: `fleet/cmd/fleetctl/discover.go` (`tailnetFleet` calls `bindEnvToken`)
- Modify: `fleet/cmd/fleetctl/tui_fleet.go:86-91` (the no-fleetd branch of `poll`)
- Modify: `fleet/cmd/fleetctl/tui.go:189-200` (`apiClient.do` refuses an empty base)
- Modify: `docs/AGENT-FLEET.md`, the sentence that ends "`~/.karmax/fleet/operator.token`, 0600)" (about line 753)
- Test: `fleet/cmd/fleetctl/operator_fleet_test.go` (new)

**Interfaces:**
- Consumes: `fleetFile`, `tokenFile`, `fleetWithURL`, `migrateSingleFiles` (Task 2), `configPath`, `readOperatorToken` (existing).
- Produces:
  ```go
  func fleetHost() string                               // why this machine is a fleet host: "fleet.yaml at <configPath()>" or "FLEETD_URL is set"; "" when it is not
  func bindEnvToken(tailnet string)                     // the tailnet fleetctl resolved; FLEET_OPERATOR_TOKEN is for its fleet only
  func (c *client) fleetOperatorToken() (string, error) // the operator's token for c's fleet, never another's
  func (c *client) asOperator() (*client, error)        // unchanged signature: karmax.go:289 and tui_projects.go:100 stay as they are
  ```
  `fleetOperatorToken` decides in this order:
  1. `FLEET_OPERATOR_TOKEN` is set (`LookupEnv`):
     - Set empty, it means none, and no file is read. This is a lead's desk.
     - Otherwise return it trimmed when `c.tailnet == ""` or `c.tailnet == bindEnvToken's tailnet`.
     - On any other fleet it is skipped, and rule 2 decides.
  2. `c.tailnet != ""`: `readOperatorToken(fleetFile(c.tailnet, tokenFile))`.
  3. `c.tailnet == ""` and `fleetHost() != ""`: `readOperatorToken(operatorTokenFile())`, as today.
  4. Otherwise `""`. This is the no-Tailscale fallback that knows no fleet.

  `bindEnvToken` stores into an `atomic.Value`, because the TUI reads it from command goroutines. `tailnetFleet` calls it on both branches with the tailnet it set, including `""`.

- [ ] **Step 1: Write the failing tests**

```go
// authFleetd is a fleetd that records every request's Authorization: whoami (full), watch since 0, POST /v1/approvals/{id}/{verb}.
type authFleetd struct {
	srv  *httptest.Server
	mu   sync.Mutex
	auth []string // one per request, in order
}
func newAuthFleetd(t *testing.T, name string) *authFleetd
func (f *authFleetd) last() string               // the last request's Authorization
func (f *authFleetd) sawToken(tok string) bool   // any request carried it
func (f *authFleetd) requests() int
func writeToken(t *testing.T, tailnet, tok string, mode os.FileMode) // fleetFile(tailnet, tokenFile)

func TestAnOperatorTokenGoesOnlyToItsOwnFleet(t *testing.T) {
	a, b := newAuthFleetd(t, "fleet-a"), newAuthFleetd(t, "fleet-b")
	twoFleets(t, a.srv.URL, b.srv.URL)
	t.Setenv(operatorTokenEnv, "")
	os.Unsetenv(operatorTokenEnv)
	writeToken(t, netA, "op-token-a\n", 0o600)
	ctx := context.Background()
	if err := (&apiClient{c: &client{base: a.srv.URL, tailnet: netA}}).Decide(ctx, 7, true, ""); err != nil || a.last() != "Bearer op-token-a" {
		t.Fatalf("A's own: %v %q", err, a.last())
	}
	if err := (&apiClient{c: &client{base: b.srv.URL, tailnet: netB}}).Decide(ctx, 8, true, ""); err != nil || b.last() != "" {
		t.Fatalf("B has none: %v %q", err, b.last())
	}
	newSwitchingTailscaled(t, map[string][]fakePeer{netA: nil, netB: nil}, netB)
	if err := decideCmd("approve", []string{"9"}); err != nil || b.sawToken("op-token-a") {
		t.Fatalf("the CLI on B: %v", err)
	}
}

func TestAFollowedSwitchNeverCarriesATokenAcross(t *testing.T) {
	a, b := newAuthFleetd(t, "fleet-a"), newAuthFleetd(t, "fleet-b")
	dir := twoFleets(t, a.srv.URL, b.srv.URL)
	legacyFiles(t, dir) // op-legacy
	writeServer(t, dir, a.srv.URL)
	t.Setenv(operatorTokenEnv, "op-env")
	ts := newSwitchingTailscaled(t, map[string][]fakePeer{netA: nil, netB: nil}, netA)
	c, err := newClient() // on A: binds op-env to A and gives op-legacy to A
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	ac := &apiClient{c: c, f: newFollower(&tailnet.Local{Socket: ts.sock}, c, "build-a")}
	// Decide on A: a.last() == "Bearer op-env"
	ts.switchTo(netB)
	ac.f.poll(ctx)
	// Decide: b.last() == ""; os.Unsetenv(operatorTokenEnv); Decide: b.last() == ""
	for _, tok := range []string{"op-env", "op-legacy"} {
		if b.sawToken(tok) {
			t.Fatalf("%s reached B", tok)
		}
	}
	ts.switchTo(netA)
	ac.f.poll(ctx)
	// Decide: a.last() == "Bearer op-legacy" (the migrated single token is A's)
}

func TestATailnetWithNoFleetdGetsNoCall(t *testing.T) {
	// A saved with its token; newSwitchingTailscaled{netA: nil, netC: nil} on netA; probes(t, nil); follower on newClient()
	// n := a.requests(); ts.switchTo(netC); ac.f.poll(ctx)
	// err := ac.Decide(ctx, 5, true, ""): err contains "no fleetd for this device on tailnet example-c.ts.net"; a.requests() == n
}

func TestAFleetsOwnTokenMustBePrivate(t *testing.T) {
	// two fleets, no server file (nothing migrates), legacy op-legacy 0600; writeToken(netA, "op-token-a", 0o644)
	// err := (&apiClient{c: &client{base: a.srv.URL, tailnet: netA}}).Decide(...):
	// err contains "chmod 600" and filepath.Join("fleets", "example-a.ts.net", "operator.token"); a.requests() == 0; !a.sawToken("op-legacy")
}

func TestAFleetHostStillUsesItsSingleToken(t *testing.T) {
	// FLEETD_URL=srv.URL, FLEET_TOKEN=the-full-token, HOME temp, env token unset, ~/.karmax/fleet/operator.token "op-legacy" 0600:
	// newClient(); Decide: srv.last() == "Bearer op-legacy"
	// FLEETD_URL="" and &client{base: srv.URL} (the fallback that knows no fleet): Decide: srv.last() == "" (no file token)
}

func TestTwoFleetsOnOneURLSendNoTokenWithoutTailscale(t *testing.T) {
	// twoFleets(srv.URL, srv.URL); legacyFiles; writeServer(srv.URL); FLEETCTL_TAILSCALED off
	// c, _ := newClient(): c.tailnet == ""; Decide: srv.last() == "" and !srv.sawToken("op-legacy")
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./cmd/fleetctl -run 'TestAnOperatorTokenGoesOnlyToItsOwnFleet|TestAFollowedSwitchNeverCarriesATokenAcross|TestATailnetWithNoFleetdGetsNoCall|TestAFleetsOwnTokenMustBePrivate|TestAFleetHostStillUsesItsSingleToken|TestTwoFleetsOnOneURLSendNoTokenWithoutTailscale'`
Expected: FAIL. `TestAnOperatorTokenGoesOnlyToItsOwnFleet` fails on `A's own`, because today the per-fleet file is never read. `TestAFollowedSwitchNeverCarriesATokenAcross` fails with `op-env reached B`.

- [ ] **Step 3: Implement**

- **`operator.go`:**
  - Add `bindEnvToken` and `fleetOperatorToken`.
  - `asOperator` calls `fleetOperatorToken` instead of `operatorToken()`. Keep the package-level `operatorToken()` unchanged, because `TestTheOperatorTokenComesFromTheEnvironmentOrAPrivateFile` covers it.
- **`tui_fleet.go`, `poll`'s no-fleetd branch:** also set `next.base = ""`. Today it keeps the old fleet's base while naming the new tailnet. It must not.
- **`tui.go`, `apiClient.do`:** when `a.cur().base == ""`, return `fmt.Errorf("no fleetd for this device on tailnet %s", a.cur().tailnet)` before building a request. `follower.watch` already says "no fleetd" for the watch, so watches are unaffected.
- **`docs/AGENT-FLEET.md`:** after "`~/.karmax/fleet/operator.token`, 0600", add: "; a machine that follows its tailnets' fleets keeps one per fleet, `<user config>/fleetctl/fleets/<tailnet>/operator.token`, sent to that fleet only". Edit in place.

- [ ] **Step 4: Run the tests to verify they pass, with the existing operator and follow tests**

Run: `go test ./cmd/fleetctl -run 'Operator|Token|TestAFollowedSwitch|TestATailnetWithNoFleetd|TestAFleetHost|TestTwoFleetsOnOneURL|TestDecisionsSend|TestTheTUIFollows'`
Expected: `ok  github.com/MelloB1989/karmax/fleet/cmd/fleetctl`

- [ ] **Step 5: Commit**

```bash
git add cmd/fleetctl/operator.go cmd/fleetctl/discover.go cmd/fleetctl/tui_fleet.go cmd/fleetctl/tui.go cmd/fleetctl/operator_fleet_test.go ../docs/AGENT-FLEET.md
git commit -m "fleetctl: an operator token goes only to the fleet it was saved for (a tailnet change sent it to the other fleetd)" -m "Co-Authored by MelloB's coding agent <build@mellob.in>"
```

---

### Task 4: `fleetctl fleets use` and `fleets name`

**Files:**
- Modify: `fleet/cmd/fleetctl/fleets.go`, which gets the savedFleet fields, the switch flow, the `fleetsCmd` subcommands and the NAME column
- Modify: `fleet/cmd/fleetctl/main.go:231-233` (usage lines only)
- Modify: `fleet/internal/guide/guide.md:183` (in place)
- Test: `fleet/cmd/fleetctl/fleets_switch_test.go` (new)

**Interfaces:**
- Consumes:
  - from Task 1: `tailnet.Profiles`, `tailnet.Switch`, `tailnet.FindCLI`, `tailnet.ErrNoCLI`, `tailnet.Profile`
  - from Task 2: `saveLast`
  - from Task 3: `fleetHost`
  - existing: `probeWhoami`, `whoAnswer`, `tailscaled`, `upStatus`
- Produces:
  ```go
  type savedFleet struct { /* existing */ ; Label string `json:"label,omitempty"`; Profile string `json:"profile,omitempty"` }
  // saveFleet keeps an entry's Label and Profile when the new one leaves them empty (connect and discovery replace the entry)
  func switchRefusal(all []savedFleet) error                    // fleetHost, then fewer than two fleets
  func findFleet(all []savedFleet, q string) (savedFleet, error) // tailnet, then label, then host; case-insensitive
  func tailscaleCLI() (string, error)                           // FLEETCTL_TAILSCALE_CLI ("off": tailnet.ErrNoCLI), else tailnet.FindCLI
  func cliName(cli string) string                               // "tailscale" when that is what PATH finds, else cli
  func matchProfile(ps []tailnet.Profile, f savedFleet, cmd string) (p tailnet.Profile, byID bool, err error) // byID: matched f.Profile
  var (switchWait = 30 * time.Second; switchPoll = 250 * time.Millisecond; cliWait = 15 * time.Second) // cliWait bounds each tailscale run
  type fleetAt func(ctx context.Context) (tailnet, base string)  // where fleetctl is now
  func tailscaledAt(ts tailnet.Statuser) fleetAt                // the tailnet tailscaled says, and its saved fleet's URL
  func awaitFleet(ctx context.Context, to savedFleet, from string, at fleetAt) (whoAnswer, error)
  func switchFleet(ctx context.Context, to savedFleet, from string, at fleetAt) (whoAnswer, error)
  ```
- **Copy, exactly.** `<cmd>` is `cliName(cli)` and `<wait>` is `switchWait.String()`.
  - fleet host: `this machine is a fleet host (fleet.yaml at <path>|FLEETD_URL is set): switching its Tailscale account would cut fleetd off from its agents and users; switch on the machine you work from`
  - one fleet: `only one fleet is saved (<tailnet>): nothing to switch to; on the other tailnet, fleetctl connect http://<fleetd host>:7878 saves it`
  - none: `no fleets saved: fleetctl connect http://<fleetd host>:7878 saves one`
  - unknown: `no saved fleet is "<q>": fleetctl fleets lists them`
  - ambiguous: `"<q>" is several fleets (<t1>, <t2>): name its tailnet`
  - no CLI: `no tailscale command here: pick tailnet <to> in the Tailscale app's account menu (fleetctl follows), or install the CLI and run tailscale switch --list`
  - no tailscaled: `fleetctl cannot see Tailscale here (<err>): pick tailnet <to> in the Tailscale app's account menu`
  - list failed: `could not list Tailscale's accounts (<err>): run <cmd> switch --list, then <cmd> switch <ID> of tailnet <to>'s row`
  - no profile: `no Tailscale account here shows tailnet <to> (it lists <ID tailnet>, …|it lists none): run <cmd> switch <ID> of its account, or <cmd> login to add it; fleetctl remembers the account once you are on it`
  - several profiles: `several Tailscale accounts here are on tailnet <to> (<ID account>, …): run <cmd> switch <ID> with the one you want`
  - switch failed: `tailscale switch failed (<err>): run <cmd> switch <id>`
  - not moved: `Tailscale did not move to tailnet <to> in <wait> (it is on <tn>|it is not up): run <cmd> switch <id>, or pick it in the Tailscale app`
  - elsewhere: `Tailscale moved to tailnet <tn>, not <to>: something else switched it; fleetctl follows where it is`
  - no whoami: `on tailnet <to>, but its fleetd (<url>) did not answer in <wait>: <last error>`
  - stderr while switching: `switching Tailscale to tailnet <to>…`
  - stdout:
    - `now on tailnet <to>: fleetd <host>, as <admin|guest|scope>`
    - `already on tailnet <to>: fleetd <host>`
    - `tailnet <t> is now called <label>`
    - `tailnet <t> has no name now`

- [ ] **Step 1: Write the failing tests** (`fleets_switch_test.go`)

```go
func init() { os.Setenv("FLEETCTL_TAILSCALE_CLI", "off") } // fail closed: no test reaches a real tailscale

// fakeTailscale puts a tailscale on FLEETCTL_TAILSCALE_CLI and returns its path and the argument lines it ran with:
//   switch --list         prints table
//   switch --list --json  prints json; when json is "", it fails as an older CLI does
//   switch <id>           exits code; when code is 0, ts moves to moves[id]
func fakeTailscale(t *testing.T, ts *switchingTailscaled, table, json string, moves map[string]string, code int) (cli string, calls func() []string)

func profilesTable(rows ...[3]string) string // the CLI's tabwriter (2, 2, 2, ' ', 0) under ID, Tailnet, Account
var abTable = profilesTable([3]string{"a1a1", netA, "alice@example.com*"}, [3]string{"b2b2", netB, "alice@example.org"})

// onA is laptopEnv with fleetds A (build-a) and B (runner-b) saved, and Tailscale on A.
func onA(t *testing.T) (a, b *tailnetFleetdFake, ts *switchingTailscaled)

func TestNoTestRunsTheRealTailscale(t *testing.T) {
	if _, err := tailscaleCLI(); !errors.Is(err, tailnet.ErrNoCLI) {
		t.Fatalf("tests may reach a real tailscale: %v", err)
	}
}

func TestFindFleetByTailnetNameOrHost(t *testing.T) {
	all := []savedFleet{{Tailnet: netA, Host: "build-a", Label: "home"}, {Tailnet: netB, Host: "runner-b", Label: "office"}, {Tailnet: netC, Host: "runner-b"}}
	for _, c := range []struct{ q, want, err string }{
		{"EXAMPLE-A.TS.NET", netA, ""}, {"office", netB, ""}, {"build-a", netA, ""},
		{"runner-b", "", `"runner-b" is several fleets (example-b.ts.net, example-c.ts.net): name its tailnet`},
		{"nowhere", "", `no saved fleet is "nowhere": fleetctl fleets lists them`},
	} {
		// findFleet(all, c.q): .Tailnet == c.want, or err.Error() == c.err
	}
}

func TestFleetsUseRefusesOnAFleetHost(t *testing.T) {
	// two cases on onA(t) + fakeTailscale(abTable): FLEET_CONFIG=<temp>/fleet.yaml that exists → "fleet.yaml at";
	// FLEETD_URL=http://192.0.2.30:7878 → "FLEETD_URL is set".
	// err := run("fleets", []string{"use", netB}): contains "this machine is a fleet host (" + want and "would cut fleetd off"; calls() is empty
}

func TestFleetsUseNeedsTwoFleets(t *testing.T) // one saved: "only one fleet is saved (example-a.ts.net): nothing to switch to"; none: "no fleets saved"

func TestMatchProfile(t *testing.T) {
	netE := "example-e.ts.net"
	ps := []tailnet.Profile{{ID: "a1a1", Tailnet: netA, Account: "alice@example.com", Current: true}, {ID: "c3c3", Tailnet: "Example Org", Account: "carol@example.com"},
		{ID: "e5e5", Tailnet: netE, Account: "erin@example.com"}, {ID: "f6f6", Tailnet: netE, Account: "frank@example.com"}}
	for _, c := range []struct {
		name    string
		f       savedFleet
		want, err string
	}{
		{"by tailnet, any case", savedFleet{Tailnet: "EXAMPLE-A.ts.net"}, "a1a1", ""},
		{"by the account it was last seen on (a display name)", savedFleet{Tailnet: "org.example.com", Profile: "c3c3"}, "c3c3", ""},
		{"a remembered account that is gone", savedFleet{Tailnet: netA, Profile: "zzzz"}, "a1a1", ""},
		{"two accounts on one tailnet, one remembered", savedFleet{Tailnet: netE, Profile: "f6f6"}, "f6f6", ""},
		{"two accounts on one tailnet", savedFleet{Tailnet: netE}, "", "several Tailscale accounts here are on tailnet example-e.ts.net (e5e5 erin@example.com, f6f6 frank@example.com): run tailscale switch <ID> with the one you want"},
		{"none", savedFleet{Tailnet: netB}, "", "no Tailscale account here shows tailnet example-b.ts.net (it lists a1a1 example-a.ts.net, c3c3 Example Org, e5e5 example-e.ts.net, f6f6 example-e.ts.net)"},
	} {
		// p, byID, err := matchProfile(ps, c.f, "tailscale"): p.ID == c.want (byID true only for the two "remembered" cases), or strings.HasPrefix(err.Error(), c.err)
	}
}

func TestFleetsUseSwitchesTailscaleAndWaitsForWhoami(t *testing.T) {
	_, b, ts := onA(t)
	_, calls := fakeTailscale(t, ts, abTable, "", map[string]string{"b2b2": netB}, 0)
	out := captureStdout(t, func() error { return run("fleets", []string{"use", netB}) })
	if !strings.Contains(out, "now on tailnet example-b.ts.net: fleetd runner-b, as admin") {
		t.Fatalf("out %q", out)
	}
	if got := calls(); !reflect.DeepEqual(got, []string{"switch --list --json", "switch --list", "switch b2b2"}) {
		t.Fatalf("ran %q", got)
	}
	fa, _ := fleetOn(netA)
	fb, _ := fleetOn(netB)
	if fb.Profile != "b2b2" || fa.Profile != "a1a1" || b.count("/v1/whoami") == 0 {
		t.Fatalf("profiles %q %q, whoami %d", fa.Profile, fb.Profile, b.count("/v1/whoami"))
	}
	if l, ok := lastFleet(); !ok || l.Tailnet != netB {
		t.Fatalf("last %+v", l)
	}
}

func TestFleetsUseShowsTheCommandWhenTheSwitchFails(t *testing.T) // code 1: err contains "tailscale switch failed" and cli+" switch b2b2"; tailscaled still on netA
func TestFleetsUseWithoutATailscaleCLI(t *testing.T)             // CLI "off": err contains "pick tailnet example-b.ts.net in the Tailscale app's account menu" and "tailscale switch --list"
func TestFleetsUseGivesUpAfterTheWait(t *testing.T) {
	// switchWait=300ms, switchPoll=10ms (restored in Cleanup)
	// moves nil: err contains "Tailscale did not move to tailnet example-b.ts.net in 300ms (it is on example-a.ts.net)" and cli+" switch b2b2"
	// B's fleetd refusing (newTailnetFleetd scope "") and moves b2b2→netB: err contains "on tailnet example-b.ts.net, but its fleetd" and "did not answer in 300ms"
}
func TestASwitchThatLandsElsewhereSaysWhere(t *testing.T) {
	// B saved with Profile "b2b2"; moves b2b2→netC, switchWait 5s: err contains "Tailscale moved to tailnet example-c.ts.net, not example-b.ts.net" within 2 s,
	// and fleetOn(netB).Profile == "" (a remembered account that lands elsewhere is forgotten)
}
func TestFleetsUseWhenAlreadyThere(t *testing.T) // on netB: out contains "already on tailnet example-b.ts.net: fleetd runner-b"; calls() is empty
func TestFleetsNameLabelsAFleetAndConnectKeepsIt(t *testing.T) {
	// run("fleets", "name", netB, "office") → "tailnet example-b.ts.net is now called office"; fleetOn(netB).Label == "office"
	// saveFleet(savedFleet{Tailnet: netB, URL: "http://192.0.2.21:7878", Host: "runner-b"}) as connect does: Label still "office", URL updated
	// run("fleets") output contains "office"; run("fleets", "use", "office") resolves to netB (calls end with "switch b2b2")
	// run("fleets", "name", netB, "") → "tailnet example-b.ts.net has no name now"; Label == ""
}
```

The `fakeTailscale` mechanism, which the signature does not determine:
- It writes `list.txt`, `list.json` and `code` into a temp dir `d`, plus a 0755 script `d/tailscale`.
- The script appends `"$*"` to `d/calls`. It then `cat`s `list.json` for `switch --list --json`, or fails with `flag provided but not defined: -json` (exit 2) when that file is empty. It `cat`s `list.txt` for `switch --list`, and exits with `$(cat d/code)` for `switch *`.
- A goroutine stopped in `t.Cleanup` reads `d/calls` every 5 ms. On each new `switch <id>` line, when code is 0 and `moves[id]` is set, it calls `ts.switchTo(moves[id])`.
- The helper sets `FLEETCTL_TAILSCALE_CLI` with `t.Setenv`, and skips on Windows.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./cmd/fleetctl -run 'TestNoTestRunsTheRealTailscale|TestFindFleet|TestFleetsUse|TestMatchProfile|TestASwitchThatLands|TestFleetsName'`
Expected: FAIL, build failed with `undefined: tailscaleCLI` (and `findFleet`, `matchProfile`, …).

- [ ] **Step 3: Implement**

- **`matchProfile`** checks in order:
  1. the profile whose ID is `f.Profile`;
  2. otherwise, profiles whose `Tailnet` equals `f.Tailnet`, case-insensitively. Exactly one matches: use it. Several: the several-profiles copy. None: the no-profile copy.
- **`awaitFleet`** loops every `switchPoll` until `switchWait` runs out:
  - `tn, base := at(ctx)`.
  - If `tn == to.Tailnet && base != ""`, return `probeWhoami` (bounded at 3 s) once it answers; otherwise keep its error.
  - If `tn != "" && tn != to.Tailnet && tn != from`, return the elsewhere error at once.
  - When the time runs out, return not-moved if `tn != to.Tailnet`, else no-whoami.
- **`switchFleet`** runs each `tailscale` call under `context.WithTimeout(ctx, cliWait)`:
  1. `tailscaleCLI` → `tailnet.Profiles`.
  2. Learn the account it leaves: if `from` is a saved fleet and the Current profile's ID differs from its `Profile`, save it.
  3. `matchProfile` → `tailnet.Switch(p.ID)`.
  4. `awaitFleet`. A not-moved error gets `: run <cmd> switch <id>, or pick it in the Tailscale app` appended. On the elsewhere error, when `byID`, save `to.Profile = ""`.
  5. On success (tailscaled is on `to.Tailnet` and whoami answered): save `to.Profile = p.ID`, then `saveLast(to.Tailnet)` and `touchFleet`. The ID is never saved before the landing is confirmed.
- **`fleetsCmd`** gains two subcommands.
  - `use <fleet>`:
    1. `switchRefusal(loadFleets())`, then `findFleet`.
    2. `tailscaled()` (if it fails: no-tailscaled), then `from` from `upStatus`. A failure leaves `from` as `""`.
    3. If already there, print already and run nothing.
    4. Otherwise print the stderr line, then `switchFleet(ctx, to, from, tailscaledAt(ts))`, then the `now on…` line.
  - `name <fleet> <label>`: `findFleet`, set `Label`, `saveFleets`.
- **`printFleets`:** header `"  TAILNET\tNAME\tHOST\tURL\tPATH\tREACHED"`, with `-` when there is no name.
- **`fleetRow`:** gains `Dir string \`json:"dir"\``, set to `fleetDir(tailnet)`, so `fleets --json` says where a fleet's `operator.token` goes.
- **`main.go` usage:** replace the `fleets` lines with:
  ```
    fleets [--json] | fleets forget <tailnet>
                                        the fleetd saved for each tailnet, how traffic flows to the
                                        current one (direct, LAN | direct | relay <region>), when reached
    fleets use <fleet>                  switch Tailscale to that fleet's tailnet and wait until its fleetd
                                        answers (<fleet>: its tailnet, name or host; not on a fleet host)
    fleets name <fleet> <label>         a friendlier name for a fleet ("" clears it)
  ```
- **`guide.md:183`:** append to the same line, after "`fleets forget <tailnet>` drops one.": `` `fleets use <fleet>` switches Tailscale to that fleet's account (`tailscale switch`) and waits until its fleetd answers (never on a fleet host); `fleets name <fleet> <label>` names one; each fleet keeps its own operator token and TUI choices (`fleets --json` says where). ``

- [ ] **Step 4: Run the tests to verify they pass, with the guide's and the fleets tests**

Run: `go test ./cmd/fleetctl -run 'TestNoTestRunsTheRealTailscale|TestFindFleet|TestFleetsUse|TestMatchProfile|TestASwitchThatLands|TestFleetsName|TestFleetsLists' && go test ./internal/guide`
Expected: two `ok` lines.

- [ ] **Step 5: Commit**

```bash
git add cmd/fleetctl/fleets.go cmd/fleetctl/main.go cmd/fleetctl/fleets_switch_test.go internal/guide/guide.md
git commit -m "fleetctl: fleets use switches Tailscale to another saved fleet and waits for its fleetd; fleets name labels one" -m "Co-Authored by MelloB's coding agent <build@mellob.in>"
```

---

### Task 5: The TUI's contract and the fleet-changed message

**Files:**
- Modify: `fleet/internal/tui/tui.go:30-143`, adding `Options.Fleets`, `Ctx.FleetCtx` and `Ctx.FleetGen`, the new types, and `gen` on `SnapshotMsg` and `WatchErrMsg`
- Create: `fleet/internal/tui/fleet_switch.go`
- Modify: `fleet/internal/tui/app.go`:
  - `App` struct: `fleetStop`
  - `newApp`
  - `Init`
  - `watch` (gen and the fleet's context)
  - `retryMsg{gen}`
  - `update`: `FleetChangedMsg` and the `fromOldFleet` drop
- Modify: `fleet/internal/tui/tab_sessions.go`:
  - `:41` `deskListMsg` gains `gen`
  - `:385` `newTermMgr(c.onFleet(), …)`
  - `:513-520` the poll stamps `gen` and uses `c.onFleet()`
  - `take` drops a stale gen
- Test: `fleet/internal/tui/fleet_switch_test.go` (new)

**Interfaces:**
- Consumes: `newProjState()`, `(*projState).stop()` and `.start(*Ctx)`, fields `id`, `listed`, `now`, `termSize` (`project.go`); `leadsMsg` and its `err` field (`leads.go`); `filesTab.xf`, `xfers.all()`, `xfer.set`, `xfer.cancel`, `xfer.state` (`tab_files.go`, `files_xfer.go`); the `err` field of `filesListMsg`, `filesOpMsg`, `screensMsg`, `taskMsg`, `accessMsg`, `awsMsg`. All are read only; none of those files is edited.
- Produces (`tui.go`):
  ```go
  type FleetChoice struct {
  	Tailnet string
  	Label   string    // fleetctl fleets name's; "" none
  	Host    string    // fleetd's peer
  	Reached time.Time // when its fleetd last answered; zero never
  	Current bool      // the one followed now
  }
  // Fleets is the followed fleet and the saved others; nil when the TUI follows none (fleet host, FLEETD_URL, demo).
  type Fleets interface {
  	Changed() <-chan struct{}                        // closed when the followed fleet changes; a new one each change
  	State() (desk, files string)                     // the followed fleet's own state files
  	List() []FleetChoice                             // nil where switching is not allowed; read on each use
  	Switch(ctx context.Context, tailnet string) error // returns once that fleet answers whoami, or why not (with the command)
  }
  var ErrFleetChanged = errors.New("the fleet changed: this answer was for the one before")
  type FleetChangedMsg struct{}
  // Options: Fleets Fleets
  // Ctx: FleetCtx context.Context // ends when the fleet changes; nil in tests that build a Ctx by hand
  //      FleetGen int             // +1 each change
  // SnapshotMsg and WatchErrMsg gain an unexported `gen int`: the FleetGen of the watch that sent them (0 when built by hand)
  ```
  `fleet_switch.go`:
  ```go
  func (c *Ctx) onFleet() context.Context  // FleetCtx, else context.Background()
  func (a *App) waitFleet() tea.Cmd        // takes Changed() now; FleetChangedMsg when it closes, nil msg when a.ctx ends
  func (a *App) fleetChanged() tea.Cmd
  func (a *App) fromOldFleet(msg tea.Msg) bool // a reply for state the change dropped
  func stopTransfers(tabs []Tab)           // cancel running Files transfers, mark queued ones cancelled
  ```
  `app.go`:
  - `watch(since)` captures `g := a.c.FleetGen` and `ctx := a.c.onFleet()`. It sends `SnapshotMsg{…, gen: g}` or `WatchErrMsg{…, gen: g}`, and nil when ctx has ended.
  - `retryMsg` becomes `retryMsg{gen int}`, stamped where `WatchErrMsg` is handled.
- **`fleetChanged` steps, in order:**
  1. `wait := a.waitFleet()`, taking the next `Changed()` channel before anything is read.
  2. `a.fleetStop()`, then a new `a.c.FleetCtx, a.fleetStop = context.WithCancel(a.ctx)`, then `a.c.FleetGen++`. The old watch chain's call ends here and sends nothing.
  3. `stopTransfers(a.allTabs())`.
  4. `a.c.DeskState, a.c.FilesState = a.opts.Fleets.State()`.
  5. `a.tabs = defaultTabs()`.
  6. Replace the project view: `old := a.proj; old.stop(); a.proj = newProjState(); a.proj.now = a.opts.Now; a.proj.termSize = old.termSize`. If `a.inProj`, set `a.active = 0`.
  7. Clear `a.c.Snap`, `a.since`, `a.err` and `a.back`, so no worker or role of the old fleet is drawn. Clear `a.c.Leads`, `a.leadsOut`, `a.leadsAt` and `a.c.Selected`, and set `a.c.Working = &Samples{}`.
  8. Return a batch of `wait`, exactly one `a.watch(0)` (the only chain from now on), `a.current().Update(tea.WindowSizeMsg{…})`, and, when `a.inProj`, `a.proj.start(&a.c)`.
- **`fromOldFleet`** is true for:
  - a `SnapshotMsg`, `WatchErrMsg` or `retryMsg` whose `gen != a.c.FleetGen`;
  - a `ToastMsg` with `Err` set whose text contains `ErrFleetChanged.Error()`;
  - any of these whose `.err` is `errors.Is(…, ErrFleetChanged)`. All are read only, never edited:
    - `leadsMsg`
    - `projListMsg`, `projDetailMsg`, `projJobsMsg`, `projThreadsMsg`, `projApprovalsMsg`, `projViewsMsg`
    - `filesListMsg`, `filesOpMsg`
    - `screensMsg`, `taskMsg`, `accessMsg`, `awsMsg`

  `App.update` returns early on it, before the switch.

- [ ] **Step 1: Write the failing tests**

```go
type fakeFleets struct {
	mu          sync.Mutex
	rows        []FleetChoice
	ch          chan struct{}
	desk, files string
	asked       []string
	err         error
	hold        chan struct{} // non-nil: Switch waits for it
}
func newFakeFleets(rows ...FleetChoice) *fakeFleets
func (f *fakeFleets) change() // close ch, make a new one
// + Changed, State, List, Switch (records tailnet in asked, returns err)

type countingClient struct {
	fleetapi.Client
	watches atomic.Int32
}
func (c *countingClient) Watch(ctx context.Context, since uint64) (*fleetapi.Snapshot, error) // counts, then the Fake's

// switchApp is a 160×40 app on a Fake behind countingClient, with fl, after its first snapshot.
func switchApp(t *testing.T, fl Fleets) (*App, *countingClient)

func TestTheAppWaitsForAFleetChange(t *testing.T) {
	fl := newFakeFleets()
	a, _ := switchApp(t, fl)
	cmd := a.waitFleet()
	fl.change()
	if msgs := runCmd(cmd); len(msgs) != 1 || msgs[0] != (FleetChangedMsg{}) {
		t.Fatalf("got %v", msgs)
	}
}

func TestAFleetChangeStartsTheTabsOver(t *testing.T) {
	fl := newFakeFleets()
	fl.desk, fl.files = filepath.Join(t.TempDir(), "b-desk.json"), filepath.Join(t.TempDir(), "b-files.json")
	a, cc := switchApp(t, fl)
	a.c.Leads, a.c.Selected, a.proj.id, a.leadsOut = map[string]string{"lead-a": "proj-a"}, "agent-01", "proj-a", true
	oldTabs, oldProj, oldCtx := slices.Clone(a.tabs), a.proj, a.c.FleetCtx
	n := cc.watches.Load()
	_, cmd := a.Update(FleetChangedMsg{})
	runCmd(cmd)
	if a.c.Leads != nil || a.c.Selected != "" || a.proj == oldProj || a.proj.id != "" || a.leadsOut {
		t.Fatal("the old fleet's leads, selection or project stayed")
	}
	for i := range a.tabs {
		if a.tabs[i] == oldTabs[i] {
			t.Errorf("tab %s kept its state", a.tabs[i].Title())
		}
	}
	if oldCtx.Err() == nil || a.c.FleetCtx.Err() != nil || a.c.FleetGen != 1 {
		t.Fatal("the old fleet's context lives on, or the new one is dead")
	}
	if a.c.DeskState != fl.desk || a.c.FilesState != fl.files {
		t.Fatalf("state files %q %q", a.c.DeskState, a.c.FilesState)
	}
	if got := cc.watches.Load() - n; got != 1 {
		t.Fatalf("%d watches started, want exactly one", got)
	}
	if a.c.Snap != nil || a.since != 0 || a.err != nil {
		t.Fatal("the old fleet's snapshot is still drawn")
	}
	if !strings.Contains(ansi.Strip(view(a)), "connecting to fleetd…") {
		t.Fatal("no wait for the new fleet")
	}
}

func TestAFleetChangeStopsTheOldFleetsWork(t *testing.T) {
	// d, _ := a.desk(); d.Update(FrameMsg{}, &a.c) so its termMgr exists; old := d.mgr.ctx
	// ft := the *filesTab in a.tabs; running := &xfer{}; ft.xf.add(running); running.state.Store(xferRunning)
	// cancelled := false; running.set(func(x *xfer) { x.cancel = func() { cancelled = true } }); queued := &xfer{}; ft.xf.add(queued)
	// a.Update(FleetChangedMsg{})
	// old.Err() != nil; cancelled; queued.state.Load() == xferCancelled
}

func TestRepliesForTheOldFleetAreDropped(t *testing.T) {
	// after a.Update(FleetChangedMsg{}):
	// a.Update(leadsMsg{list: []fleetapi.ProjectSummary{{ID: "proj-a", Lead: "lead-a"}}, err: fmt.Errorf("projects: %w", ErrFleetChanged)}): a.c.Leads == nil && a.leadsAt.IsZero()
	// a.Update(projListMsg{err: ErrFleetChanged}): !a.proj.listed
	// a.Update(ToastMsg{Text: "tasks: " + ErrFleetChanged.Error(), Err: true}): a.toast.Text == ""
	// d, _ := a.desk(); d.Update(deskListMsg{list: &fleetapi.DeskList{Version: "v-a"}, gen: 0}, &a.c): d.list == nil
	// d.Update(deskListMsg{list: &fleetapi.DeskList{Version: "v-b"}, gen: 1}, &a.c): d.list.Version == "v-b"
	// a.Update(SnapshotMsg{Snap: oldSnap}) (gen 0): a.c.Snap == nil; _, cmd := a.Update(retryMsg{gen: 0}): runCmd(cmd) starts no Watch
	// a.Update(SnapshotMsg{Snap: newSnap, gen: 1}): a.c.Snap == newSnap
	// a.Update(xferDoneMsg{id: 1}) (an old transfer's): no panic, and the fresh Files tab's xf.all() is empty
	// for each of filesListMsg, filesOpMsg, screensMsg, taskMsg, accessMsg, awsMsg, projDetailMsg:
	//   a.fromOldFleet(<it with err: fmt.Errorf("x: %w", ErrFleetChanged)>) is true; with err: errors.New("x") it is false
}

func TestTheDeskBindsItsWorkToTheFleet(t *testing.T) {
	fc, cancel := context.WithCancel(context.Background())
	spy := &deskWatchSpy{Client: fleetapi.NewFake(fleetapi.RoleAdmin, clock), got: make(chan context.Context, 1)} // DeskWatch: send ctx, wait for it to end, return ctx.Err()
	d := newSessions().(*deskTab)
	c := &Ctx{Client: spy, Now: testNow, FleetCtx: fc, FleetGen: 3}
	done := make(chan tea.Msg, 1)
	cmd := d.poll(c)
	go func() { done <- cmd() }()
	<-spy.got
	cancel()
	select {
	case m := <-done:
		if dm := m.(deskListMsg); dm.gen != 3 || !errors.Is(dm.err, context.Canceled) {
			t.Fatalf("%+v", dm)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the desk's long poll outlived its fleet")
	}
	d.Update(FrameMsg{}, c)
	if d.mgr.ctx != context.Context(fc) {
		t.Fatal("the terminals are not bound to the fleet")
	}
}
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/tui -run 'TestTheAppWaitsForAFleetChange|TestAFleetChange|TestRepliesForTheOldFleet|TestTheDeskBindsItsWork'`
Expected: FAIL, build failed with `undefined: FleetChangedMsg`.

- [ ] **Step 3: Implement**

- Add the types to `tui.go`, and write `fleet_switch.go` as specified above.
- **`newApp`:** `a.c.FleetCtx, a.fleetStop = context.WithCancel(ctx)`.
- **`Init`:** append `a.waitFleet()` when `opts.Fleets != nil`.
- **`update`:** begin with `if a.fromOldFleet(msg) { return a, nil }`, then add `case FleetChangedMsg: return a, a.fleetChanged()`. Make `watch` and `retryMsg` carry the gen, as specified above.
- **`tab_sessions.go`:** `deskListMsg{list, err, gen int}`. The poll uses `cl.DeskWatch(c.onFleet(), since)` and stamps `gen: c.FleetGen`. `take` returns nil at once when `m.gen != c.FleetGen`. `newTermMgr(c.onFleet(), c.Client)`.

- [ ] **Step 4: Run the package's tests to verify they pass** (golden views and the existing desk and leads tests included)

Run: `go test ./internal/tui`
Expected: `ok  github.com/MelloB1989/karmax/fleet/internal/tui`

- [ ] **Step 5: Commit**

```bash
git add internal/tui/tui.go internal/tui/app.go internal/tui/tab_sessions.go internal/tui/fleet_switch.go internal/tui/fleet_switch_test.go
git commit -m "tui: a fleet change cancels the old fleet's desk poll, terminals, transfers and replies, and starts the tabs over" -m "Co-Authored by MelloB's coding agent <build@mellob.in>"
```

---

### Task 6: The fleet picker (key `F`)

**Files:**
- Create: `fleet/internal/tui/fleet_picker.go`
- Modify: `fleet/internal/tui/app.go` in these places:
  - the `App` fields
  - `key` (`F`, and routing while the picker is open)
  - `render` and `body` (the picker in place of the body, also over a fullscreen tab)
  - `top` (pending in the header)
  - `helpView` (an `F` row only when offered)
  - `update` (`fleetSwitchedMsg`)
- Test: `fleet/internal/tui/fleet_picker_test.go`

**Interfaces:**
- Consumes: `Fleets`, `FleetChoice` (Task 5); `keyIs`, `Age`, `block`, `Fit`, `paint`, `Theme` (existing).
- Produces:
  ```go
  type fleetPicker struct {
  	rows []FleetChoice
  	cur  int    // starts on the current fleet
  	err  string // the last switch's failure, whole: it carries the command to run
  }
  type fleetSwitchedMsg struct{ tailnet string; err error }
  // App fields: picker *fleetPicker; switching string // the tailnet a switch is pending for
  func (a *App) canSwitch() bool            // opts.Fleets != nil && len(opts.Fleets.List()) > 1, asked on each use
  func (a *App) openPicker(errText string)  // fresh rows from List()
  func (a *App) pickerKey(k string) tea.Cmd // up/k, down/j, enter, esc/q close; ctrl+c still quits
  func (a *App) switched(m fleetSwitchedMsg) tea.Cmd
  func (p *fleetPicker) view(t *Theme, now time.Time, pending string, w, h int) string // exactly w×h
  ```
- **Behaviour.**
  - `F` is handled with the app's other keys under `!tab.Capturing()`, and only when `canSwitch()`. Otherwise it falls through to the tab, so the key is absent.
  - While `a.picker != nil`, `key` sends every key to `pickerKey` before the rawer check.
  - Enter on a non-current row while nothing is pending: `a.switching = row.Tailnet`, then a command that runs `Fleets.Switch(a.ctx, tailnet)` and returns `fleetSwitchedMsg`. Enter on the current row closes the picker with the toast `already on <tailnet>`. Enter while pending does nothing.
  - `switched`: clears `a.switching`. On an error it opens the picker again if closed and sets `err`. On success it closes the picker; the follower's own notice says where it is.
- **Copy.**
  - Title: `Fleets`.
  - Each row: `●` or a space, the tailnet, the label, the host, then `reached <Age> ago` or `never reached`.
  - Pending: `switching to <tailnet>…`.
  - The error is `✕ ` plus the whole text, wrapped to the width and never cut to one line.
  - Footer: `↑↓ choose · ⏎ switch · esc close`.
  - The header's fleet segment shows `switching to <tailnet>…` while pending.
  - Help row: `F`, `switch fleets: another tailnet's (Tailscale switches)`.

- [ ] **Step 1: Write the failing tests**

```go
var (
	rowA = FleetChoice{Tailnet: "example-a.ts.net", Label: "home", Host: "build-a", Reached: testNow.Add(-2 * time.Minute), Current: true}
	rowB = FleetChoice{Tailnet: "example-b.ts.net", Host: "runner-b"}
)

func TestTheFleetKeyIsOnlyThereWithTwoFleets(t *testing.T) {
	for _, c := range []struct {
		name string
		fl   Fleets
		open bool
	}{{"following none", nil, false}, {"one fleet", newFakeFleets(rowA), false}, {"two fleets", newFakeFleets(rowA, rowB), true}} {
		t.Run(c.name, func(t *testing.T) {
			a, _ := switchApp(t, c.fl)
			press(a, "?")
			help := ansi.Strip(view(a))
			press(a, "esc")
			if strings.Contains(help, "switch fleets") != c.open {
				t.Fatalf("help:\n%s", help)
			}
			press(a, "F")
			if (a.picker != nil) != c.open {
				t.Fatalf("picker open %v", a.picker != nil)
			}
		})
	}
}

func TestThePickerSwitchesAndWaitsForTheFleet(t *testing.T) {
	fl := newFakeFleets(rowA, rowB)
	a, _ := switchApp(t, fl)
	press(a, "F")
	v := ansi.Strip(view(a))
	for _, want := range []string{"Fleets", "example-a.ts.net", "home", "build-a", "reached 2m ago", "example-b.ts.net", "runner-b", "never reached", "⏎ switch"} {
		if !strings.Contains(v, want) {
			t.Fatalf("no %q in\n%s", want, v)
		}
	}
	press(a, "down")
	cmd := a.key(keyMsg("enter"))
	if a.switching != "example-b.ts.net" || !strings.Contains(ansi.Strip(view(a)), "switching to example-b.ts.net…") {
		t.Fatal("no pending state")
	}
	msgs := runCmd(cmd)
	if len(msgs) != 1 || !slices.Equal(fl.asked, []string{"example-b.ts.net"}) {
		t.Fatalf("msgs %v asked %v", msgs, fl.asked)
	}
	a.Update(msgs[0])
	if a.picker != nil || a.switching != "" {
		t.Fatal("still open or pending after the fleet answered")
	}
}

func TestAFailedSwitchShowsTheCommand(t *testing.T) {
	// fl.err = errors.New("no Tailscale account here shows tailnet example-b.ts.net (it lists a1a1 example-a.ts.net): run tailscale switch <ID> of its account, or tailscale login to add it")
	// down, enter, run the cmd, Update(msg): a.picker != nil, a.switching == "", the view at 160 wide contains "run tailscale switch <ID> of its account"
}

func TestEscKeepsASwitchGoing(t *testing.T) {
	// fl.hold = make(chan struct{}); down, enter → cmd; press(a, "esc"): a.picker == nil, header line 0 contains "switching to example-b.ts.net…"
	// fl.err = errors.New("tailscale switch failed (exit status 1): run tailscale switch b2b2"); close(fl.hold); a.Update(runCmd(cmd)[0])
	// a.picker != nil and the view contains "run tailscale switch b2b2"
}

func TestEnterOnTheCurrentFleetDoesNotSwitch(t *testing.T) // F, enter (cursor on rowA): the cmd's msg is ToastMsg{Text: "already on example-a.ts.net"}; fl.asked empty
func TestThePickerTakesTheKeys(t *testing.T)               // F; press "2", "tab", "q": a.active unchanged, the app did not quit, and "q" closed the picker
```

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./internal/tui -run 'TestTheFleetKey|TestThePicker|TestAFailedSwitch|TestEscKeeps|TestEnterOnTheCurrentFleet'`
Expected: FAIL, build failed with `a.picker undefined`.

- [ ] **Step 3: Implement `fleet_picker.go` and the `app.go` hooks, as specified above**

- [ ] **Step 4: Run the package's tests to verify they pass** (golden views unchanged: no Fleets there)

Run: `go test ./internal/tui`
Expected: `ok  github.com/MelloB1989/karmax/fleet/internal/tui`

- [ ] **Step 5: Commit**

```bash
git add internal/tui/fleet_picker.go internal/tui/fleet_picker_test.go internal/tui/app.go
git commit -m "tui: F picks another saved fleet; Tailscale switches and the picker waits for the new fleetd" -m "Co-Authored by MelloB's coding agent <build@mellob.in>"
```

---

### Task 7: Wire the follower to the TUI, and drop calls cut off by a change

**Files:**
- Modify: `fleet/cmd/fleetctl/tui_fleet.go`, which gets `current()`, `saveLast` on a swap, and the `tuiFleets` adapter
- Modify: `fleet/cmd/fleetctl/tui.go`:
  - `:75-83` `opts.Fleets`
  - `:177-240` `apiClient.do`: one client per call, cancelled on a change
- Modify: `fleet/internal/guide/guide.md:183` (in place)
- Modify: `docs/AGENT-FLEET.md`, the sentence "kept in the user config directory (`fleetctl/desk-ui.json`)" (about line 1018)
- Test: `fleet/cmd/fleetctl/tui_switch_test.go` (new)

**Interfaces:**
- Consumes:
  - from Task 5: `tui.Fleets`, `tui.FleetChoice`, `tui.ErrFleetChanged`
  - from Task 4: `switchFleet`, `fleetHost`
  - from Task 2: `statePaths`, `saveLast`
  - existing: `loadFleets`
- Produces:
  ```go
  func (f *follower) current() (*client, <-chan struct{}) // the client and the gen it belongs to, under one lock
  func (a *apiClient) at() (*client, <-chan struct{})     // a.f.current(), else (a.c, nil)
  type tuiFleets struct{ f *follower }                    // tui.Fleets
  func (t tuiFleets) Changed() <-chan struct{}            // the follower's current gen
  func (t tuiFleets) State() (desk, files string)         // statePaths(t.f.client().tailnet)
  func (t tuiFleets) List() []tui.FleetChoice             // nil when fleetHost() != ""; Current: Tailnet == the followed tailnet
  func (t tuiFleets) Switch(ctx context.Context, tailnet string) error // switchFleet with at = the follower's client (tailnet, base)
  ```
- **The algorithm for `apiClient.do`:**
  1. `c, gen := a.at()` once, and use only `c` for the base, the token, the agent header and the error text.
  2. When `gen != nil`, derive a context that is cancelled when `gen` closes.
  3. After the round trip, if `gen` has closed, return `fmt.Errorf("%s %s: %w", method, path, tui.ErrFleetChanged)` whatever the answer was.
- **`follower.poll`:** after a swap to a found fleet, call `saveLast(st.Tailnet)`.
- **`tuiCmd`:** when the follower is made, `opts.Fleets = tuiFleets{ac.f}`.

- [ ] **Step 1: Write the failing tests**

```go
func TestTheTUISwitchesThroughTailscale(t *testing.T) {
	_, b, ts := onA(t)
	_, calls := fakeTailscale(t, ts, abTable, "", map[string]string{"b2b2": netB}, 0)
	setFollowEvery(t, 20*time.Millisecond)
	c, err := newClient()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f := newFollower(&tailnet.Local{Socket: ts.sock}, c, "build-a")
	go f.run(ctx)
	tf := tuiFleets{f}
	rows := tf.List()
	if len(rows) != 2 || !rows[0].Current || rows[0].Tailnet != netA || rows[1].Host != "runner-b" {
		t.Fatalf("rows %+v", rows)
	}
	changed := tf.Changed()
	if err := tf.Switch(ctx, netB); err != nil {
		t.Fatal(err)
	}
	select {
	case <-changed:
	default:
		t.Fatal("the follower's generation did not end")
	}
	if f.client().base != b.srv.URL || b.count("/v1/whoami") == 0 || !slices.Contains(calls(), "switch b2b2") {
		t.Fatalf("on %s, whoami %d, calls %q", f.client().base, b.count("/v1/whoami"), calls())
	}
	if desk, _ := tf.State(); !strings.Contains(desk, filepath.Join("fleets", netB)) {
		t.Fatalf("state %q", desk)
	}
	if l, _ := lastFleet(); l.Tailnet != netB {
		t.Fatalf("last %q", l.Tailnet)
	}
}

func TestTheTUIOffersNoSwitchOnAFleetHost(t *testing.T) // onA; FLEET_CONFIG=<temp>/fleet.yaml that exists: tuiFleets{f}.List() == nil; same with FLEETD_URL set

func TestACallInFlightWhenTheFleetChangesIsDropped(t *testing.T) {
	// laptopEnv; A saved at an httptest server whose /v1/tasks/t-1 blocks until its request ends; B a newTailnetFleetd; Tailscale on A
	// ac := &apiClient{c: c, f: newFollower(...)}; go ac.Task(ctx, "t-1"); time.Sleep(50ms); ts.switchTo(netB); ac.f.poll(ctx)
	// the call returns within 2 s with errors.Is(err, tui.ErrFleetChanged); b.count("/v1/tasks/t-1") == 0
}
```

`setFollowEvery` sets `followEvery` and restores it in `t.Cleanup`, as `TestTheTUIFollowsTheTailnet` does inline.

- [ ] **Step 2: Run the tests to verify they fail**

Run: `go test ./cmd/fleetctl -run 'TestTheTUISwitchesThroughTailscale|TestTheTUIOffersNoSwitch|TestACallInFlightWhenTheFleetChanges'`
Expected: FAIL, build failed with `undefined: tuiFleets`.

- [ ] **Step 3: Implement, as specified above**

Docs, edited in place:
- **`guide.md:183`:** append `; in \`fleetctl tui\`, \`F\` picks the fleet (offered with two or more saved, never on a fleet host)`.
- **`AGENT-FLEET.md`:** change "kept in the user config directory (`fleetctl/desk-ui.json`)" to "kept per fleet in the user config directory (`fleetctl/fleets/<tailnet>/desk-ui.json`; on a fleet host, `fleetctl/desk-ui.json`)".

- [ ] **Step 4: Run the tests to verify they pass, with every follower and TUI test in the package**

Run: `go test ./cmd/fleetctl -run 'TUI|Follow|Switch|Fleet|Token|Operator' && go test ./internal/guide`
Expected: two `ok` lines.

- [ ] **Step 5: Commit**

```bash
git add cmd/fleetctl/tui_fleet.go cmd/fleetctl/tui.go cmd/fleetctl/tui_switch_test.go internal/guide/guide.md ../docs/AGENT-FLEET.md
git commit -m "fleetctl: the TUI follows a switch it asked for, and a call cut off by a fleet change returns no answer from the old fleet" -m "Co-Authored by MelloB's coding agent <build@mellob.in>"
```

---

## Final verification

- [ ] Run `go vet ./... && go test -race ./...` in `fleet/` on the build host through `kbuild`. Expected: no vet output, and every package `ok`.
- [ ] Run `git diff "$BASE" -- . ../docs/AGENT-FLEET.md | grep -nE '^\+.*(192\.168\.|10\.[0-9]+\.[0-9]+\.[0-9]+|/home/|/Users/|@gmail)'`. Expected: no output.
- [ ] Run `git diff --stat "$BASE"`. Expected: only the files under "Files you may modify" plus the new tests.

## Needs from the other track (project close)

None of this plan's changes land in that track's files. It relies on these, and asks that track to keep them:

- **The project view's constructors and fields.** `newProjState()`, `(*projState).stop()`, `.start(*Ctx)` and the fields `id`, `listed`, `now` and `termSize`. `app.go` rebuilds the project view from them on a fleet change.
- **The `err error` field on reply messages.** It must stay on `projListMsg`, `projDetailMsg`, `projJobsMsg`, `projThreadsMsg`, `projApprovalsMsg` and `projViewsMsg` (`project.go`), and on `leadsMsg` (`leads.go`), because `(*App).fromOldFleet` in `fleet_switch.go` reads it. It also reads the `err` field of `filesListMsg`, `filesOpMsg`, `screensMsg`, `taskMsg`, `accessMsg` and `awsMsg`, whose files no track owns. If that track adds a message carrying a fleetd reply, it needs an `err` field and a line in `fromOldFleet`. Say so on merge.
- **`tui_projects.go:100` stays `a.cur().asOperator()`.** The fix is inside `asOperator`.
- **`F` is taken at the app level.** The archive desk must not bind it.
- **Optional, not needed by this plan's tests:** stamp `projListMsg` and `leadsMsg` with `c.FleetGen` and drop mismatches. That closes the window of a few milliseconds in which a successful reply from the old fleet can land after `FleetChangedMsg` and show until the next refresh.

## Outside both file lists (left as they are; for whoever owns them)

- **Requests that bypass `apiClient.do`.** `cmd/fleetctl/tui_files.go` (`send`, `bulk`, `filesDo`) and `tui_desk.go` (`DeskPaste`, `DeskTerm`) read `a.cur()` on each request, and `send` does so on each transfer chunk.
  - This plan cancels Files transfers on a change (Task 5), and the terminals end with `FleetCtx`.
  - Still open: a chunk or paste that starts in the moment between Tailscale moving and `FleetChangedMsg` can reach the new fleet.
  - Also still open: an old transfer's `xferDoneMsg{id}` can share an id with a fresh tab's first transfer. The Files tab handles it as that transfer's news, which costs only an early refresh.
  - Suggested fix: take `a.cur()` once per transfer and pass the client down.
- **One-off calls on `context.Background()`.** These are in `tab_files.go`, `tab_access.go`, `tab_tasks.go`, `desk_form.go`, `desk_paste.go` and `forms.go`. Through `apiClient.do` they still end with `ErrFleetChanged`, and `fromOldFleet` drops their replies and toasts. A successful reply that lands in the few milliseconds before `FleetChangedMsg` is not dropped. It shows in the fresh tab until that tab's next refresh.
- **`testmain_test.go` is unchanged.** The fail-closed guards are `init()`s in `fleets_switch_test.go` (the CLI) and `fleets_test.go` (the single token).

## Self-review

1. **Spec coverage.**

   | Spec item | Task |
   |---|---|
   | Entry points | 4 (CLI), 6 (key) |
   | Only with more than one fleet and not a fleet host | 4 (`switchRefusal`), 6 (`canSwitch`), 7 (`List` nil on a host) |
   | Profile match, switch, macOS CLI | 1 and 4 |
   | Exact command on failure, and keep following | 4 (copy), 6 (picker shows it whole) |
   | Tailscale is the source of truth | 7 (only the follower swaps) |
   | "switching to X…" until whoami, error after 30 s | 4 (`awaitFleet`), 6 |
   | Fleet-changed message: cancel, clear, reload | 5 and 7 |
   | Per-fleet `operator.token`, `desk-ui.json`, `files-ui.json`, `server` fallback | 2 and 3 |
   | Migration | 2 |
   | Names in the picker, `fleets name` | 4 and 6 |
   | Anti-goals | 3, 4 and 7 |
   | Testing: fake LocalAPI and fake CLI | 4 and 7 |

2. **Steps.** Each code step names its signatures and the values the spec pins. Bodies appear only for the parser, the migration, the wait loop, `fleetChanged`, `apiClient.do` and the fake CLI, because no signature or test determines them.
3. **Consistency.** These names match across tasks: `fleetFile`/`tokenFile`, `statePaths`, `saveLast`/`lastFleet`, `switchFleet`/`awaitFleet`/`fleetAt`, `tui.Fleets`/`FleetChoice`/`ErrFleetChanged`/`FleetChangedMsg`, `Ctx.FleetCtx`/`FleetGen`, `deskListMsg.gen`, and `fakeFleets`/`switchApp`, which are shared by the Task 5 and Task 6 tests.
4. **Review Focus.** Each of the five lines has its test in the task that owns the code.
5. **Proportion.** The spec stays small because the brief added the CLI parsing, the migration and the token rule. The code blocks are tests and signatures.
