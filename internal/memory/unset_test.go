package memory

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

var recordUnset = flag.Bool("record-unset", false, "write testdata/unset.txt anew")

// With no memory switch set, what is sent to the store and what a reader gets
// is, byte for byte, what it was before the switches joined. The record was
// made at bf926a79.
func TestWithNothingSet(t *testing.T) {
	for _, e := range os.Environ() {
		if name, _, _ := strings.Cut(e, "="); strings.HasPrefix(name, "KARMAX_MEMORY_") {
			t.Setenv(name, "")
		}
	}
	t.Setenv("KARMAX_TIMEZONE", "Asia/Kolkata")
	var got strings.Builder
	for _, remote := range []bool{true, false} {
		fmt.Fprintf(&got, "=== store=%v\n", remote)
		unsetRun(t, remote, &got)
	}
	all := unsetDay.ReplaceAllString(got.String(), "-until-<day>.md")
	file := filepath.Join("testdata", "unset.txt")
	if *recordUnset {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(all), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	a, b := strings.Split(all, "\n"), strings.Split(string(want), "\n")
	for i := range max(len(a), len(b)) {
		var x, y string
		if i < len(a) {
			x = a[i]
		}
		if i < len(b) {
			y = b[i]
		}
		if x != y {
			t.Fatalf("line %d\n got %s\nwant %s", i+1, x, y)
		}
	}
}

func unsetRun(t *testing.T, remote bool, out *strings.Builder) {
	docs := map[string]map[string]any{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		q := r.URL.Query()
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/memories":
			var flat bytes.Buffer
			_ = json.Compact(&flat, body)
			fmt.Fprintf(out, "sent %s\n", flat.String())
			var b struct{ Memories []map[string]any }
			_ = json.Unmarshal(body, &b)
			for _, m := range b.Memories {
				m["updated_at"] = 1767225600
				m["user_tags"] = m["tags"]
				docs[m["path"].(string)] = m
			}
			_, _ = w.Write([]byte(`{"written":1}`))
		case r.Method == http.MethodDelete:
			fmt.Fprintf(out, "sent DELETE %s\n", q.Get("path"))
			for _, p := range strings.Split(q.Get("path"), ",") {
				delete(docs, p)
			}
			_, _ = w.Write([]byte(`{"status":"accepted"}`))
		case strings.HasPrefix(r.URL.Path, "/v1/memories"):
			d, ok := docs[q.Get("path")]
			if !ok {
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"none"}}`))
				return
			}
			_ = json.NewEncoder(w).Encode(d)
		case strings.HasPrefix(r.URL.Path, "/v1/retrieve"):
			var hits []any
			for _, p := range slices.Sorted(maps.Keys(docs)) {
				hits = append(hits, map[string]any{"path": p, "content": docs[p]["content"], "score": 0.5, "updated_at": 1767225600, "tags": docs[p]["tags"]})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"memories": hits, "rank": "fused"})
		default:
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		}
	}))
	t.Cleanup(srv.Close)
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	f := NewFactory(t.TempDir(), db, zap.NewNop())
	t.Cleanup(f.StopAll)
	if remote {
		f.UseGitLoom(GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns", PrimaryLocal: "agent"})
	}
	m, ctx := f.For("agent", "agent"), context.Background()

	day := func(d, h int) time.Time { return time.Date(2026, 3, d, h, 0, 0, 0, time.UTC) }
	end := time.Now().Add(10*24*time.Hour + 12*time.Hour)
	chat := func(person, id string) Source {
		return Source{Channel: "chat", Account: "desk", Chat: "yard", Conversation: "chat:desk:yard", Person: person, MessageID: id, At: day(2, 9)}
	}
	note := func(text, category, subject string, at time.Time, src Source) MemoryEntry {
		return MemoryEntry{Content: text, Category: category, Tags: []string{subject}, OccurredAt: at, Source: src, Importance: 2}
	}
	ending := note("The stall in the yard is open.", "task", "stall", day(3, 9), Internal("t"))
	ending.ExpiresAt = &end
	apart := note("The gate code is changed.", "task", "gate", day(4, 9), Internal("t"))
	apart.ExpiresAt, apart.EndsApart = &end, true
	pinned := note("Asha signs for deliveries.", "person", "asha", day(5, 9), chat("ram", "m1"))
	pinned.Pinned, pinned.Related = true, []string{"facts/context/gate.md"}
	for _, e := range []MemoryEntry{
		note("The depot opens at nine.", "context", "depot", day(1, 9), Internal("t")),
		note("The depot opens at nine.", "context", "depot", day(2, 9), chat("ram", "m2")),
		note("The depot opens at ten.", "context", "depot", day(6, 20), chat("asha", "m3")),
		ending, ending, apart, pinned,
		note("The stall in the yard is open.", "task", "stall", day(7, 9), Internal("t")),
		note("[note] Call the owner tomorrow.", "task", "owner", day(8, 22), Internal("t")),
		note("The van is blue.\n\n## Van\n\nIt has a dent.", "context", "van", day(9, 9), Internal("t")),
		LoopLog("sweeper", "2 rows looked at"),
	} {
		if IsLoopLog(e) {
			e.OccurredAt = day(10, 9)
		}
		saved, err := m.Save(ctx, e)
		saved.ID = ""
		fmt.Fprintf(out, "saved %+v %v\n", saved, err)
	}
	for _, q := range []string{"depot opens", "stall yard", "asha deliveries", "gate code"} {
		res, err := m.Search(q, 20)
		if err != nil {
			t.Fatal(err)
		}
		var lines []string
		for _, r := range res {
			lines = append(lines, fmt.Sprintf("found %q: %s %q %v %q\n", q, unsetID.ReplaceAllString(r.Entry.ID, "<id>"), r.Entry.Content, r.Entry.Tags, r.Entry.Category))
		}
		if !remote { // equal scores come in the order of random ids
			slices.Sort(lines)
		}
		out.WriteString(strings.Join(lines, ""))
	}
	if !remote {
		return
	}
	depot := PathFor(note("", "context", "depot", day(1, 9), Source{}), nil)
	fmt.Fprintf(out, "update %v\n", m.Update(WithEveryMemory(ctx), depot, "The depot opens at eight."))
	replaced, err := m.Correct(WithEveryMemory(ctx), depot, "The depot opens at seven.")
	fmt.Fprintf(out, "correct %v %v\n", replaced, err)
	gone, err := m.ForgetFact(WithEveryMemory(ctx), depot)
	fmt.Fprintf(out, "forget %v %v\n", gone, err)
	h, err := m.FactsFrom(ctx, PathFor(pinned, nil), func(s Source) bool { return s.Person == "ram" })
	fmt.Fprintf(out, "from ram %q %v\n", h, err)
}

var (
	unsetID  = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f-]{27}`)
	unsetDay = regexp.MustCompile(`-until-\d{4}-\d{2}-\d{2}\.md`)
)
