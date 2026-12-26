package tui

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/MelloB1989/karmax/fleet/internal/custom"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

func TestEverySplashEndsOnTheLogo(t *testing.T) {
	t.Parallel()
	for _, dark := range []bool{true, false} {
		th := NewTheme(dark)
		for _, sz := range [][2]int{{44, 9}, {80, 24}, {200, 60}} {
			want := splashView(th, custom.DefaultName, 0, 1, bootAnim, sz[0], sz[1])
			for i, s := range splashes {
				got := splashView(th, custom.DefaultName, i, uint64(i+7), bootAnim, sz[0], sz[1])
				if got != want {
					t.Errorf("%s at %dx%d (dark %v) ends on another frame:\n%s", s.name, sz[0], sz[1], dark, ansi.Strip(got))
				}
				if held := splashView(th, custom.DefaultName, i, uint64(i+7), bootFrames-1, sz[0], sz[1]); held != got {
					t.Errorf("%s moves during the hold", s.name)
				}
				if dark && sz[0] == 80 {
					golden(t, "splash_"+s.name+"_80x24", got)
				}
			}
		}
	}
}

func TestSplashFramesFillTheScreenAndDiffer(t *testing.T) {
	t.Parallel()
	th := NewTheme(true)
	for _, sz := range [][2]int{{44, 9}, {80, 24}, {120, 40}} {
		seen := map[string]string{}
		for i, s := range splashes {
			for n := 0; n <= bootAnim; n++ {
				v := splashView(th, custom.DefaultName, i, 3, n, sz[0], sz[1])
				checkSize(t, v, sz[0], sz[1])
				if v != splashView(th, custom.DefaultName, i, 3, n, sz[0], sz[1]) {
					t.Fatalf("%s frame %d is not the same twice for one seed", s.name, n)
				}
				if n == bootAnim/2 {
					if other, dup := seen[v]; dup {
						t.Errorf("%s and %s look the same midway", s.name, other)
					}
					seen[v] = s.name
				}
			}
		}
	}
}

func TestPickSplashNeverRepeats(t *testing.T) {
	t.Parallel()
	state := filepath.Join(t.TempDir(), "fleetctl", "splash")
	n, last, seen := len(splashes), -1, map[int]bool{}
	for k := range 200 {
		got := pickSplash(state, n, func(m int) int { return k * k % m })
		if got == last || got < 0 || got >= n {
			t.Fatalf("launch %d picked %d after %d", k, got, last)
		}
		last, seen[got] = got, true
	}
	for i := range n { // whatever the draw, from every last one
		for r := range n - 1 {
			if err := os.WriteFile(state, []byte{byte('0' + i)}, 0o600); err != nil {
				t.Fatal(err)
			}
			got := pickSplash(state, n, func(int) int { return r })
			if got == i {
				t.Errorf("draw %d repeated %d", r, i)
			}
			seen[got] = true
		}
	}
	if len(seen) != n {
		t.Errorf("only %d of %d were ever picked", len(seen), n)
	}
}

func TestPickSplashWithoutAState(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("99 bottles"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, state := range []string{"", dir, filepath.Join(bad, "under-a-file"), bad} {
		asked := 0
		if got := pickSplash(state, 5, func(m int) int { asked = m; return 4 }); got != 4 || asked != 5 {
			t.Errorf("state %q: picked %d of %d, want 4 of 5", state, got, asked)
		}
	}
}

func TestNoSplashStillAnimates(t *testing.T) {
	t.Parallel()
	f := fleetapi.NewFake(fleetapi.RoleAdmin, clock)
	state := filepath.Join(t.TempDir(), "splash")
	a := newApp(context.Background(), Options{Client: f, NoSplash: true, SplashState: state, Now: clock})
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	if a.booting {
		t.Fatal("NoSplash booted")
	}
	snap(t, a, f)
	if !a.ticking {
		t.Error("NoSplash stopped the sprites")
	}
	if _, err := os.Stat(state); err == nil {
		t.Error("NoSplash wrote a pick")
	}
}

func TestASmallTerminalSplashIsBrief(t *testing.T) {
	t.Parallel()
	a, _ := testApp(t, fleetapi.RoleAdmin, 40, 8, true)
	if v := ansi.Strip(view(a)); !strings.Contains(v, "KARMAX") {
		t.Errorf("no name on a small terminal:\n%s", v)
	}
	for range bootSmall {
		a.Update(bootTickMsg{})
	}
	if a.booting {
		t.Error("a small terminal held the full splash")
	}
}

func TestASlowTerminalDropsSplashFrames(t *testing.T) {
	t.Parallel()
	a, _ := testApp(t, fleetapi.RoleAdmin, 120, 40, true)
	ticks := 0
	for at := clock(); a.booting && ticks < bootFrames; at = at.Add(5 * bootTick) {
		a.Update(bootTickMsg{at})
		ticks++
	}
	if want := bootFrames/5 + 1; a.booting || ticks > want {
		t.Errorf("at a fifth of the speed the splash took %d ticks, want at most %d", ticks, want)
	}
}
