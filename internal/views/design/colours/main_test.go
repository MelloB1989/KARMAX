package main

import (
	"math"
	"os"
	"strconv"
	"strings"
	"testing"
)

const (
	themesFile = "../../../../fleet/expo-chat/src/themes.ts"
	cssFile    = "../karmax.css"
)

func read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// The page and the app around it have to have the same colours.
func TestStylesheetAgreesWithTheApp(t *testing.T) {
	want, err := block(read(t, themesFile))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(read(t, cssFile), want) {
		t.Error("karmax.css has other colours than the app: run go generate ./internal/views")
	}
}

func TestAChangeInTheAppIsNoticed(t *testing.T) {
	themes := read(t, themesFile)
	was, err := block(themes)
	if err != nil {
		t.Fatal(err)
	}
	if now, err := block(strings.Replace(themes, "'#F4F6FF'", "'#F4F6FE'", 1)); err != nil || now == was {
		t.Errorf("another colour in the app changes nothing: %v", err)
	}
	for _, broken := range []string{strings.Replace(themes, "const dusk", "const dawn", 1), strings.Replace(themes, "      waiting:", "      waits:", 1)} {
		if _, err := block(broken); err == nil {
			t.Error("a colour that is gone from the app was not missed")
		}
	}
}

type rgb [3]float64

func colour(t *testing.T, hex string) (c rgb) {
	t.Helper()
	n, err := strconv.ParseUint(strings.TrimPrefix(hex, "#"), 16, 32)
	if err != nil || len(hex) != 7 {
		t.Fatalf("%q is no colour", hex)
	}
	return rgb{float64(n >> 16), float64(n >> 8 & 255), float64(n & 255)}
}

func mix(a, b rgb, share float64) (c rgb) {
	for i := range c {
		c[i] = a[i]*share + b[i]*(1-share)
	}
	return c
}

func contrast(a, b rgb) float64 {
	light := func(c rgb) float64 {
		for i, v := range c {
			if v /= 255; v <= .04045 {
				c[i] = v / 12.92
			} else {
				c[i] = math.Pow((v+.055)/1.055, 2.4)
			}
		}
		return .2126*c[0] + .7152*c[1] + .0722*c[2]
	}
	x, y := light(a), light(b)
	return (max(x, y) + .05) / (min(x, y) + .05)
}

// Words can be read on every ground, and marks be seen, in all four sets.
func TestContrast(t *testing.T) {
	themes := read(t, themesFile)
	for _, set := range sets {
		for _, mode := range []string{"light", "dark"} {
			all, err := colours(themes, set, mode)
			if err != nil {
				t.Fatal(err)
			}
			c := func(name string) rgb { return colour(t, all[name]) }
			atLeast := func(what string, got, want float64) {
				if got < want {
					t.Errorf("%s %s: %s has a contrast of %.2f, want %.1f", set, mode, what, got, want)
				}
			}
			for _, ground := range []string{"bg", "surface", "raised", "well"} {
				for _, words := range []string{"text", "muted", "quiet"} {
					atLeast(words+" on "+ground, contrast(c(words), c(ground)), 4.5)
				}
			}
			for _, words := range []string{"text", "muted"} {
				atLeast(words+" on accent-soft", contrast(c(words), c("accent-soft")), 4.5)
			}
			for _, state := range []string{"accent", "live", "done", "waiting", "broken"} {
				atLeast(state+" on raised", contrast(c(state), c("raised")), 4.5)
				atLeast(state+" on its badge", contrast(mix(c(state), c("text"), .76), mix(c(state), c("raised"), .18)), 4.5)
			}
			atLeast("on-accent on accent", contrast(c("on-accent"), c("accent")), 4.5)
			for _, mark := range []string{"c1", "c2", "c3", "c4", "c5", "c6"} {
				for _, ground := range []string{"bg", "raised"} {
					atLeast(mark+" on "+ground, contrast(c(mark), c(ground)), 3)
				}
			}
		}
	}
}
