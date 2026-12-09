package callarchive

import (
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeLog(t *testing.T, path, content string, mtime time.Time) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if strings.HasSuffix(path, ".gz") {
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(f)
		_, _ = gz.Write([]byte(content))
		_ = gz.Close()
		_ = f.Close()
	} else if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, mtime, mtime); err != nil {
		t.Fatal(err)
	}
}

func zapLine(at time.Time, msg, fields string) string {
	return at.Format("2006-01-02T15:04:05.000Z0700") + "\tINFO\tvoice/server.go:180\t" + msg + "\t" + fields + "\n"
}

func zapOther(at time.Time, msg string) string {
	return at.Format("2006-01-02T15:04:05.000Z0700") + "\tINFO\tagent/agent.go:12\t" + msg + "\n"
}

func TestParseStamp(t *testing.T) {
	local := time.Date(2026, 11, 2, 9, 30, 5, 0, time.Local)
	cases := []struct {
		line     string
		full, ok bool
		wantTOD  time.Duration
		wantAt   time.Time
	}{
		{line: "2026-11-02T09:30:05.114+0530\tINFO\tx.go:1\thello", full: true, ok: true,
			wantAt: time.Date(2026, 11, 2, 9, 30, 5, 114e6, time.FixedZone("", 19800))},
		{line: local.Format("2006/01/02 15:04:05") + " call: incoming ringing", full: true, ok: true, wantAt: local},
		{line: "02:30:46.398 [voiceleg INFO] leg up", ok: true, wantTOD: 2*time.Hour + 30*time.Minute + 46*time.Second + 398*time.Millisecond},
		{line: "23:59:59 INF started", ok: true, wantTOD: 23*time.Hour + 59*time.Minute + 59*time.Second},
		{line: "connected to the service", ok: false},
		{line: "12:30 is not a stamp", ok: false},
		{line: "99:00:00.000 [x] nope", ok: false},
	}
	for _, c := range cases {
		at, tod, full, ok := parseStamp(c.line)
		if ok != c.ok || full != c.full {
			t.Fatalf("%q: ok=%v full=%v", c.line, ok, full)
		}
		if !ok {
			continue
		}
		if full && !at.Equal(c.wantAt) {
			t.Fatalf("%q: at=%v want %v", c.line, at, c.wantAt)
		}
		if !full && tod != c.wantTOD {
			t.Fatalf("%q: tod=%v want %v", c.line, tod, c.wantTOD)
		}
	}
	if _, err := parseTime("2026-12-09T10:34:26.133398"); err != nil {
		t.Fatalf("a zoneless recorder time did not parse: %v", err)
	}
}

func TestFamilyOldestFirst(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	base := filepath.Join(dir, "svc.log")
	for _, p := range []string{base, base + ".1", base + ".2.gz", base + ".3.gz", base + ".3", base + ".bak", dir + "/svc.log2"} {
		writeLog(t, p, "", now)
	}
	got := family(base)
	want := []string{base + ".3", base + ".2.gz", base + ".1", base}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("family = %v, want %v", got, want)
	}
}

func TestSliceFullAcrossRotationKeepsContinuations(t *testing.T) {
	dir := t.TempDir()
	base := filepath.Join(dir, "karmax.log")
	t0 := time.Date(2026, 11, 2, 23, 59, 50, 0, time.Local)
	id := "3EB0C0FFEE1234567890ABCDEF"
	old := zapOther(t0.Add(-time.Hour), "long before")
	rot := zapLine(t0.Add(-5*time.Second), "voice: conversation started", `{"call_id": "`+id+`"}`) +
		zapOther(t0.Add(2*time.Second), "agent turn") +
		zapLine(t0.Add(5*time.Second), "voice: heard the caller", `{"said": "x"}`) + "a stack line without a time\n"
	cur := zapLine(t0.Add(20*time.Second), toolsMsg, `{"tools": ["call.hangup"]}`) +
		zapLine(t0.Add(2*time.Hour), "voice: later call", `{}`)
	writeLog(t, base+".2.gz", old, t0.Add(-time.Hour))
	writeLog(t, base+".1", rot, t0.Add(10*time.Second))
	writeLog(t, base, cur, t0.Add(3*time.Hour))
	r := &sliceReq{from: t0.Add(-10 * time.Second), to: t0.Add(40 * time.Second), callID: id, keep: karmaxKeep(id)}
	sliceFull(family(base), []*sliceReq{r})
	if len(r.out) != 3 {
		t.Fatalf("got %d entries:\n%s", len(r.out), joinEntries(r.out))
	}
	if !strings.Contains(r.out[1].text, "a stack line without a time") {
		t.Fatalf("a continuation line was lost: %q", r.out[1].text)
	}
	uses := toolUses(r.out)
	if len(uses) != 1 || uses[0].tools[0] != "call.hangup" || !uses[0].at.Equal(t0.Add(20*time.Second).Truncate(time.Millisecond)) {
		t.Fatalf("tool uses = %+v", uses)
	}
}

func TestTimeOnlyLogIsDatedByTheCallsOwnLines(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "leg.log")
	id := "a1b2c3d4e5f6@line.example.com"
	// A call that crosses midnight, then days of silence before the next line.
	start := time.Date(2026, 11, 2, 23, 59, 50, 0, time.Local)
	tod := func(t time.Time) string { return t.Format("15:04:05.000") }
	content := tod(start.Add(-3*time.Hour)) + " [leg INFO] serving\n" +
		"\x1b[90m" + tod(start.Add(-2*time.Second)) + "\x1b[0m [leg INFO] leg " + id + ": incoming call is ready\n" +
		tod(start.Add(5*time.Second)) + " [leg INFO] call " + id + ": heard\n" +
		"untimed detail\n" +
		tod(start.Add(25*time.Second)) + " [leg INFO] call " + id + ": finished\n" +
		tod(start.Add(26*time.Second)) + " [leg INFO] something after\n" +
		tod(start.Add(3*24*time.Hour+time.Hour)) + " [leg INFO] another day entirely\n"
	writeLog(t, path, content, start.Add(3*24*time.Hour+2*time.Hour))
	l := loadTimeOnly(family(path))
	r := &sliceReq{from: start.Add(-10 * time.Second), to: start.Add(20 * time.Second).Add(30 * time.Second), callID: id}
	l.slice(r)
	if r.datedBy != "call id" {
		t.Fatalf("dated by %q", r.datedBy)
	}
	if len(r.out) != 4 {
		t.Fatalf("got %d entries:\n%s", len(r.out), joinEntries(r.out))
	}
	if strings.Contains(joinEntries(r.out), "\x1b") {
		t.Fatal("colour codes were kept")
	}
	if got := r.out[2].at; !got.Equal(start.Add(25 * time.Second)) {
		t.Fatalf("the line after midnight is dated %v", got)
	}
}

func TestTimeOnlyLogWithoutTheCallIsDatedByFileTime(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "wa.log")
	day := time.Date(2026, 11, 3, 0, 0, 0, 0, time.Local)
	content := "22:00:00.000 [wa INFO] yesterday\n" +
		"10:00:00.000 [wa INFO] in window\n" +
		"10:05:00.000 [wa INFO] after window\n"
	writeLog(t, path, content, day.Add(11*time.Hour))
	l := loadTimeOnly(family(path))
	r := &sliceReq{from: day.Add(9*time.Hour + 59*time.Minute), to: day.Add(10*time.Hour + time.Minute)}
	l.slice(r)
	if r.datedBy != "file time" || len(r.out) != 1 || !strings.Contains(r.out[0].text, "in window") {
		t.Fatalf("dated by %q, got:\n%s", r.datedBy, joinEntries(r.out))
	}
	// The same lines a day earlier fall outside.
	r2 := &sliceReq{from: r.from.AddDate(0, 0, -1), to: r.to.AddDate(0, 0, -1)}
	l.slice(r2)
	if len(r2.out) != 0 {
		t.Fatalf("a line was put on the wrong day:\n%s", joinEntries(r2.out))
	}
}

func TestKarmaxKeepTakesVoiceLinesAndTheCallsID(t *testing.T) {
	keep := karmaxKeep("ABCDEF123456")
	at := time.Date(2026, 11, 2, 9, 0, 0, 0, time.Local)
	if !keep(zapLine(at, "voice: replying", "{}")) {
		t.Fatal("a voice line was dropped")
	}
	if !keep(zapOther(at, "webhook for ABCDEF123456")) {
		t.Fatal("a line naming the call was dropped")
	}
	if keep(zapOther(at, "agent turn")) {
		t.Fatal("an unrelated line was kept")
	}
	if !keep(`{"ts":1793000000.5,"msg":"voice: heard the caller"}`) {
		t.Fatal("a JSON voice line was dropped")
	}
}
