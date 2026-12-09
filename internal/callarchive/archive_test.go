package callarchive

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// world is a synthetic host: two recorder roots, service logs and an archive.
type world struct {
	dir, rootA, rootB, archive string
	logs                       map[string][]string
	phone, wa                  fakeCall
	t0                         time.Time
}

func newWorld(t *testing.T) *world {
	t.Helper()
	dir := t.TempDir()
	w := &world{dir: dir, rootA: filepath.Join(dir, "rec-a"), rootB: filepath.Join(dir, "rec-b"),
		archive: filepath.Join(dir, "archive"), t0: time.Date(2026, 11, 2, 10, 15, 0, 0, time.Local)}
	logDir := filepath.Join(dir, "logs")
	w.logs = map[string][]string{
		"karmax":   {filepath.Join(logDir, "karmax.log")},
		"phone":    {filepath.Join(logDir, "line.log"), filepath.Join(logDir, "leg.log")},
		"whatsapp": {filepath.Join(logDir, "wa.log")},
	}
	w.phone = fakeCall{root: w.rootA, id: "0a1b2c3d4e5f6071@line.example.com", provider: "phone", direction: "outgoing",
		peer: "+15550100123", outcome: "brain hung up", start: w.t0, dur: 20 * time.Second,
		caller: 16000 * 19, assistant: 16000 * 20,
		events: []map[string]any{
			evt(0, "start", "direction", "outgoing", "peer", "+15550100123", "peer_name", ""),
			evt(3, "accepted"),
			evt(4, "saying", "for", 0, "more", false, "text", "Hello, it's the assistant calling."),
			evt(7, "heard", "id", 1, "text", "Hello, who is this?", "screened", true),
			evt(7.2, "ack", "for", 1),
			evt(8, "saying", "for", 1, "more", false, "text", "Just checking in. Goodbye."),
			evt(19, "hangup_requested", "by", "brain"),
			evt(20, "finished", "reason", "brain hung up"),
		}}
	w.wa = fakeCall{root: w.rootA, id: "3EB0AABBCCDDEEFF00112233", direction: "incoming",
		peer: "15550100124@s.whatsapp.example.com", outcome: "call ended", start: w.t0.Add(2 * time.Hour), dur: 10 * time.Second,
		caller: 16000 * 10, assistant: 16000 * 6,
		events: []map[string]any{
			evt(0, "start", "direction", "incoming", "peer", "15550100124@s.whatsapp.example.com", "peer_name", "Ada Example"),
			evt(0.1, "accepted"),
			evt(1, "saying", "for", 0, "more", false, "text", "Hi, how can I help?"),
			evt(5, "heard", "id", 1, "text", "Wrong number, sorry.", "screened", true),
			evt(5.1, "ack", "for", 1),
			evt(6, "saying", "for", 1, "more", false, "text", "No problem, bye."),
			evt(9, "terminated", "by", "peer", "reason", ""),
			evt(10, "finished", "reason", "call ended"),
		}}
	z := func(at time.Time, msg, fields string) string {
		return at.Format("2006-01-02T15:04:05.000Z0700") + "\tINFO\tvoice/server.go:1\t" + msg + "\t" + fields + "\n"
	}
	std := func(at time.Time, msg string) string { return at.Format("2006/01/02 15:04:05") + " " + msg + "\n" }
	tod := func(at time.Time, msg string) string {
		return "\x1b[90m" + at.Format("15:04:05.000") + "\x1b[0m " + msg + "\n"
	}
	p, wa := w.phone.start, w.wa.start
	karmax := z(p.Add(-time.Second), "voice: conversation started", `{"call_id": "`+w.phone.id+`"}`) +
		p.Add(5*time.Second).Format("2006-01-02T15:04:05.000Z0700") + "\tINFO\tagent/agent.go:9\tunrelated agent work\n" +
		z(p.Add(18*time.Second), toolsMsg, `{"tools": ["call.hangup"]}`) +
		z(wa.Add(-time.Second), "voice: conversation started", `{"call_id": "`+w.wa.id+`"}`) +
		z(wa.Add(4*time.Second), "voice: heard the caller", `{"said": "x"}`)
	// A missed landline call between the two, and the answered landline call itself.
	miss := p.Add(time.Hour)
	line := std(p.Add(-2*time.Second), "call: outgoing dialing") +
		std(p.Add(3*time.Second), "call: outgoing connected") +
		std(p.Add(20*time.Second), "finishCall: direction=outgoing remote=+15550100123 state=ended") +
		std(p.Add(20*time.Second), "call: outgoing ended") +
		std(miss, "call: incoming ringing") +
		std(miss.Add(15*time.Second), "call: incoming ended")
	leg := tod(p.Add(-time.Second), "[leg INFO] leg "+w.phone.id+": outgoing call is ready") +
		tod(p.Add(20*time.Second), "[leg INFO] spoken call "+w.phone.id+" finished: brain hung up")
	waLog := tod(wa.Add(-30*time.Second), "[wa INFO] unrelated before") +
		tod(wa.Add(-5*time.Second), "[wa INFO] incoming voice call "+w.wa.id+" from someone") +
		"connected to the service\n" +
		tod(wa.Add(10*time.Second), "[wa INFO] call "+w.wa.id+" ended: ")
	late := wa.Add(time.Hour)
	writeLog(t, w.logs["karmax"][0], karmax, late)
	writeLog(t, w.logs["phone"][0], line, late)
	writeLog(t, w.logs["phone"][1], leg, late)
	writeLog(t, w.logs["whatsapp"][0], waLog, late)
	return w
}

func (w *world) archiver() *Archiver {
	a := New(Config{Dir: w.archive, Sources: []string{w.rootA, w.rootB}, Logs: w.logs, Label: "Assistant"}, nil)
	a.SetEncoder(fakeEncoder(nil, 0))
	return a
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func indexLines(t *testing.T, archive string) []string {
	raw, _ := os.ReadFile(filepath.Join(archive, indexFile))
	return strings.Split(strings.TrimSpace(string(raw)), "\n")
}

func TestSweepArchivesEachCallOnceAndNeverTouchesTheSources(t *testing.T) {
	w := newWorld(t)
	w.phone.write(t, false)
	// The same call recorded under a second root, with less audio.
	dup := w.phone
	dup.root, dup.caller, dup.assistant = w.rootB, 16000, 16000
	dup.write(t, false)
	w.wa.write(t, false)
	young := fakeCall{root: w.rootB, id: "3EB0FFFFEEEEDDDDCCCC0000", direction: "incoming", outcome: "call ended",
		start: time.Now().Add(-time.Minute), dur: time.Second, caller: 160, assistant: 160}
	young.write(t, true)
	before := snapshot(t, w.dir+"/rec-a")
	beforeB := snapshot(t, w.rootB)

	res, err := w.archiver().Sweep(context.Background(), SweepOptions{LockWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if res.Archived != 2 || res.Missed != 1 || res.Failed != 0 || res.Already != 0 || res.Pending != 1 {
		t.Fatalf("result = %+v", res)
	}
	phoneDir := filepath.Join(w.archive, "2026-11-02", w.t0.Format("150405")+"_landline_outgoing_"+w.phone.id)
	for _, f := range []string{"audio.ogg", "transcript.md", "events.jsonl", "meta.json", "call.json", "logs/karmax.log", "logs/line.log", "logs/leg.log"} {
		if _, err := os.Stat(filepath.Join(phoneDir, f)); err != nil {
			t.Fatalf("missing %s: %v", f, err)
		}
	}
	if _, err := os.Stat(filepath.Join(phoneDir, "logs", "wa.log")); err == nil {
		t.Fatal("a landline call got the WhatsApp log")
	}
	call := readJSON(t, filepath.Join(phoneDir, "call.json"))
	if call["route"] != "landline" || call["direction"] != "outgoing" || call["audio_seconds"] != 20.0 ||
		call["transcript_lines"] != 3.0 || call["answered"] != true || call["peer"] != "+15550100123" {
		t.Fatalf("call.json = %v", call)
	}
	recs := call["sources"].(map[string]any)["recording"].([]any)
	if len(recs) != 2 {
		t.Fatalf("sources = %v", recs)
	}
	transcript, _ := os.ReadFile(filepath.Join(phoneDir, "transcript.md"))
	for _, want := range []string{"- Route: landline", "- Peer: +15550100123", "- Duration: 20s",
		"- 00:04 Assistant: Hello, it's the assistant calling.", "- 00:07 Caller: Hello, who is this?",
		"- 00:18 [tools: call.hangup]", "- 00:20 — call ended: brain hung up (the assistant hung up)"} {
		if !strings.Contains(string(transcript), want) {
			t.Fatalf("transcript lacks %q:\n%s", want, transcript)
		}
	}
	brain, _ := os.ReadFile(filepath.Join(phoneDir, "logs", "karmax.log"))
	if strings.Contains(string(brain), "unrelated agent work") || strings.Contains(string(brain), w.wa.id) {
		t.Fatalf("the brain's slice took other lines:\n%s", brain)
	}
	leg, _ := os.ReadFile(filepath.Join(phoneDir, "logs", "leg.log"))
	if strings.Count(string(leg), "\n") != 2 {
		t.Fatalf("leg slice:\n%s", leg)
	}
	if lg := call["logs"].(map[string]any)["leg.log"].(map[string]any); lg["dated_by"] != "call id" {
		t.Fatalf("leg log dated by %v", lg["dated_by"])
	}

	waDir := filepath.Join(w.archive, "2026-11-02", w.wa.start.Format("150405")+"_whatsapp_incoming_"+w.wa.id)
	waSlice, err := os.ReadFile(filepath.Join(waDir, "logs", "wa.log"))
	if err != nil || strings.Contains(string(waSlice), "unrelated before") || !strings.Contains(string(waSlice), "connected to the service") {
		t.Fatalf("wa slice (%v):\n%s", err, waSlice)
	}
	if _, err := os.Stat(filepath.Join(waDir, "logs", "line.log")); err == nil {
		t.Fatal("a WhatsApp call got the landline log")
	}
	waTranscript, _ := os.ReadFile(filepath.Join(waDir, "transcript.md"))
	if !strings.Contains(string(waTranscript), "(Ada Example)") || !strings.Contains(string(waTranscript), "(the other side hung up)") {
		t.Fatalf("wa transcript:\n%s", waTranscript)
	}

	missDir := filepath.Join(w.archive, "2026-11-02", w.t0.Add(time.Hour).Format("150405")+"_landline_incoming_missed-"+w.t0.Add(time.Hour).Format("20060102-150405"))
	miss := readJSON(t, filepath.Join(missDir, "call.json"))
	if miss["outcome"] != "missed" || miss["missed"] != true || miss["ring_seconds"] != 15.0 {
		t.Fatalf("missed call.json = %v", miss)
	}
	if _, err := os.Stat(filepath.Join(missDir, "audio.ogg")); err == nil {
		t.Fatal("a missed call has audio")
	}
	if _, err := os.Stat(filepath.Join(missDir, "logs", "line.log")); err != nil {
		t.Fatal("a missed call has no log slice")
	}

	if n := len(indexLines(t, w.archive)); n != 3 {
		t.Fatalf("index has %d lines", n)
	}
	des, _ := os.ReadDir(w.archive)
	for _, de := range des {
		if strings.HasPrefix(de.Name(), tmpPrefix) {
			t.Fatal("a temporary folder was left behind")
		}
	}
	if after := snapshot(t, w.dir+"/rec-a"); len(after) != len(before) {
		t.Fatal("source files changed")
	} else {
		for k, v := range before {
			if after[k] != v {
				t.Fatalf("source %s changed", k)
			}
		}
	}
	if afterB := snapshot(t, w.rootB); len(afterB) != len(beforeB) {
		t.Fatal("second source changed")
	}

	again, err := w.archiver().Sweep(context.Background(), SweepOptions{LockWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if again.Archived != 0 || again.Missed != 0 || again.Already != 3 {
		t.Fatalf("second sweep = %+v", again)
	}
	if n := len(indexLines(t, w.archive)); n != 3 {
		t.Fatalf("index grew to %d lines", n)
	}
}

func TestAFailedCallIsRetriedNextSweep(t *testing.T) {
	w := newWorld(t)
	w.phone.write(t, false)
	a := w.archiver()
	a.SetEncoder(func(context.Context, io.Reader, int, string) error { return errors.New("encoder down") })
	res, err := a.Sweep(context.Background(), SweepOptions{LockWait: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if res.Failed != 1 || res.Archived != 0 || len(res.Errors) != 1 {
		t.Fatalf("result = %+v", res)
	}
	des, _ := os.ReadDir(w.archive)
	for _, de := range des {
		if de.Name() == "2026-11-02" {
			calls, _ := os.ReadDir(filepath.Join(w.archive, de.Name()))
			for _, c := range calls {
				if strings.Contains(c.Name(), w.phone.id) {
					t.Fatal("a failed call left a folder")
				}
			}
		}
		if strings.HasPrefix(de.Name(), tmpPrefix) {
			t.Fatal("a failed call left a temporary folder")
		}
	}
	a.SetEncoder(fakeEncoder(nil, 0))
	res, err = a.Sweep(context.Background(), SweepOptions{LockWait: time.Second})
	if err != nil || res.Archived != 1 || res.Failed != 0 {
		t.Fatalf("retry = %+v, %v", res, err)
	}
}

func TestTheIndexIsRestoredFromTheFolders(t *testing.T) {
	w := newWorld(t)
	w.phone.write(t, false)
	w.wa.write(t, false)
	if _, err := w.archiver().Sweep(context.Background(), SweepOptions{LockWait: time.Second}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(w.archive, indexFile)); err != nil {
		t.Fatal(err)
	}
	res, err := w.archiver().Sweep(context.Background(), SweepOptions{LockWait: time.Second})
	if err != nil || res.Archived != 0 || res.Already != 3 {
		t.Fatalf("result = %+v, %v", res, err)
	}
	entries, err := ReadIndex(w.archive)
	if err != nil || len(entries) != 3 {
		t.Fatalf("index = %+v, %v", entries, err)
	}
	if entries[0].Route != "whatsapp" || entries[0].PeerName != "Ada Example" {
		t.Fatalf("newest entry = %+v", entries[0])
	}
	found, _ := Find(w.archive, w.phone.id[:6])
	if len(found) != 1 || found[0].CallID != w.phone.id {
		t.Fatalf("find = %+v", found)
	}
}

func TestDryRunWritesNothing(t *testing.T) {
	w := newWorld(t)
	w.phone.write(t, false)
	w.wa.write(t, false)
	res, err := w.archiver().Sweep(context.Background(), SweepOptions{DryRun: true})
	if err != nil || res.Archived != 2 || res.Missed != 1 {
		t.Fatalf("result = %+v, %v", res, err)
	}
	if _, err := os.Stat(w.archive); !os.IsNotExist(err) {
		t.Fatal("a dry run created the archive")
	}
}

func TestAnUnansweredCallWithNoAudioIsArchivedWithoutIt(t *testing.T) {
	w := newWorld(t)
	c := fakeCall{root: w.rootA, id: "0f0e0d0c0b0a0908@line.example.com", provider: "phone", direction: "outgoing",
		peer: "+15550100125", outcome: "call ended (ended)", start: w.t0.Add(5 * time.Hour), dur: 0,
		events: []map[string]any{evt(0, "start", "direction", "outgoing"), evt(0, "hangup_sent"), evt(0, "finished", "reason", "call ended (ended)")}}
	c.write(t, false)
	res, err := w.archiver().Sweep(context.Background(), SweepOptions{LockWait: time.Second})
	if err != nil || res.Archived != 1 || res.Failed != 0 {
		t.Fatalf("result = %+v, %v", res, err)
	}
	dir := filepath.Join(w.archive, "2026-11-02", c.start.Format("150405")+"_landline_outgoing_"+c.id)
	call := readJSON(t, filepath.Join(dir, "call.json"))
	if call["answered"] != false || call["audio"] != "" || !strings.HasSuffix(call["outcome"].(string), "(not answered)") {
		t.Fatalf("call.json = %v", call)
	}
}

func TestARingThatJustEndedWaitsForItsRecording(t *testing.T) {
	w := newWorld(t)
	a := w.archiver()
	over := w.t0.Add(time.Hour + 15*time.Second)
	a.now = func() time.Time { return over.Add(20 * time.Second) }
	res, err := a.Sweep(context.Background(), SweepOptions{DryRun: true})
	if err != nil || res.Missed != 0 || res.Pending != 1 {
		t.Fatalf("just after the ring: %+v, %v", res, err)
	}
	a.now = func() time.Time { return over.Add(2 * time.Minute) }
	res, err = a.Sweep(context.Background(), SweepOptions{DryRun: true})
	if err != nil || res.Missed != 1 || res.Pending != 0 {
		t.Fatalf("later: %+v, %v", res, err)
	}
}

func TestLongNamesAreClippedToAFolderName(t *testing.T) {
	w := newWorld(t)
	c := fakeCall{root: w.rootA, id: strings.Repeat("a", 128), provider: strings.Repeat("p", 120), direction: strings.Repeat("d", 120),
		outcome: "call ended", start: w.t0.Add(6 * time.Hour), dur: time.Second, caller: 16000, assistant: 16000,
		events: []map[string]any{evt(0, "start"), evt(1, "finished", "reason", "call ended")}}
	c.write(t, false)
	res, err := w.archiver().Sweep(context.Background(), SweepOptions{LockWait: time.Second})
	if err != nil || res.Archived != 1 || res.Failed != 0 {
		t.Fatalf("result = %+v, %v", res, err)
	}
	days, _ := os.ReadDir(filepath.Join(w.archive, "2026-11-02"))
	if len(days) != 2 {
		t.Fatalf("%d folders", len(days))
	}
	for _, d := range days {
		if len(d.Name()) > 255 {
			t.Fatalf("folder name is %d bytes", len(d.Name()))
		}
	}
}

func TestOneSweepAtATime(t *testing.T) {
	dir := t.TempDir()
	unlock, err := lockDir(context.Background(), dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := lockDir(context.Background(), dir, 300*time.Millisecond); !errors.Is(err, ErrBusy) {
		t.Fatalf("a second lock got %v", err)
	}
	unlock()
	again, err := lockDir(context.Background(), dir, 0)
	if err != nil {
		t.Fatal(err)
	}
	again()
}

func TestUnplacedCallsAreToldApartByTheirStart(t *testing.T) {
	if callKey("unplaced", "2026-11-02", "101500") == callKey("unplaced", "2026-11-02", "101501") {
		t.Fatal("two unplaced calls share a key")
	}
	if callKey("3EB0AA", "2026-11-02", "101500") != "3EB0AA" {
		t.Fatal("a real call id is not its own key")
	}
	if got := safeName("../x"); got != "_x" {
		t.Fatalf("safeName(../x) = %q", got)
	}
}
