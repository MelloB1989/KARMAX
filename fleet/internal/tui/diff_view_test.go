package tui

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/gitdiff"
)

const diffText = `diff --git a/internal/relay/relay.go b/internal/relay/relay.go
index 1111111..2222222 100644
--- a/internal/relay/relay.go
+++ b/internal/relay/relay.go
@@ -10,7 +10,8 @@ import (
 // Relay carries a message to a peer on another machine.
 type Relay struct {
-	Addr string
+	Addr    string
+	Timeout time.Duration
 	/* the peers it knows,
 	   by name */
 	peers map[string]string
@@ -40,6 +41,6 @@ func (r *Relay) Send(to, text string) error {
 	if _, ok := r.peers[to]; !ok {
 		return fmt.Errorf("no peer %q", to)
 	}
-	return r.post(to, text)
+	return r.post(to, text, "a rather long line that will not fit in a narrow pane and has to be cut short")
 }
diff --git a/docs/old-notes.md b/docs/notes.md
similarity index 100%
rename from docs/old-notes.md
rename to docs/notes.md
diff --git a/internal/relay/relay_test.go b/internal/relay/relay_test.go
new file mode 100644
index 0000000..3333333
--- /dev/null
+++ b/internal/relay/relay_test.go
@@ -0,0 +1,5 @@
+package relay
+
+import "testing"
+
+func TestSend(t *testing.T) { t.Skip("todo") }
diff --git a/build-1.sh b/build-1.sh
deleted file mode 100644
--- a/build-1.sh
+++ /dev/null
@@ -1,2 +0,0 @@
-#!/bin/sh
-echo build
diff --git a/logo.png b/logo.png
new file mode 100644
index 0000000..4444444
Binary files /dev/null and b/logo.png differ
`

const wtText = `diff --git a/internal/relay/relay.go b/internal/relay/relay.go
--- a/internal/relay/relay.go
+++ b/internal/relay/relay.go
@@ -1,1 +1,1 @@
-package relay
+package relay // wip
`

func testDiff() *fleetapi.Diff {
	return &fleetapi.Diff{Base: "main", Head: "fleet/agent-01/relay", MergeBase: "aaaaaaa", Files: gitdiff.Parse(diffText)}
}

func testTimeline() *fleetapi.Timeline {
	at := func(m int) time.Time { return testNow.Add(-time.Duration(m) * time.Minute) }
	return &fleetapi.Timeline{Items: []fleetapi.TimelineItem{
		{Kind: fleetapi.TimelineBase, Ref: strings.Repeat("a", 40), Short: "aaaaaaa", Subject: "Merge the relay", At: at(300)},
		{Kind: fleetapi.TimelineCommit, Ref: strings.Repeat("b", 40), Short: "bbbbbbb", Subject: "relay: a timeout", At: at(90)},
		{Kind: fleetapi.TimelineSnapshot, Ref: "refs/fleet/snap/t1/1", Short: "ccccccc", Subject: "snapshot: 2 files changed", At: at(40)},
		{Kind: fleetapi.TimelineCommit, Ref: strings.Repeat("d", 40), Short: "ddddddd", Subject: "relay: test Send", At: at(5)},
	}}
}

func testDiffView() (*DiffView, *Ctx) {
	v := NewDiffView()
	v.SetDiff(testDiff())
	v.SetTimeline(testTimeline())
	return v, &Ctx{Theme: NewTheme(true), Now: testNow}
}

func dpress(v *DiffView, c *Ctx, keys ...string) tea.Cmd {
	var cmd tea.Cmd
	for _, k := range keys {
		cmd = v.Update(keyMsg(k), c)
	}
	return cmd
}

func TestDiffGoldens(t *testing.T) {
	for _, sz := range [][2]int{{80, 24}, {120, 40}, {200, 60}} {
		for _, side := range []bool{false, true} {
			v, c := testDiffView()
			v.View(c, sz[0], sz[1])
			if side {
				dpress(v, c, "s")
			}
			name := fmt.Sprintf("diff_%s_%dx%d", map[bool]string{false: "unified", true: "side"}[side], sz[0], sz[1])
			got := v.View(c, sz[0], sz[1])
			checkSize(t, got, sz[0], sz[1])
			golden(t, name, got)
		}
	}
}

func TestDiffExactSizes(t *testing.T) {
	for _, sz := range [][2]int{{0, 0}, {10, 3}, {30, 6}, {59, 20}, {60, 20}, {100, 12}, {300, 80}} {
		for _, keys := range [][]string{nil, {"s"}, {"f"}, {"w"}, {"n", "n", "n"}} {
			v, c := testDiffView()
			v.SetWorkTree(&fleetapi.Diff{Files: gitdiff.Parse(wtText)})
			v.View(c, sz[0], sz[1])
			dpress(v, c, keys...)
			checkSize(t, v.View(c, sz[0], sz[1]), sz[0], sz[1])
		}
	}
	v := NewDiffView()
	c := &Ctx{Theme: NewTheme(false), Now: testNow}
	if got := ansi.Strip(v.View(c, 80, 24)); !strings.Contains(got, "no diff to show") {
		t.Errorf("an empty viewer:\n%s", got)
	}
}

func TestDiffNarrowIsUnified(t *testing.T) {
	v, c := testDiffView()
	v.View(c, 80, 24)
	dpress(v, c, "s")
	if got := ansi.Strip(v.View(c, 80, 24)); !strings.Contains(got, "too narrow") || strings.Contains(got, "│ 11 ") {
		t.Errorf("80 columns are not unified:\n%s", got)
	}
	v.View(c, 160, 40)
	if !v.sideBySide() {
		t.Error("160 columns are not side by side")
	}
}

func TestDiffTintsChanges(t *testing.T) {
	v, c := testDiffView()
	add, del := diffTints(c.Theme)
	got := v.View(c, 120, 40)
	if !strings.Contains(got, add) || !strings.Contains(got, del) {
		t.Error("added and removed lines are not tinted")
	}
	if !strings.Contains(got, "\x1b[38;2;") {
		t.Error("the code is not highlighted")
	}
}

func TestDiffHunksAndFiles(t *testing.T) {
	v, c := testDiffView()
	v.View(c, 120, 40)
	dpress(v, c, "n")
	if v.file != 0 || v.off != 9 {
		t.Errorf("n: file %d, row %d; want the second hunk at row 9", v.file, v.off)
	}
	dpress(v, c, "n")
	if v.file != 2 || v.off != 0 {
		t.Errorf("n past the last hunk: file %d, row %d; want relay_test.go (the rename has none)", v.file, v.off)
	}
	dpress(v, c, "N")
	if v.file != 0 || v.off != 9 {
		t.Errorf("N: file %d, row %d; want back at the second hunk", v.file, v.off)
	}
	dpress(v, c, "f", "down", "down", "down")
	if v.path() != "build-1.sh" || !v.onFiles {
		t.Errorf("f then down: %q", v.path())
	}
	if cmd := dpress(v, c, "y"); cmd == nil {
		t.Error("y copies nothing")
	}
	dpress(v, c, "enter")
	if v.onFiles {
		t.Error("enter did not give the diff the keys")
	}
}

func TestDiffSearch(t *testing.T) {
	v, c := testDiffView()
	v.View(c, 120, 40)
	dpress(v, c, "/")
	if !v.Capturing() {
		t.Fatal("/ does not capture")
	}
	typeKeys(v, c, "SKIP")
	dpress(v, c, "enter")
	if v.Capturing() || v.path() != "internal/relay/relay_test.go" || v.off != 5 {
		t.Errorf("search: %q row %d", v.path(), v.off)
	}
	dpress(v, c, "/", "enter") // again: round to the first file
	if v.path() != "internal/relay/relay_test.go" || v.off != 5 {
		t.Errorf("the only match moved: %q row %d", v.path(), v.off)
	}
	dpress(v, c, "/")
	typeKeys(v, c, "nowhere")
	dpress(v, c, "enter")
	if got := ansi.Strip(v.View(c, 120, 40)); !strings.Contains(got, "no match for nowhere") {
		t.Errorf("no note for a miss:\n%s", got)
	}
}

func typeKeys(v *DiffView, c *Ctx, s string) {
	for _, r := range s {
		v.Update(tea.KeyPressMsg{Code: r, Text: string(r)}, c)
	}
}

func TestDiffTimelineLoads(t *testing.T) {
	v, c := testDiffView()
	var asked []string
	v.Load = func(it fleetapi.TimelineItem) tea.Cmd {
		asked = append(asked, it.Ref)
		return func() tea.Msg { return nil }
	}
	v.View(c, 120, 40)
	if cmd := dpress(v, c, "]"); cmd != nil || len(asked) != 0 {
		t.Error("] past the newest item loaded something")
	}
	dpress(v, c, "[")
	if len(asked) != 1 || asked[0] != "refs/fleet/snap/t1/1" || v.loading == "" {
		t.Fatalf("[ loaded %v", asked)
	}
	if got := ansi.Strip(v.View(c, 120, 40)); !strings.Contains(got, "loading 1…") {
		t.Errorf("no loading note:\n%s", got)
	}
	v.Update(DiffLoadedMsg{Ref: "stale", Diff: &fleetapi.Diff{}}, c)
	if len(v.Shown().Files) == 0 {
		t.Error("a stale answer replaced the diff")
	}
	v.Update(DiffLoadedMsg{Ref: "refs/fleet/snap/t1/1", Diff: &fleetapi.Diff{Files: gitdiff.Parse(wtText)}}, c)
	if v.loading != "" || len(v.Shown().Files) != 1 || v.path() != "internal/relay/relay.go" {
		t.Errorf("the loaded diff is not shown: %+v", v.Shown())
	}
	dpress(v, c, "[")
	v.Update(DiffLoadedMsg{Ref: asked[1], Err: errors.New("git merge-base: bad revision")}, c)
	if got := ansi.Strip(v.View(c, 120, 40)); !strings.Contains(got, "bad revision") {
		t.Errorf("no load error:\n%s", got)
	}
}

func TestDiffWorkTreeToggle(t *testing.T) {
	v, c := testDiffView()
	v.SetWorkTree(&fleetapi.Diff{Files: gitdiff.Parse(wtText)})
	if v.Shown() != v.committed {
		t.Fatal("the uncommitted diff replaced the committed one")
	}
	dpress(v, c, "w")
	if v.Shown() != v.worktree {
		t.Fatal("w did not show the uncommitted diff")
	}
	if got := ansi.Strip(v.View(c, 120, 40)); !strings.Contains(got, "uncommitted") || !strings.Contains(got, "// wip") {
		t.Errorf("the uncommitted view:\n%s", got)
	}
	only := NewDiffView()
	only.SetWorkTree(&fleetapi.Diff{Files: gitdiff.Parse(wtText)})
	if only.Shown() == nil {
		t.Error("a viewer with only uncommitted changes shows nothing")
	}
}
