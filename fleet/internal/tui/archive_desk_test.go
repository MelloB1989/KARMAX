package tui

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// archiveFake is the demo Fake with one closed project, receipts, and the archive calls.
type archiveFake struct {
	*fleetapi.Fake
	mu       sync.Mutex
	reopened []string
}

func (f *archiveFake) receipts() fleetapi.ProjectSummary {
	f.mu.Lock()
	defer f.mu.Unlock()
	s := fleetapi.ProjectSummary{ID: "receipts", Repo: "receipts", Base: "main", Lead: "lead-receipts", LeadState: "archived", State: "closed",
		ClosedAt: clock().Add(-3 * time.Hour), LastLine: "All milestones merged; closing.", Counts: map[string]int{"merged": 3},
		Milestones: []fleetapi.MilestoneSummary{{ID: "m1", Title: "Receipts", State: "done", Done: 3, Total: 3}}}
	if len(f.reopened) > 0 {
		s.State, s.LeadState, s.ClosedAt, s.LastLine = "active", "idle", time.Time{}, ""
	}
	return s
}

func (f *archiveFake) Projects(ctx context.Context) ([]fleetapi.ProjectSummary, error) {
	l, err := f.Fake.Projects(ctx)
	return append(l, f.receipts()), err
}

func (f *archiveFake) Project(ctx context.Context, id string) (*fleetapi.ProjectDetail, error) {
	if id == "receipts" {
		return &fleetapi.ProjectDetail{Summary: f.receipts()}, nil
	}
	return f.Fake.Project(ctx, id)
}

func (f *archiveFake) LeadConversation(_ context.Context, id string) (*fleetapi.LeadConversation, error) {
	return &fleetapi.LeadConversation{Project: id, Lead: "lead-" + id, Session: "0b5e7c1a-1111-4222-8333-944455556666", ClosedAt: clock().Add(-3 * time.Hour),
		Turns: []fleetapi.ConversationTurn{
			{Role: "user", Text: "Plan m1 for receipts."},
			{Role: "assistant", Text: "All milestones merged; closing.\x1b[2J\x07"},
			{Role: "tool", Text: "Bash"},
			{Role: "screen", Text: "> idle"},
		}}, nil
}

func (f *archiveFake) ReopenProject(_ context.Context, id string) (*fleetapi.ProjectSummary, error) {
	f.mu.Lock()
	f.reopened = append(f.reopened, id)
	f.mu.Unlock()
	return &fleetapi.ProjectSummary{ID: id, State: "active", Lead: "lead-" + id, Note: "conversation resumed"}, nil
}

func (f *archiveFake) reopenedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.reopened)
}

// archiveApp is projApp on an archiveFake: shop open in the project view, receipts closed in the list.
func archiveApp(t *testing.T, role fleetapi.Role) (*App, *archiveFake) {
	t.Helper()
	f := &archiveFake{Fake: fleetapi.NewFake(role, clock)}
	a := newApp(context.Background(), Options{Client: f, Version: "v0.3.0", NoAnim: true, Now: clock, Rand: func(int) int { return 0 }})
	a.Init()
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	snap(t, a, f.Fake)
	a.openProject("shop")
	settle(a, a.proj.start(&a.c))
	if a.proj.detail == nil {
		t.Fatal("the shop project did not load")
	}
	return a, f
}

func hasTab(a *App, title string) bool {
	return slices.ContainsFunc(a.visible(), func(tb Tab) bool { return tb.Title() == title })
}

func TestTheArchiveTabShowsOnlyWithAClosedProject(t *testing.T) {
	a, _ := projApp(t, fleetapi.RoleAdmin, 120, 40)
	if hasTab(a, "Archive") {
		t.Fatal("an Archive tab with nothing closed")
	}
	a2, _ := archiveApp(t, fleetapi.RoleAdmin)
	shows(t, a2, "Archive")
	titles := []string{}
	for _, tb := range a2.visible() {
		titles = append(titles, tb.Title())
	}
	if i := slices.Index(titles, "Archive"); i != 5 {
		t.Fatalf("the Archive tab is not after the five fixed tabs: %v", titles)
	}
	a3, _ := archiveApp(t, fleetapi.RoleGuest)
	if hasTab(a3, "Archive") {
		t.Fatal("a guest sees the Archive tab")
	}
}

func TestTheArchiveListsClosedLeadsAndOpensAConversation(t *testing.T) {
	a, _ := archiveApp(t, fleetapi.RoleAdmin)
	goProjTab(t, a, "Archive")
	shows(t, a, "receipts", "closed", "3h ago", "All milestones merged; closing.")
	golden(t, "archive_list_120x40", view(a))
	pressSettle(a, "enter")
	shows(t, a, "lead-receipts", "read-only", "Plan m1 for receipts.", "→ Bash", "final screen", "> idle")
	golden(t, "archive_conversation_120x40", view(a))
	pressSettle(a, "esc")
	shows(t, a, "All milestones merged; closing.")
}

// Review Focus 5.
func TestAKeptConversationIsDrawnWithoutItsEscapes(t *testing.T) {
	a, _ := archiveApp(t, fleetapi.RoleAdmin)
	goProjTab(t, a, "Archive")
	pressSettle(a, "enter")
	v := view(a)
	if strings.Contains(v, "\x1b[2J") || strings.Contains(v, "\x07") || !strings.Contains(ansi.Strip(v), "All milestones merged; closing.") {
		t.Fatalf("%q", v)
	}
}

func TestRReopensAfterAYes(t *testing.T) {
	a, f := archiveApp(t, fleetapi.RoleAdmin)
	goProjTab(t, a, "Archive")
	pressSettle(a, "R")
	shows(t, a, "reopen receipts? y/n")
	pressSettle(a, "n")
	if len(f.reopenedIDs()) != 0 {
		t.Fatal("n reopened")
	}
	pressSettle(a, "R", "y")
	if got := f.reopenedIDs(); !slices.Equal(got, []string{"receipts"}) {
		t.Fatalf("%v", got)
	}
	shows(t, a, "reopened receipts: conversation resumed")
}

func TestCloseNotesSayWhenAProjectClosesOrClosed(t *testing.T) {
	now := clock()
	for _, c := range []struct {
		p    fleetapi.ProjectSummary
		want string
	}{
		{fleetapi.ProjectSummary{State: "active", CloseAt: now.Add(12 * time.Minute)}, "closes in 12m"},
		{fleetapi.ProjectSummary{State: "closed", ClosedAt: now.Add(-3 * time.Hour)}, "closed 3h ago"},
		{fleetapi.ProjectSummary{State: "active"}, ""},
	} {
		if got := closeNote(c.p, now); got != c.want {
			t.Errorf("%+v: %q", c.p, got)
		}
	}
	a, _ := archiveApp(t, fleetapi.RoleAdmin)
	pressSettle(a, "p")
	shows(t, a, "receipts", "closed 3h ago")
	for range len(a.proj.list) {
		if a.proj.list[a.proj.pick].ID == "receipts" {
			break
		}
		pressSettle(a, "down")
	}
	pressSettle(a, "enter")
	shows(t, a, "receipts", "read-only")
}

func TestAClosedProjectsLeadIsNoLongerOnTheDesk(t *testing.T) {
	if got := leadsOf([]fleetapi.ProjectSummary{{ID: "shop", Lead: "lead-shop", State: "active"}, {ID: "receipts", Lead: "lead-receipts", State: "closed"}}); len(got) != 1 || got["lead-shop"] != "shop" {
		t.Fatalf("%v", got)
	}
	a, _ := archiveApp(t, fleetapi.RoleAdmin)
	a.openProject("receipts")
	settle(a, a.proj.start(&a.c))
	pressSettle(a, "L")
	shows(t, a, "receipts is closed: its lead's conversation is on the Archive tab")
}
