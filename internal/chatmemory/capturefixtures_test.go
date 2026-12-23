package chatmemory

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/chatlog"
)

// The made-up sessions every capture test reads. Names, keys and directories
// are invented; the key is a fake of the shape a secret filter knows.

const (
	dirAcme     = "/home/op/code/acme-shop"
	dirPersonal = "/home/op/code/garden-notes"
	dirKarmax   = "/home/op/karmax-home"
	// fakeKey has the shape of an API key and is nobody's.
	fakeKey = "sk-ant-api03-Zx9Qw8Er7Ty6Ui5Op4As3Df2Gh1Jk0LzXcVbNm"
)

var capT0 = time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)

// rec is one transcript line.
type rec map[string]any

func userLine(session, id, cwd string, at time.Time, text string) rec {
	return rec{"type": "user", "uuid": id, "sessionId": session, "cwd": cwd, "timestamp": at.Format(time.RFC3339Nano),
		"entrypoint": "cli", "message": map[string]any{"role": "user", "content": text}}
}

func assistantLine(session, id, cwd string, at time.Time, text string) rec {
	return rec{"type": "assistant", "uuid": id, "sessionId": session, "cwd": cwd, "timestamp": at.Format(time.RFC3339Nano),
		"entrypoint": "cli", "message": map[string]any{"role": "assistant",
			"content": []map[string]any{{"type": "text", "text": text}}}}
}

func toolUseLine(session, id, cwd string, at time.Time, cmd string) rec {
	return rec{"type": "assistant", "uuid": id, "sessionId": session, "cwd": cwd, "timestamp": at.Format(time.RFC3339Nano),
		"message": map[string]any{"role": "assistant",
			"content": []map[string]any{{"type": "tool_use", "id": "tu_" + id, "name": "Bash", "input": map[string]any{"command": cmd}}}}}
}

func toolResultLine(session, id, cwd string, at time.Time, out string) rec {
	return rec{"type": "user", "uuid": id, "sessionId": session, "cwd": cwd, "timestamp": at.Format(time.RFC3339Nano),
		"toolUseResult": map[string]any{"stdout": out},
		"message": map[string]any{"role": "user",
			"content": []map[string]any{{"type": "tool_result", "tool_use_id": "tu_x", "content": out}}}}
}

// session is one made-up transcript and how it is listed.
type session struct {
	id    string
	cwd   string
	lines []rec
	// raw is appended after the lines as is (a line cut mid-write).
	raw string
	// live: the session is still open, with this status and last activity.
	live   string
	liveAt time.Time
	// entrypoint "sdk-cli" makes a programmatic session.
	entrypoint string
	// ended is the file's modification time for an ended session.
	ended time.Time
}

// fixtures are the made-up sessions, at least 12, in every shape capture meets.
func fixtures(now time.Time) []session {
	at := func(m int) time.Time { return capT0.Add(time.Duration(m) * time.Minute) }
	var out []session

	// 1. Long: many turns, two lasting facts among progress chatter.
	long := session{id: "s01-long", cwd: dirAcme, ended: now.Add(-time.Hour)}
	for i := 0; i < 30; i++ {
		long.lines = append(long.lines,
			userLine(long.id, fmt.Sprintf("l%02du", i), dirAcme, at(i*2), fmt.Sprintf("step %d: keep going", i)),
			assistantLine(long.id, fmt.Sprintf("l%02da", i), dirAcme, at(i*2+1), fmt.Sprintf("Done with step %d, tests pass.", i)))
	}
	long.lines = append(long.lines,
		userLine(long.id, "l99u", dirAcme, at(70), "We decided: the shop's checkout stays on Postgres, no more talk of moving to Mongo."),
		assistantLine(long.id, "l99a", dirAcme, at(71), "Understood. I prefer small commits, you said, so I'll keep them small."))
	out = append(out, long)

	// 2. Empty: a file with nothing in it.
	out = append(out, session{id: "s02-empty", cwd: dirAcme, ended: now.Add(-time.Hour)})

	// 3 and 4. Resumed: the second file carries the first one's turns under
	// the first one's id, then turns of its own.
	first := session{id: "s03-first", cwd: dirAcme, ended: now.Add(-3 * time.Hour), lines: []rec{
		userLine("s03-first", "r1u", dirAcme, at(100), "Asha Rao is the acme-shop release manager from January."),
		assistantLine("s03-first", "r1a", dirAcme, at(101), "Noted."),
	}}
	resumed := session{id: "s04-resumed", cwd: dirAcme, ended: now.Add(-time.Hour), lines: append(append([]rec{}, first.lines...),
		userLine("s04-resumed", "r2u", dirAcme, at(200), "The staging database moved to host pc2 for good."),
		assistantLine("s04-resumed", "r2a", dirAcme, at(201), "OK."))}
	out = append(out, first, resumed)

	// 5. Compacted: the summary of earlier turns is not read again.
	compact := session{id: "s05-compacted", cwd: dirAcme, ended: now.Add(-time.Hour), lines: []rec{
		{"type": "user", "uuid": "c0", "sessionId": "s05-compacted", "cwd": dirAcme, "isCompactSummary": true,
			"timestamp": at(300).Format(time.RFC3339Nano),
			"message":   map[string]any{"role": "user", "content": "Summary: the team chose Redis for sessions."}},
		userLine("s05-compacted", "c1u", dirAcme, at(301), "From now on every release needs a changelog entry."),
		assistantLine("s05-compacted", "c1a", dirAcme, at(302), "Will do."),
	}}
	out = append(out, compact)

	// 6. Cut mid-line: the last record was half written when the session died.
	cut := session{id: "s06-cut", cwd: dirAcme, ended: now.Add(-time.Hour), lines: []rec{
		userLine("s06-cut", "k1u", dirAcme, at(400), "The invoice service is owned by the payments team."),
		assistantLine("s06-cut", "k1a", dirAcme, at(401), "Got it."),
	}, raw: `{"type":"user","uuid":"k2u","sessionId":"s06-cut","message":{"role":"user","content":"half a thou`}
	out = append(out, cut)

	// 7. Two boundaries: the session moves from one company's code to private notes.
	two := session{id: "s07-two", cwd: dirAcme, ended: now.Add(-time.Hour), lines: []rec{
		userLine("s07-two", "t1u", dirAcme, at(500), "acme-shop's API freezes on 2027-01-15 for the audit."),
		assistantLine("s07-two", "t1a", dirAcme, at(501), "Noted the freeze."),
		userLine("s07-two", "t2u", dirPersonal, at(510), "I like tomatoes planted in March, not April."),
		assistantLine("s07-two", "t2a", dirPersonal, at(511), "Noted."),
	}}
	out = append(out, two)

	// 8. A key in it: the line with the key is never sent and never kept.
	key := session{id: "s08-key", cwd: dirAcme, ended: now.Add(-time.Hour), lines: []rec{
		userLine("s08-key", "y1u", dirAcme, at(600), "use this key for the deploy: "+fakeKey),
		assistantLine("s08-key", "y1a", dirAcme, at(601), "The deploy pipeline for acme-shop runs from the ops repository."),
	}}
	out = append(out, key)

	// 9. Only commands: tool calls, tool output and shell command output.
	cmds := session{id: "s09-commands", cwd: dirAcme, ended: now.Add(-time.Hour), lines: []rec{
		userLine("s09-commands", "m1u", dirAcme, at(700), "<bash-input>ls</bash-input>"),
		userLine("s09-commands", "m2u", dirAcme, at(701), "<bash-stdout>secret.txt notes.md</bash-stdout><bash-stderr></bash-stderr>"),
		toolUseLine("s09-commands", "m3a", dirAcme, at(702), "cat notes.md"),
		toolResultLine("s09-commands", "m4u", dirAcme, at(703), "the notes say the launch is Friday"),
	}}
	out = append(out, cmds)

	// 10. Programmatic: started by a program, never read.
	sdk := session{id: "s10-sdk", cwd: dirAcme, ended: now.Add(-time.Hour), entrypoint: "sdk-cli", lines: []rec{
		userLine("s10-sdk", "p1u", dirAcme, at(800), "Classify this email: the vendor will raise prices."),
	}}
	out = append(out, sdk)

	// 11. KARMAX's own: its directory is excluded.
	own := session{id: "s11-karmax", cwd: dirKarmax, ended: now.Add(-time.Hour), lines: []rec{
		userLine("s11-karmax", "o1u", dirKarmax, at(900), "KARMAX internal: loop tick finished."),
	}}
	out = append(out, own)

	// 12. Live and idle only 5 minutes: not yet.
	fresh := session{id: "s12-fresh", cwd: dirAcme, live: "idle", liveAt: now.Add(-5 * time.Minute), lines: []rec{
		userLine("s12-fresh", "f1u", dirAcme, at(1000), "Ravi Menon joined acme-shop as a backend contractor."),
	}}
	out = append(out, fresh)

	// 13. Live and idle 30 minutes: read.
	idle := session{id: "s13-idle", cwd: dirAcme, live: "idle", liveAt: now.Add(-30 * time.Minute), lines: []rec{
		userLine("s13-idle", "i1u", dirAcme, at(1100), "Status: 3 of 7 migrations done, running the rest now."),
		assistantLine("s13-idle", "i1a", dirAcme, at(1101), "Running migration 4."),
		userLine("s13-idle", "i2u", dirAcme, at(1102), "Remind me: the vendor demo is on 2027-01-08."),
	}}
	out = append(out, idle)

	// 14. Busy: working right now, never read mid-turn.
	busy := session{id: "s14-busy", cwd: dirAcme, live: "busy", liveAt: now.Add(-40 * time.Minute), lines: []rec{
		userLine("s14-busy", "b1u", dirAcme, at(1200), "Our on-call rotation is weekly, Monday to Monday."),
	}}
	out = append(out, busy)

	// 15. Says what memory already holds.
	dup := session{id: "s15-dup", cwd: dirAcme, ended: now.Add(-time.Hour), lines: []rec{
		userLine("s15-dup", "d1u", dirAcme, at(1300), "Reminder: acme-shop deploys only on weekdays."),
	}}
	out = append(out, dup)
	return out
}

// writeFixtures lays the sessions out as Claude Code does under dir, and
// returns which pids are alive.
func writeFixtures(t *testing.T, dir string, ss []session) map[int]bool {
	t.Helper()
	alive := map[int]bool{}
	for i, s := range ss {
		proj := filepath.Join(dir, "projects", chatlog.Slug(s.cwd))
		if err := os.MkdirAll(proj, 0o755); err != nil {
			t.Fatal(err)
		}
		var b strings.Builder
		for _, l := range s.lines {
			if s.entrypoint != "" {
				l["entrypoint"] = s.entrypoint
			}
			j, _ := json.Marshal(l)
			b.Write(j)
			b.WriteByte('\n')
		}
		b.WriteString(s.raw)
		path := filepath.Join(proj, s.id+".jsonl")
		if err := os.WriteFile(path, []byte(b.String()), 0o644); err != nil {
			t.Fatal(err)
		}
		if s.live != "" {
			pid := 1000 + i
			alive[pid] = true
			live := map[string]any{"pid": pid, "sessionId": s.id, "cwd": s.cwd, "status": s.live,
				"updatedAt": s.liveAt.UnixMilli(), "entrypoint": "cli"}
			j, _ := json.Marshal(live)
			if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "sessions", strconv.Itoa(pid)+".json"), j, 0o644); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := os.Chtimes(path, s.ended, s.ended); err != nil {
			t.Fatal(err)
		}
	}
	return alive
}
