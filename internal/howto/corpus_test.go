package howto

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// made is one made-up note in the shape of a real one. at is what a person
// says each of its procedures is, by a mark only that passage has.
type made struct {
	path, text string
	kind       Kind
	mark       string
}

// madeNotes are 40 notes: 10 plain procedures, 10 buried in a longer document,
// 7 half-finished, 7 stories that only sound like one, 6 plain facts.
func madeNotes() []made {
	things := []string{"kestrel", "heron", "plover", "wren", "osprey", "curlew", "dunlin", "avocet", "siskin", "linnet"}
	filler := func(thing string, n int) string {
		var b strings.Builder
		for i := range n {
			fmt.Fprintf(&b, "## 2026-0%d-1%d — %s review %d\n\nThe %s review moved to Friday, since half of the team was away. The next one is with the platform people, who want to see the numbers of last month first.\n\n", i%8+1, i%9, thing, i, thing)
		}
		return b.String()
	}
	plain := []string{
		"To deploy %s: run make image, push it, then run %sctl rollout. MARK",
		"Renewing the %s certificate takes one step: run certctl renew %s. MARK",
		"How we restart %s: drain the node, restart the service, and watch /health for a minute, %s being slow to start. MARK",
		"Whenever the %s index is stale, run %sctl reindex --all. MARK",
		"The %s backup is restored with: stop the writer, copy the newest dump from the %s bucket, load it, start the writer. MARK",
		"1. Open the %s console\n2. Choose Keys\n3. Rotate the %s key. MARK",
		"For a new member of %s: add them to the group, then have them run %sctl login. MARK",
		"Rolling back %s means running %sctl undo and telling the channel. MARK",
		"Clear the %s cache like this: systemctl stop %s, empty /var/cache, start it again. MARK",
		"Before each %s release, freeze main, tag it and let the %s nightly pass. MARK",
	}
	var out []made
	add := func(kind Kind, shape int, name, text string) {
		mark := fmt.Sprintf("[%s-%d]", kind, len(out))
		out = append(out, made{fmt.Sprintf("facts/projects/%s-%d.md", name, shape), strings.ReplaceAll(text, "MARK", mark), kind, mark})
	}
	for i, p := range plain {
		add(Procedure, 1, things[i], fmt.Sprintf(p, things[i], things[i]))
	}
	for i, p := range plain { // at the end of a subject's document, or in the middle
		text := filler(things[i], 4+i) + "## 2026-09-20 — how it is done\n\n" + fmt.Sprintf(p, things[i], things[i])
		if i%2 == 0 {
			text += "\n\n" + filler(things[i], 3)
		}
		add(Procedure, 2, things[i], text)
	}
	for i, p := range []string{
		"Deploying %s goes: build the image, then something with the registry that still has to be found out. MARK",
		"The %s key is rotated in the console, but nobody wrote down which menu. MARK",
		"To restore %s, first stop the writer. The rest is in the old wiki, which is gone. MARK",
		"How do we renew the %s domain? Ask the registrar. MARK",
		"%s failover: step 1 is to page the owner. Steps 2 and 3 to be written. MARK",
		"There is a way to reindex %s without downtime; it needs a flag, name unknown. MARK",
		"Onboarding for %s should be written up properly one day. MARK",
	} {
		add(Unfinished, 3, things[i], fmt.Sprintf(p, things[i]))
	}
	for i, p := range []string{
		"On Tuesday %s was down. First the disk was full, then somebody deleted the logs, then it came back. MARK",
		"The team ran make image, pushed it and rolled %s out on Friday night, and went for dinner. MARK",
		"Somebody restarted %s three times before it turned out that the cable was loose. MARK",
		"The %s migration went in four steps over two weeks and is finished. MARK",
		"They rotated the %s key after the leak in March and wrote to everybody. MARK",
		"First the %s contract was drafted, then it was signed, then the party began. MARK",
		"Last year the %s certificate ran out on a Sunday and was renewed by hand at night. MARK",
	} {
		add(Story, 4, things[i], fmt.Sprintf(p, things[i]))
	}
	for i, p := range []string{
		"%s is written in Go and runs on two machines. MARK", "The %s budget is decided in October. MARK",
		"%s has a new owner since May. MARK", "The operator likes short release notes for %s. MARK",
		"%s will move to the new region next year. MARK", "The steps of the %s office are slippery in winter. MARK",
	} {
		add(Other, 5, things[i], fmt.Sprintf(p, things[i]))
	}
	return out
}

// listingStore answers as the real one does: a listing has a budget for the
// whole answer and cuts every memory to its share; a read by path has all.
func listingStore(t *testing.T, notes []made) memory.Reader {
	t.Helper()
	at := time.Now().Add(-time.Hour)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var hits []any
		for _, n := range notes {
			doc := map[string]any{"path": n.path, "content": n.text, "updated_at": at.Unix()}
			if r.URL.Path == "/v1/memories" && r.URL.Query().Get("path") == n.path {
				_ = json.NewEncoder(w).Encode(doc)
				return
			}
			if len(n.text) > 300 {
				doc["content"] = n.text[:300]
			}
			hits = append(hits, doc)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"memories": hits})
	}))
	t.Cleanup(srv.Close)
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	m := memory.NewManager("howtos", "ns", t.TempDir(), db, zap.NewNop())
	t.Cleanup(m.Stop)
	m.UseGitLoom(memory.GitLoomConfig{APIKey: "k", BaseURL: srv.URL, Namespace: "ns"})
	return m.As(memory.TheOperator)
}

var anyMark = regexp.MustCompile(`\[(procedure|unfinished|story|other)-\d+\]`)

// reader is a model that judges as a person would who sees just the passage:
// one with nothing in it but reviews is no procedure, and one with a great
// deal beside the procedure is not seen to be one.
type reader struct{ *Recorded }

func (reader) Kinds(_ context.Context, passages []string) ([]Kind, error) {
	out := make([]Kind, len(passages))
	for i, p := range passages {
		out[i] = Other
		if m := anyMark.FindStringSubmatch(p); m != nil && len(p) < 1500 {
			out[i] = Kind(m[1])
		}
	}
	return out, nil
}

func (reader) Form(_ context.Context, text string) (memory.Howto, error) {
	h := deploy()
	h.Name = anyMark.FindString(text)
	return h, nil
}

// This says that the model is shown every procedure, whole and by itself, and
// that its answer is what is listed. It says nothing of how a model judges.
func TestTheDryRunShowsTheModelEveryProcedure(t *testing.T) {
	notes := madeNotes()
	if len(notes) != 40 {
		t.Fatalf("%d notes", len(notes))
	}
	var out bytes.Buffer
	if err := DryRun(context.Background(), listingStore(t, notes), reader{}, 0, &out); err != nil {
		t.Fatal(err)
	}
	flagged, half, _ := strings.Cut(out.String(), "Half-finished:")
	for _, n := range notes {
		if listed := strings.Contains(flagged, "# "+n.mark); listed != (n.kind == Procedure) {
			t.Errorf("%s %s: listed as a procedure: %v", n.path, n.mark, listed)
		}
		if n.kind == Unfinished && !strings.Contains(half, n.path) {
			t.Errorf("%s %s is not named as half-finished", n.path, n.mark)
		}
	}
}

func TestPassagesLoseNothingAndKeepWhatIntroducesAStep(t *testing.T) {
	var paras []string
	for i := range 60 {
		paras = append(paras, fmt.Sprintf("Paragraph %d %s", i, strings.Repeat("word ", 30)))
	}
	text := "## 2026-01-01 — long\n\n" + strings.Join(paras, "\n\n") + "\n\n## 2026-01-02 — wide\n\n" + strings.Repeat("log line ", 900)
	got := Passages(text)
	all := strings.Join(got, "\n")
	for i := range 60 {
		if !strings.Contains(all, fmt.Sprintf("Paragraph %d ", i)) {
			t.Errorf("paragraph %d is lost", i)
		}
	}
	for i, p := range got {
		if len(p) > maxPassage+200 || !strings.HasPrefix(p, "## 2026-01-0") {
			t.Errorf("passage %d: %d characters, begins %.30q", i, len(p), p)
		}
	}
	if !strings.Contains(got[1], strings.TrimSpace(got[0][strings.LastIndex(got[0], "Paragraph"):])) {
		t.Error("the second does not begin with the last paragraph of the first")
	}
	if strings.Count(all, "log line") < 900 {
		t.Error("a long paragraph is cut short")
	}
}
