// Command colours writes the four colour sets of the app into karmax.css. The
// colours the app has come from its own list, fleet/expo-chat/src/themes.ts;
// the ones only a page needs (wells, quiet words, charts, the glow) are chosen
// here, for light and for dark each. Run it with: go generate ./internal/views
package main

import (
	"fmt"
	"log"
	"os"
	"regexp"
	"strings"
)

// sets are in the order of the app's list; the first is shown when a page names
// none.
var sets = []string{"rose", "dusk", "ember", "aurora"}

// taken are the variables that come from the app, with the app's names.
var taken = [][2]string{
	{"bg", "background"}, {"surface", "surface"}, {"raised", "raised"}, {"text", "text"}, {"muted", "muted"}, {"line", "line"},
	{"accent", "accent"}, {"on-accent", "onAccent"}, {"live", "live"}, {"done", "done"}, {"waiting", "waiting"}, {"broken", "broken"},
}

// chosen are the page's own. The chart colours keep their order: neighbours can
// be told apart by eyes that do not see red or green.
var chosen = map[string]map[string]string{
	"rose dark": {"well": "#1A0F1C", "quiet": "#A98BA1", "accent-soft": "#4A1A38", "glow-1": "#C2185B", "glow-2": "#8E3FA8", "glow-a": ".62",
		"c": "#E0488C #3E8FE0 #C98A1E #9A6BEA #1F9E7A #D4603C"},
	"rose light": {"well": "#F3DFEA", "quiet": "#7E5A74", "accent-soft": "#FBDCEA", "glow-1": "#FF8FBE", "glow-2": "#C9A6FF", "glow-a": ".6",
		"c": "#C22A72 #2A78D6 #B87A00 #7A4FD0 #0E8A66 #D0552A"},
	"dusk dark": {"well": "#190F20", "quiet": "#A890AE", "accent-soft": "#4C1C3A", "glow-1": "#D9583A", "glow-2": "#8A2F7E", "glow-a": ".56",
		"c": "#E8507F #3E8FE0 #D0791F #9A6BEA #1F9E7A #BC9418"},
	"dusk light": {"well": "#F7E1E7", "quiet": "#7F5B70", "accent-soft": "#FDDDE6", "glow-1": "#FFB27A", "glow-2": "#FF8FB4", "glow-a": ".6",
		"c": "#C42560 #2A78D6 #B8620A #7A4FD0 #0E8A66 #A08000"},
	"ember dark": {"well": "#18100A", "quiet": "#AE917E", "accent-soft": "#4F2810", "glow-1": "#D2560F", "glow-2": "#9A2440", "glow-a": ".54",
		"c": "#D9641C #3E8FE0 #D8548F #9A6BEA #1F9E7A #B98A12"},
	"ember light": {"well": "#F9E6D6", "quiet": "#7D5F4B", "accent-soft": "#FFE2CC", "glow-1": "#FFB06B", "glow-2": "#FF9A8A", "glow-a": ".58",
		"c": "#C2500E #2A78D6 #C03A7C #7A4FD0 #0E8A66 #A87C00"},
	"aurora dark": {"well": "#0C1022", "quiet": "#8D98BC", "accent-soft": "#22306A", "glow-1": "#2B55D9", "glow-2": "#127F88", "glow-a": ".6",
		"c": "#5C7FF0 #C98A1E #D6558F #9A6BEA #1F9E7A #D4603C"},
	"aurora light": {"well": "#E3E9FD", "quiet": "#59638A", "accent-soft": "#DDE5FF", "glow-1": "#8FB0FF", "glow-2": "#8FE6DC", "glow-a": ".62",
		"c": "#2F55E8 #B87A00 #C22A72 #7A4FD0 #0E8A66 #C8502A"},
}

const (
	begin = "/* colours: made by go generate ./internal/views, do not edit */\n"
	end   = "/* end of colours */\n"
)

// colours reads one set from the app's list, in one mode, by the page's names.
func colours(themes, set, mode string) (map[string]string, error) {
	_, block, ok := strings.Cut(themes, "const "+set+": ThemeSet = {")
	if ok {
		block, _, ok = strings.Cut(block, "\n};")
	}
	if ok {
		_, block, ok = strings.Cut(block, "\n    "+mode+": {")
	}
	if ok {
		block, _, ok = strings.Cut(block, "\n    },")
	}
	if !ok {
		return nil, fmt.Errorf("the app's list has no set %q in %s", set, mode)
	}
	out := map[string]string{}
	for _, t := range taken {
		m := regexp.MustCompile(`(?m)^      ` + t[1] + `: '(#[0-9A-F]{6})',$`).FindStringSubmatch(block)
		if m == nil {
			return nil, fmt.Errorf("%s %s has no colour %q", set, mode, t[1])
		}
		out[t[0]] = m[1]
	}
	for name, value := range chosen[set+" "+mode] {
		if name != "c" {
			out[name] = value
			continue
		}
		for i, c := range strings.Fields(value) {
			out[fmt.Sprint("c", i+1)] = c
		}
	}
	return out, nil
}

var order = strings.Fields("bg surface raised well text muted quiet line accent accent-soft on-accent live done waiting broken c1 c2 c3 c4 c5 c6 glow-1 glow-2 glow-a")

// block is the part of karmax.css that this program writes.
func block(themes string) (string, error) {
	var b strings.Builder
	b.WriteString(begin)
	for i, set := range sets {
		for _, mode := range []string{"dark", "light"} {
			c, err := colours(themes, set, mode)
			if err != nil {
				return "", err
			}
			sel := fmt.Sprintf("[data-scheme=%s][data-mode=%s]", set, mode)
			if i == 0 {
				// Without a set it is the first one, without a mode it is dark.
				sel = "[data-mode=light]"
				if mode == "dark" {
					sel = ":root"
				}
			}
			fmt.Fprintf(&b, "%s {\n  color-scheme: %s;\n ", sel, mode)
			for n, name := range order {
				if n > 0 && n%5 == 0 {
					b.WriteString("\n ")
				}
				fmt.Fprintf(&b, " --k-%s: %s;", name, c[name])
			}
			b.WriteString("\n}\n")
		}
	}
	b.WriteString(end)
	return b.String(), nil
}

// put replaces that part in the stylesheet.
func put(css, block string) (string, error) {
	before, rest, ok := strings.Cut(css, begin)
	_, after, ok2 := strings.Cut(rest, end)
	if !ok || !ok2 {
		return "", fmt.Errorf("the stylesheet has no place for the colours")
	}
	return before + block + after, nil
}

func main() {
	log.SetFlags(0)
	if len(os.Args) != 3 {
		log.Fatal("usage: colours <themes.ts> <karmax.css>")
	}
	themes, err := os.ReadFile(os.Args[1])
	if err != nil {
		log.Fatal(err)
	}
	css, err := os.ReadFile(os.Args[2])
	if err != nil {
		log.Fatal(err)
	}
	b, err := block(string(themes))
	if err != nil {
		log.Fatal(err)
	}
	out, err := put(string(css), b)
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(os.Args[2], []byte(out), 0o644); err != nil {
		log.Fatal(err)
	}
}
