package views

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestShadowsAndFiltersHaveLimits(t *testing.T) {
	const some = "write that rule by itself"
	many := func(n int) string { return strings.Repeat(`<p class="a">a</p>`, n) }
	for name, c := range map[string]struct{ html, css, says string }{
		"long blur":                {many(1), ".a { filter: blur(900px); }", "blur() with a length in px up to 64"},
		"blur in another unit":     {many(1), ".a { filter: blur(20em); }", "blur()"},
		"blur worked out":          {many(1), ".a { filter: blur(calc(30px * 30)); }", "blur()"},
		"blur behind":              {many(1), ".a { backdrop-filter: blur(65px); }", "blur()"},
		"blur of a maker":          {many(1), ".a { -webkit-filter: blur(65px); }", "blur()"},
		"filter of a variable":     {many(1), ".a { --x: blur(900px); filter: var(--x); }", "no var"},
		"many filters":             {many(1), ".a { filter: " + strings.Repeat("blur(9px)", 5) + "; }", "up to 4 functions"},
		"filter taken over":        {many(1), "* { filter: inherit; }", "up to 4 functions"},
		"long shadow":              {many(1), ".a { box-shadow: 0 0 65px red; }", "up to 64 each"},
		"far shadow":               {many(1), ".a { box-shadow: -900px 0 red; }", "up to 64 each"},
		"wide shadow":              {many(1), ".a { box-shadow: 0 0 0 65px red; }", "up to 64 each"},
		"shadow in another unit":   {many(1), ".a { box-shadow: 0 0 9vw red; }", "lengths in px"},
		"shadow worked out":        {many(1), ".a { box-shadow: 0 0 calc(9px * 99) red; }", "no calc"},
		"two lengths in one":       {many(1), ".a { box-shadow: 0 0 1px+900px red; }", "lengths in px"},
		"shadow of two colours":    {many(1), ".a { box-shadow: 0 0 red blue; }", "one plain colour"},
		"shadow of a variable":     {many(1), ".a { box-shadow: var(--x); }", "lengths in px"},
		"shadow taken over":        {many(1), "* { box-shadow: inherit; }", "lengths in px"},
		"many shadows":             {many(1), ".a { box-shadow: 0 0 red, 0 0 red, 0 0 red, 0 0 red, 0 0 red; }", "5 shadows, and 4 is the most"},
		"shadow of letters":        {many(1), ".a { text-shadow: 0 0 65px red; }", "up to 64 each"},
		"long drop-shadow":         {many(1), ".a { filter: drop-shadow(0 0 65px red); }", "drop-shadow()"},
		"in capitals":              {many(1), ".a { BOX-SHADOW: 0 0 65PX red; }", "up to 64 each"},
		"behind a comment":         {many(1), ".a { box-shadow/* ; */: 0 0 /* } */ 65px red; }", "up to 64 each"},
		"after a text":             {many(1), ".a::before { content: ';}/*'; box-shadow: 0 0 65px red; }", "up to 64 each"},
		"last, without a ;":        {many(1), ".a { color: red; box-shadow: 0 0 65px red }", "up to 64 each"},
		"in a style":               {`<p style="box-shadow: 0 0 65px red">a</p>`, "", "html line 1, style on <p>: box-shadow"},
		"on a shape":               {`<svg><path d="M0 0" style="filter: blur(65px)"/></svg>`, "", "blur()"},
		"in @media":                {many(1), "@media (min-width: 1px) { .a { box-shadow: 0 0 65px red; } }", "up to 64 each"},
		"in @media in a rule":      {many(41), ".a { @media (min-width: 1px) { box-shadow: 0 0 red; } }", "up to 41 elements"},
		"in a rule in a rule":      {many(1), ".a { .b & { box-shadow: 0 0 red; } }", some},
		"after a rule in a rule":   {many(1), ".a { b { color: red; } box-shadow: 0 0 65px red; }", "up to 64 each"},
		"in @keyframes":            {many(1), "@keyframes x { to { box-shadow: 0 0 red; } }", "@keyframes; move opacity or transform"},
		"after a variable":         {many(1), ".a { --x: { a; b }; box-shadow: 0 0 65px red; }", "up to 64 each"},
		"colour that is a shadow":  {many(1), ".a { --x: red, 0 0 900px red; box-shadow: 0 0 var(--x); }", "--x, which is not one plain colour"},
		"colour that is a length":  {many(1), ".a { --x: 900px; box-shadow: 0 0 var(--x); }", "--x, which is not one plain colour"},
		"colour set in a style":    {`<p class="a" style="--x: 900px">a</p>`, ".a { box-shadow: 0 0 var(--x); }", "--x, which is not one plain colour"},
		"a size of the design":     {many(1), ".a { box-shadow: 0 0 var(--k-radius-full); }", "--k-radius-full, which is not one plain colour"},
		"colour with a stand-in":   {many(1), ".a { box-shadow: 0 0 var(--x, 0 900px); }", "lengths in px"},
		"everything taken over":    {many(1), "* { all: inherit; }", "all is not allowed"},
		"many of a class":          {many(41), ".a { box-shadow: 0 0 red; }", "up to 41 elements have a shadow or a filter, and 40 is the most"},
		"many of a tag":            {many(41), "div p { box-shadow: 0 0 red; }", "up to 41 elements"},
		"every one":                {many(41), "* { box-shadow: 0 0 red; }", "40 is the most"},
		"every one of a list":      {many(41), "div, :is(.a) { box-shadow: 0 0 red; }", "40 is the most"},
		"every one not something":  {many(41), ":not(.b) { box-shadow: 0 0 red; }", "40 is the most"},
		"many in several rules":    {many(21), ".a { box-shadow: 0 0 red; } .a::before { filter: blur(1px); }", "up to 42 elements"},
		"many with styles":         {strings.Repeat(`<p style="filter:blur(1px)">a</p>`, 41), "", "up to 41 elements"},
		"letters in many elements": {`<div class="b">` + many(41) + `</div>`, ".b { text-shadow: 0 0 red; }", "up to 42 elements"},
		"letters of the body":      {many(41), "body { text-shadow: 0 0 red; }", "40 is the most"},
	} {
		t.Run(name, func(t *testing.T) {
			if err := Check(c.html, c.css); err == nil || !strings.Contains(err.Error(), c.says) {
				t.Errorf("%v, want %q", err, c.says)
			}
		})
	}
}

func TestAFewShadowsAreAllowed(t *testing.T) {
	html := strings.Repeat("<p>a</p>", 500) + strings.Repeat(`<div class="Card on"><b>a</b></div>`, 10)
	for _, css := range []string{
		".Card { box-shadow: 0 2px 12px rgb(0 0 0 / .2), inset 0 0 0 1px var(--k-accent); }",
		".Card { box-shadow: 0 0 64px color-mix(in srgb, var(--k-text) 20%, transparent) !important; }",
		"@media (min-width: 1px) { p + .Card.on:not(.off)::before { filter: blur(12px) saturate(1.2); } }",
		".Card { --mine: #ff0000; box-shadow: 0 0 var(--mine); }",
		".Card { text-shadow: 0 1px 2px #000; }",
		".none { box-shadow: 0 0 red; }",
		"* { box-shadow: none; filter: none; transition: box-shadow .2s; }",
		"@supports (box-shadow: 0 0 900px red) { p { color: red; } }",
		"@keyframes x { to { opacity: 1; transform: none; } }",
	} {
		if err := Check(html, css); err != nil {
			t.Errorf("%s: %v", css, err)
		}
	}
}

// A page as large as they come is judged soon, whatever is in it.
func TestShadowsAreCountedSoon(t *testing.T) {
	fill := func(s string, most int) string { return strings.Repeat(s, most/len(s)) }
	var rules strings.Builder
	for i := 0; rules.Len() < MaxCSS-100; i++ {
		fmt.Fprintf(&rules, ".b%d,p i{box-shadow:0 0 var(--k-text)}", i)
	}
	for name, c := range map[string]struct{ html, css string }{
		"rules":  {fill("<p>a</p>", MaxHTML), rules.String()},
		"styles": {fill(`<p style="box-shadow:none">a</p>`, MaxHTML), ""},
		"list":   {"<p>a</p>", ".a{box-shadow:" + fill("0 0 red,", MaxCSS-100) + "0 0 red}"},
	} {
		start := time.Now()
		_ = Check(c.html, c.css)
		if took := time.Since(start); took > 5*time.Second {
			t.Errorf("%s took %v", name, took)
		}
	}
}

func TestHiddenLettersInAnyFormAreRefused(t *testing.T) {
	for _, c := range []rune{0x202E, 0x200B, 0x200E, 0x200F, 0x061C, 0x2060, 0x2066, 0xFEFF, 0xE0041} {
		says := fmt.Sprintf("hidden character U+%04X", c)
		for _, html := range []string{
			"<p>a" + string(c) + "b</p>", fmt.Sprintf("<p>a&#x%X;b</p>", c), fmt.Sprintf("<p>a&#%d;b</p>", c),
			fmt.Sprintf(`<p title="a&#x%X;b">a</p>`, c),
		} {
			if err := Check(html, ""); err == nil || !strings.Contains(err.Error(), says) {
				t.Errorf("%q: %v, want %q", html, err, says)
			}
		}
	}
	if err := Check("<p>&rlm;a</p>", ""); err == nil {
		t.Error("a hidden character by its name was allowed")
	}
	if err := checkAbout("a\u200bb", "sun", ""); err == nil {
		t.Error("a title with a hidden character was allowed")
	}
	// What is written with them needs the joiners; the rest is plain to see.
	if err := Check("<p>👩\u200d🚀 می\u200cخواهم &zwj; a&nbsp;b &amp; &lt; &shy;c</p>", ""); err != nil {
		t.Error(err)
	}
}

func TestATermStandsInAList(t *testing.T) {
	for html, may := range map[string]bool{
		"<dl><dt>a</dt><dd>b</dd></dl>":                                                   true,
		"<dl><div><dt>a</dt><dd>b</dd></div></dl>":                                        true,
		"<dl><dt>a</dt><dd><div><dl><div><dt>b</dt><dd>c</dd></div></dl></div></dd></dl>": true,
		"<dl><dt>a<div><dt>x</dt></div></dt></dl>":                                        false,
		"<dl><dd>a<div><div><dd>x</dd></div></div></dd></dl>":                             false,
		"<div><dt>x</dt></div>":                                                           false,
	} {
		if err := Check(html, ""); (err == nil) != may {
			t.Errorf("%s: %v, want it allowed: %v", html, err, may)
		}
	}
}

// Filters in each other are painted once more for each one around them, so
// what they have together counts, not what each has.
func TestFiltersInEachOther(t *testing.T) {
	in := func(n int, class string) string {
		return strings.Repeat(`<div class="`+class+`">`, n) + "a" + strings.Repeat("</div>", n)
	}
	const says = "filters that lie in each other have up to "
	for name, c := range map[string]struct {
		html, css string
		sum       int // 0: allowed
	}{
		"four":                     {in(4, "a"), ".a { filter: blur(9px); }", 0},
		"five":                     {in(5, "a"), ".a { filter: blur(9px); }", 5},
		"side by side":             {strings.Repeat(in(1, "a"), 40), ".a { filter: blur(9px) blur(9px) blur(9px) blur(9px); }", 0},
		"after one that is closed": {in(3, "a") + in(4, "a"), ".a { filter: blur(9px); }", 0},
		"two long ones":            {`<div class="a"><p>b</p><i class="b">a</i></div>`, ".a, .b { filter: blur(1px) blur(1px) blur(1px); }", 6},
		"far in":                   {`<div class="a">` + in(9, "x") + `<p><b class="b">a</b></p></div>`, ".a { filter: blur(1px) blur(1px); } .b { filter: blur(1px) blur(1px) blur(1px); }", 5},
		"of two kinds":             {in(2, "a"), ".a { filter: blur(1px); backdrop-filter: blur(1px) blur(1px); }", 6},
		"a maker's name for one":   {in(2, "a"), ".a { -webkit-backdrop-filter: blur(1px) saturate(2); backdrop-filter: blur(1px) saturate(2); }", 0},
		"two rules for one":        {in(1, "a b"), ".a { filter: blur(1px) blur(1px) blur(1px); } .b { filter: blur(1px) blur(1px); }", 0},
		"a short rule after":       {in(2, "a"), ".a { filter: blur(1px) blur(1px) blur(1px); } .a { filter: blur(1px); }", 6},
		"with styles":              {strings.Repeat(`<div style="filter:blur(1px)">`, 5) + "a" + strings.Repeat("</div>", 5), "", 5},
		"a style in a rule":        {`<div class="a"><p style="filter:blur(1px)">a</p></div>`, ".a { filter: blur(1px) blur(1px) blur(1px) blur(1px); }", 5},
		"a box css makes":          {in(1, "a"), ".a { filter: blur(1px) blur(1px); } .a::before { filter: blur(1px) blur(1px) blur(1px); }", 5},
		"a box in the old way":     {in(1, "a"), ".a { filter: blur(1px) blur(1px); } .a:after { filter: blur(1px) blur(1px) blur(1px); }", 5},
		"the body around it":       {in(1, "a"), "body { filter: blur(1px) blur(1px); } .a { filter: blur(1px) blur(1px) blur(1px); }", 5},
		"the page around it":       {in(1, "a"), "html, body { filter: blur(1px) blur(1px); } .a { filter: blur(1px); }", 5},
		"every one":                {in(3, "a"), "* { filter: blur(1px); }", 5},
		"every one not something":  {in(3, "a"), ":not(.b) { filter: blur(1px); }", 5},
		"tag and class":            {in(5, "a"), "p.a { filter: blur(1px); } div.b { filter: blur(1px); }", 0},
		"none":                     {in(9, "a"), ".a { filter: none; }", 0},
		"shadows":                  {in(9, "a"), ".a { box-shadow: 0 0 red, 0 0 red; }", 0},
	} {
		t.Run(name, func(t *testing.T) {
			err := Check(c.html, c.css)
			if c.sum == 0 && err != nil {
				t.Error(err)
			}
			if want := fmt.Sprint(says, c.sum, " functions together, and 4 is the most"); c.sum > 0 && (err == nil || !strings.Contains(err.Error(), want)) {
				t.Errorf("%v, want %q", err, want)
			}
		})
	}
}
