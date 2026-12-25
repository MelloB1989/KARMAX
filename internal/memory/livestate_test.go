package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
)

// All names, repositories and numbers here are made up.

var liveNoted = time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

// putWork puts one item, its ref and its newest event in the record.
func putWork(t *testing.T, m *Manager, id, kind, ref string, status work.State, at time.Time, audience string, extra func(*work.Item)) {
	t.Helper()
	putWorkIn(t, m, "acme", id, kind, ref, status, at, audience, extra)
}

func putWorkIn(t *testing.T, m *Manager, boundary, id, kind, ref string, status work.State, at time.Time, audience string, extra func(*work.Item)) {
	t.Helper()
	it := work.Item{V: 1, ID: id, Boundary: boundary, Kind: work.Kind("pr"), Status: status, Refs: []work.Ref{{Kind: kind, Key: ref}}}
	if !status.Live() {
		it.ClosedAt = at.Unix()
	}
	if extra != nil {
		extra(&it)
	}
	doc, _ := json.Marshal(it)
	what, outcome := "github pull_request opened", ""
	switch {
	case kind == work.RefTask:
		what = "jira issue updated → " + string(status)
	case status == work.Done:
		what, outcome = "github author.PullRequest", "merged"
	}
	err := m.db.WorkTx(func(tx *store.WorkTx) error {
		if err := tx.PutItem(store.WorkItemRow{ID: id, Boundary: boundary, Kind: "pr", Status: string(status), Rev: 1, LastEventAt: at.Unix(), UpdatedAt: at.Unix(), Doc: string(doc)}, 0); err != nil {
			return err
		}
		if ref != "" {
			if err := tx.PutRef(store.WorkRefRow{Boundary: boundary, Kind: kind, Hash: "h-" + id, Ref: ref, ItemID: id, How: "fact", Rev: 1}, 0); err != nil {
				return err
			}
		}
		return tx.AddEvent(store.WorkEventRow{EventID: "ev-" + id, ItemID: id, Boundary: boundary, Audience: audience, At: at.Unix(), Placed: at.Unix(),
			What: what, Outcome: outcome, Title: "label", How: "fact", ViaRef: ref, Refs: refsJSON(kind, ref)})
	})
	if err != nil {
		t.Fatal(err)
	}
}

func refsJSON(kind, ref string) string {
	b, _ := json.Marshal([]work.SaidRef{{Ref: work.Ref{Kind: kind, Key: ref}, Said: &work.Said{Checked: true}}})
	return string(b)
}

func note(text string) SearchResult {
	return SearchResult{Entry: MemoryEntry{ID: "n-" + text, Content: text, CreatedAt: liveNoted, Source: Internal("test")}}
}

// liveOn switches it on, with time enough for a busy test machine.
func liveOn(t *testing.T) {
	t.Setenv("KARMAX_MEMORY_LIVE", "1")
	t.Setenv("TZ", "UTC") // the times below are; the host may be elsewhere
	was := liveTime
	liveTime = 20 * time.Second
	t.Cleanup(func() { liveTime = was })
}

func readLive(m *Manager, who Asker, readers []string, texts ...string) []string {
	var got []SearchResult
	for _, s := range texts {
		got = append(got, note(s))
	}
	ctx := context.Background()
	if readers != nil {
		ctx = WithReaders(ctx, readers)
	}
	var out []string
	for _, r := range m.withLive(ctx, who, got) {
		out = append(out, r.Entry.Content)
	}
	return out
}

func TestLiveStateIsOffUnlessSwitchedOn(t *testing.T) {
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, liveNoted.Add(48*time.Hour), work.AudienceOperator, nil)
	const text = "acme/api#12 is waiting for review; the disk on pc2 is at 91%."
	if got := readLive(m, TheOperator, nil, text); got[0] != text {
		t.Fatalf("with KARMAX_MEMORY_LIVE unset the memory is as it was: %q", got[0])
	}
}

func TestNewerStateFromTheRecordIsSaidFirst(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, liveNoted.Add(48*time.Hour), work.AudienceOperator, nil)
	const text = "acme/api#12 is waiting for review."
	got := readLive(m, TheOperator, nil, text)[0]
	first, rest, _ := strings.Cut(got, "\n")
	if !strings.Contains(first, "acme/api#12 is merged, first reported 3 Dec 2026") || !strings.Contains(first, `"github author.PullRequest" (ev-w1)`) || rest != text {
		t.Fatalf("the record's newer state comes first, with since when and the event: %q", got)
	}
}

// A join moves the refs and the events to the item joined into.
func TestAJoinedItemIsFollowed(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	e, ctx := record(m, liveNoted.Add(72*time.Hour)), context.Background()
	in := work.Arrival{Accounts: []string{work.AccountKey("github", "acme")}}
	a, err := e.Create(ctx, work.Event{ID: "e1", At: liveNoted.Add(time.Hour), Arrival: in, Refs: []work.Ref{work.PRRef("acme/api", 12)}, What: "github pull_request closed", Title: "a", Said: &work.Said{Checked: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	b, err := e.Create(ctx, work.Event{ID: "e2", At: liveNoted.Add(2 * time.Hour), Arrival: in, Refs: []work.Ref{work.PRRef("acme/api", 13)}, What: "github pull_request opened", Title: "b", Said: &work.Said{Checked: true}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Join(ctx, a.Item.ID, b.Item.ID, work.Actor{Kind: work.Operator, Session: "s1"}); err != nil {
		t.Fatal(err)
	}
	got := readLive(m, TheOperator, nil, "acme/api#12 is open.", "acme/api#13 is a draft.")
	if !strings.Contains(got[0], "acme/api#12 is closed") || !strings.Contains(got[1], "acme/api#13 is open") {
		t.Fatalf("each ref of a joined item keeps its own state: %q", got)
	}
}

func TestOlderStateGetsAnAsOfLineNamingOnlyAReadingToolThatIsThere(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Open, liveNoted.Add(-48*time.Hour), work.AudienceOperator, nil)
	const text = "acme/api#12 is waiting for review."
	got := readLive(m, TheOperator, []string{"slack.history", "github.read"}, text)[0]
	want := text + "\n[That was so as of 1 Dec 2026 10:00; it may have changed. github.read can look it up now.]"
	if got != want {
		t.Fatalf("nothing newer: as of when, and the reading tool for it:\n got %q\nwant %q", got, want)
	}
	if got := readLive(m, TheOperator, nil, text)[0]; strings.Contains(got, "github") && strings.Contains(got, "can look") {
		t.Fatalf("no tool is named that the session does not have: %q", got)
	}
}

func TestAPullRequestTheRecordDoesNotKnowIsAsOfAndAnUnknownKeyIsNothing(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	if got := readLive(m, TheOperator, nil, "acme/web#7 failed its checks.")[0]; !strings.Contains(got, "[That was so as of 1 Dec 2026") {
		t.Fatalf("a GitHub PR has a known source even when the record has nothing: %q", got)
	}
	const text = "OPS-44 is stuck on a review."
	if got := readLive(m, TheOperator, nil, text)[0]; got != text {
		t.Fatalf("a key the record does not know has no known source: %q", got)
	}
	putWork(t, m, "w3", work.RefTask, "jira/OPS-44", work.Blocked, liveNoted.Add(24*time.Hour), work.AudienceOperator, nil)
	got := readLive(m, TheOperator, []string{"jira.read"}, text)[0]
	if !strings.Contains(got, "OPS-44 is blocked since 2 Dec 2026") {
		t.Fatalf("once the record knows the key, its state is said: %q", got)
	}
}

func TestAMeasuredValueIsAsOfAndNamesTheToolOfItsSource(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	r := note("The disk on pc2 is at 91%.")
	r.Entry.Source = Internal("monitor")
	got := m.withLive(WithReaders(context.Background(), []string{"monitor.query", "github.read"}), TheOperator, []SearchResult{r})[0].Entry.Content
	if !strings.HasSuffix(got, "[That was so as of 1 Dec 2026 10:00; it may have changed. monitor.query can look it up now.]") {
		t.Fatalf("a reading of a value is as of then, and its source's reading tool can look now: %q", got)
	}
}

func TestTheStateOfAnItemIsToldOnlyToWhoMaySeeTheItem(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	later := liveNoted.Add(48 * time.Hour)
	// A private repository's PR, known from GitHub: the operator's only.
	putWork(t, m, "w1", work.RefPR, "acme/secret#3", work.Done, later, work.AudienceOperator, nil)
	// A PR talked about in acme's group chat.
	putWork(t, m, "w2", work.RefPR, "acme/shared#4", work.Done, later, "slack:acme/G1", nil)
	// Another company's PR, talked about in a channel acme shares with it.
	putWorkIn(t, m, "globex", "w3", work.RefPR, "globex/core#5", work.Done, later, "slack:acme/G1", nil)
	readers := []string{"github.read"}
	notes := []string{"acme/secret#3 is in review.", "acme/shared#4 is in review.", "globex/core#5 is in review.", "acme/unknown#6 is in review."}

	for _, c := range []struct {
		name string
		who  Asker
		now  []bool // the [Now line, per note
		tool []bool // a tool to look it up, per note
	}{
		{"operator", TheOperator, []bool{true, true, true, false}, []bool{false, false, false, true}},
		{"colleague", Asker{Boundary: "acme", Conversation: "slack:acme/D-ravi"}, []bool{false, false, false, false}, []bool{false, false, false, false}},
		{"group", Asker{Boundary: "acme", Conversation: "slack:acme/G1"}, []bool{false, true, false, false}, []bool{false, false, false, false}},
		{"other company", Asker{Boundary: "globex", Conversation: "slack:acme/G1"}, []bool{false, false, true, false}, []bool{false, false, false, false}},
	} {
		got := readLive(m, c.who, readers, notes...)
		for i, text := range got {
			if now := strings.HasPrefix(text, "[Now"); now != c.now[i] {
				t.Errorf("%s, %q: state told %v, want %v", c.name, notes[i], now, c.now[i])
			}
			if tool := strings.Contains(text, "github.read"); tool != c.tool[i] {
				t.Errorf("%s, %q: tool named %v, want %v", c.name, notes[i], tool, c.tool[i])
			}
			if unknown := strings.TrimPrefix(got[3], notes[3]); !c.now[i] && text != notes[i]+unknown {
				t.Errorf("%s may not see %q's item: it looks like one nobody knows, got %q", c.name, notes[i], text)
			}
		}
	}
}

func TestTheLimitIsForTheWholeRead(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	var texts []string
	for i := range 8 {
		ref := fmt.Sprintf("acme/r%d#1", i)
		putWork(t, m, fmt.Sprintf("w%d", i), work.RefPR, ref, work.Done, liveNoted.Add(time.Hour), work.AudienceOperator, nil)
		texts = append(texts, ref+" is in review.")
	}
	ctx := WithLiveRead(context.Background())
	lines := 0
	for _, part := range [][]string{texts[:4], texts[4:], texts[:1]} {
		var got []SearchResult
		for _, s := range part {
			got = append(got, note(s))
		}
		for _, r := range m.withLive(ctx, TheOperator, got) {
			lines += strings.Count(r.Entry.Content, "\n")
		}
	}
	if lines != liveLinesMost {
		t.Fatalf("searches of one read share its limit and a thing's line comes once: %d lines", lines)
	}
}

func TestAMemoryThatHasItsLineGetsNoSecondOne(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, liveNoted.Add(time.Hour), work.AudienceOperator, nil)
	got := m.withLive(context.Background(), TheOperator, []SearchResult{note("acme/api#12 is waiting for review.")})
	if again := m.withLive(context.Background(), TheOperator, got)[0].Entry.Content; strings.Count(again, "[Now") != 1 {
		t.Fatalf("%q", again)
	}
}

func TestLinesAreLimitedPerMemoryAndPerRead(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	var texts []string
	for i := range 6 {
		texts = append(texts, fmt.Sprintf("acme/a%d#1, acme/b%d#2, acme/c%d#3 and acme/d%d#4 wait for review.", i, i, i, i))
	}
	for i := range 6 {
		for j, r := range []string{"a", "b", "c", "d"} {
			putWork(t, m, fmt.Sprintf("w%d%s", i, r), work.RefPR, fmt.Sprintf("acme/%s%d#%d", r, i, j+1), work.Done, liveNoted.Add(time.Hour), work.AudienceOperator, nil)
		}
	}
	lines, chars := 0, 0
	for i, got := range readLive(m, TheOperator, nil, texts...) {
		added := strings.Count(got, "\n")
		if added > liveThingsPerMemory {
			t.Errorf("memory %d got %d lines", i, added)
		}
		lines += added
		chars += len(got) - len(texts[i]) - added
	}
	if lines != liveLinesMost || chars > liveCharsMost {
		t.Fatalf("a read adds at most %d lines and %d characters: %d, %d", liveLinesMost, liveCharsMost, lines, chars)
	}
}

func TestReaderSearchCarriesTheLines(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	putWork(t, m, "w1", work.RefPR, "acme/api#12", work.Done, time.Now().Add(time.Hour), work.AudienceOperator, nil)
	if err := m.Write(fact("api", "acme/api#12 is waiting for review.")); err != nil {
		t.Fatal(err)
	}
	got, err := m.As(TheOperator).Search(context.Background(), Query{Text: "acme/api#12 review", TopK: 3})
	if err != nil || len(got) == 0 || !strings.HasPrefix(got[0].Entry.Content, "[Now, from KARMAX's own record") {
		t.Fatalf("a search returns the line beside the memory: %+v %v", got, err)
	}
}

// The measure: on made-up notes, how often a lasting fact gets a line it
// should not, and how often a changing state gets none.
func TestLastingFactsRarelyGetALine(t *testing.T) {
	liveOn(t)
	m := localManager(t)
	lasting := []string{
		"We decided to move the api to Postgres in acme/api#12.",
		"Ravi's team chose Go for the indexer.",
		"The rule is: never deploy on Fridays.",
		"Keep the disk on pc2 below 80%.",
		"Alert when the balance drops under ₹5,000.",
		"The budget for the offsite is $4,000.",
		"Quota for each user is 50 GB.",
		"The new service is called Kestrel.",
		"Priya prefers mail over calls.",
		"The office moved to the third floor in 2025.",
		"Invoices are due on the 5th of every month.",
		"Version 2.3 of the client dropped support for old phones.",
		"The target is 99.9% uptime.",
		"Sana is the owner of the billing repository.",
		"Use acme/infra for anything about servers.",
		"The plan costs USD 20 a month.",
		"The meeting room fits 12 people.",
		"Code reviews must have two approvals.",
		"The API key rotates every 90 days.",
		"He was born in 1990.",
		"The policy caps expenses at 2,000 INR per day.",
		"Backups run nightly at 02:00.",
		"Maximum file upload is 25 MB.",
		"The release train leaves every two weeks.",
		"The team agreed that OPS tickets go to Ravi.",
		"Tea, not coffee, for the 4pm call.",
		"The minimum order is €50.",
		"The staging cluster is named pc2.",
		"ISO-9001 applies to the factory.",
		"Room temperature should stay near 22°C.",
		// Written after the rules, and not tuned to.
		"acme/api#12 is where the naming was discussed.",
		"The laptop has 16 GB of memory.",
		"Rent is ₹25,000 a month.",
		"Ravi's salary went up 10% last year.",
		"acme/docs#3 explains the release process.",
		"The tax rate on services is 18%.",
		"Bandwidth on the office line is 100 MB per second.",
		"The phone plan includes 2 GB a day.",
		"Our share of the company is 40%.",
		"The fridge keeps food at 4°C.",
		// Written after the rules were changed for the ten above; not tuned to.
		"The garage door code changed in 2024.",
		"acme/api#40 is the PR that introduced the cache.",
		"Asha's flat is 1,200 sq ft and costs ₹90,00,000.",
		"The board approved the 2027 roadmap.",
		"The car does 18 km a litre.",
		"The old router had 512 MB of flash.",
		"WEB-12 describes the login flow.",
		"The interest rate on the loan is 8.5%.",
		"The dog weighs 30 kg.",
		"Meetings with Omar start at 10:30.",
	}
	changing := []string{
		"acme/api#12 is waiting for review.",
		"The disk on pc2 is at 91%.",
		"Account balance was ₹12,400 on Monday.",
		"github.com/acme/web/pull/88 failed its checks.",
		"acme/web#90 got merged this morning.",
		"Memory on the build host is 14.2 GiB used.",
		"The card bill came to $312.40.",
		"acme/infra#5 is still open.",
		"The CPU ran at 97% for an hour.",
		"The server room is at 31°C.",
		// Written with the second held-out set above; not tuned to.
		"acme/mobile#21 is blocked on a design question.",
		"OPS-44 is still in progress.", // no line by design: the record does not know OPS-44
		"The NAS has 120 GB free.",
		"acme/api#55 was approved yesterday.",
		"Wallet balance today: $48.",
		"The phone battery was at 12% last night.",
		"acme/site#9 is red on main.",
		"Only 3 GB left on the phone.",
		"Electricity bill came to ₹4,310.",
		"acme/infra#77 reopened after the fix.",
	}
	wrong := 0
	for _, text := range lasting {
		if got := readLive(m, TheOperator, nil, text)[0]; got != text {
			wrong++
			t.Logf("lasting, line added: %q", got)
		}
	}
	missed := 0
	for _, text := range changing {
		if got := readLive(m, TheOperator, nil, text)[0]; got == text {
			missed++
			t.Logf("changing, no line: %q", got)
		}
	}
	t.Logf("lasting facts with a line: %d of %d; changing states without one: %d of %d", wrong, len(lasting), missed, len(changing))
	if wrong > 2 || missed > 2 {
		t.Fatalf("too many wrong lines: %d of %d lasting, %d of %d changing missed", wrong, len(lasting), missed, len(changing))
	}
}
