package views

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"strings"
	"testing"
	"time"

	"golang.org/x/net/html"
)

func pngOf(t testing.TB, w, h int) string {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

// Each of these is a way past the check, or a thing a view may not do. Every
// refusal has to name the place and the thing, for the session mends by it.
func TestCheckRefuses(t *testing.T) {
	img := pngOf(t, 2, 2)
	for name, c := range map[string]struct{ html, css, says string }{
		"script":                       {"<p>a</p>\n<script>alert(1)</script>", "", "html line 2: <script> is not allowed"},
		"script, odd case":             {"<ScRiPt>x</sCrIpT>", "", "<ScRiPt> is not allowed"},
		"script, self closed":          {"<p>a</p><script/>", "", "<script>"},
		"script in svg":                {"<svg><script>x</script></svg>", "", "<script>"},
		"script split by a tag":        {"<scr<script>ipt>x</script>", "", "<scr"},
		"script without an end":        {"<p>a</p><script>x", "", "<script>"},
		"script, slash for a space":    {"<script/src='x'>", "", "script"},
		"script after a broken tag":    {"<p <script>x</script>", "", "cannot be read"},
		"script in a quote never shut": {`<p title="><script>x</script>`, "", "no closing quote"},
		"script behind a missing quote": {
			`<p title="a>b</p><p title="><script>x</script>`, "", "a quote missing"},
		"script in a comment":      {"<!--><script>x</script>-->", "", "comments"},
		"odd comment end":          {"<!-- --!><script>x</script> -->", "", "comments"},
		"comment":                  {"<p>a</p><!-- a -->", "", "comments"},
		"cdata":                    {"<svg><![CDATA[<script>]]></svg>", "", "comments and declarations"},
		"processing instruction":   {"<?xml-stylesheet href='x'?>", "", "comments and declarations"},
		"doctype":                  {"<!doctype html><p>a</p>", "", "comments and declarations"},
		"event":                    {`<p onclick="x()">a</p>`, "", "onclick on <p> is not allowed: a view runs no code"},
		"event, odd case":          {`<p OnClick="x()">a</p>`, "", "OnClick"},
		"event after a slash":      {`<img/onerror="x()">`, "", "cannot be read"},
		"event without a space":    {`<p class="a"onclick="x()">a</p>`, "", "cannot be read"},
		"event on svg":             {`<svg onload="x()"></svg>`, "", "onload"},
		"event without quotes":     {`<p onclick=x()>a</p>`, "", "in quotes"},
		"event after a line break": {"<p\nonclick='x()'>a</p>", "", "html line 2: onclick"},
		"form":                     {`<form action="x"></form>`, "", "<form> is not allowed: a view takes no input"},
		"input":                    {`<input type="text">`, "", "<input>"},
		"button":                   {`<button>a</button>`, "", "<button>"},
		"textarea hides a tag":     {`<textarea></textarea><script>x</script>`, "", "<script>"},
		"noscript":                 {`<noscript><p title="</noscript><script>x</script>"></p></noscript>`, "", "<noscript>"},
		"template":                 {`<template><p>a</p></template>`, "", "<template>"},
		"iframe":                   {`<iframe srcdoc="a"></iframe>`, "", "<iframe>"},
		"object":                   {`<object data="x"></object>`, "", "<object>"},
		"embed":                    {`<embed src="x">`, "", "<embed>"},
		"link":                     {`<link rel="stylesheet" href="x">`, "", "<link>"},
		"meta":                     {`<meta http-equiv="refresh" content="0;url=x">`, "", "<meta>"},
		"base":                     {`<base href="x">`, "", "<base>"},
		"audio":                    {`<audio src="x"></audio>`, "", "<audio>"},
		"video":                    {`<video src="x"></video>`, "", "<video>"},
		"style tag":                {`<style>p{}</style>`, "", "give the rules in css"},
		"mathml":                   {`<math><mtext><p>a</p></mtext></math>`, "", "<math>"},
		"own tag":                  {`<x-a>a</x-a>`, "", "<x-a>"},
		"link away":                {`<a href="https://example.com">a</a>`, "", "write the address as text"},
		"href on another tag":      {`<p href="x">a</p>`, "", "href on <p> is not allowed: a view leads nowhere"},
		"xlink":                    {`<svg><path xlink:href="x" d="M0 0"/></svg>`, "", "xlink:href"},
		"use":                      {`<svg><use href="#a"/></svg>`, "", "<use>"},
		"id":                       {`<p id="a">a</p>`, "", "id on <p> is not allowed: use class"},
		"another colour set":       {`<div data-mode="light">a</div>`, "", "data-mode"},
		"srcset":                   {`<img srcset="x 1x">`, "", "srcset"},

		"foreignObject":           {`<svg><foreignObject><p>a</p></foreignObject></svg>`, "", "<foreignObject> is not allowed"},
		"html in svg":             {`<svg><p>a</p></svg>`, "", "<p> may not stand in an <svg>"},
		"svg in svg":              {`<svg><svg></svg></svg>`, "", "<svg> may not stand in an <svg>"},
		"svg in svg, deeper":      {`<svg><g><svg><script>x</script></svg></g></svg>`, "", "<svg> may not stand"},
		"svg title":               {`<svg><title><script>x</script></title></svg>`, "", "<title>"},
		"svg desc":                {`<svg><desc><p>a</p></desc></svg>`, "", "<desc>"},
		"svg image":               {`<svg><image href="x"/></svg>`, "", "<image>"},
		"svg animates an address": {`<svg><animate attributeName="href" to="x"/></svg>`, "", "<animate>"},
		"svg style":               {`<svg><style>p{}</style></svg>`, "", "<style>"},
		"shape outside svg":       {`<circle r="2"/>`, "", "<circle> goes only into an <svg>"},
		"svg fill by address":     {`<svg><path fill="url(https://example.com/a)" d="M0 0"/></svg>`, "", "fill on <path>: url( is not allowed"},
		"svg fill by its own id":  {`<svg><path fill="URL(#a)" d="M0 0"/></svg>`, "", "URL( is not allowed"},
		"svg fill, entity":        {`<svg><path fill="&#117;rl(x)" d="M0 0"/></svg>`, "", "without &…;"},
		"svg fill, escape":        {`<svg><path fill="\75rl(x)" d="M0 0"/></svg>`, "", "backslash"},
		"other namespace":         {`<svg xmlns="http://www.w3.org/1999/xhtml"></svg>`, "", "xmlns"},

		"style url":             {`<p style="background:url(x)">a</p>`, "", "html line 1, style on <p>: url( is not allowed: a view loads nothing"},
		"style url, entity":     {`<p style="background:&#117;rl(x)">a</p>`, "", "without &…;"},
		"style url, bracket":    {`<p style="background:url&lpar;x)">a</p>`, "", "without &…;"},
		"style url, no semi":    {`<p style="background:&#117rl(x)">a</p>`, "", "without &…;"},
		"style escape":          {`<p style="background:\75 rl(x)">a</p>`, "", "backslash"},
		"style with rules":      {`<p style="}p{color:red">a</p>`, "", "} closes nothing"},
		"style with a block":    {`<p style="{color:red}">a</p>`, "", "{ is not allowed here"},
		"style, bracket open":   {`<p style="width:calc(1px">a</p>`, "", "never closed"},
		"style, comment open":   {`<p style="/* a">a</p>`, "", "comment has no end"},
		"style twice":           {`<p style="color:red" style="background:url(x)">a</p>`, "", "style twice"},
		"style, at rule inside": {`<p style="@import 'x'">a</p>`, "", "@import"},

		"image from the net":     {`<img src="https://example.com/a.png">`, "", "takes only data:image/png, jpeg or webp"},
		"image, svg":             {`<img src="data:image/svg+xml;base64,PHN2Zz4=">`, "", "takes only"},
		"image, html":            {`<img src="data:text/html;base64,PHA+">`, "", "takes only"},
		"image, gif":             {`<img src="data:image/gif;base64,R0lGODlh">`, "", "takes only"},
		"image, odd case":        {`<img src="DATA:image/png;base64,` + img + `">`, "", "takes only"},
		"image, space before":    {`<img src=" data:image/png;base64,` + img + `">`, "", "takes only"},
		"image, no base64":       {`<img src="data:image/png,abc">`, "", "takes only"},
		"image, another type":    {`<img src="data:image/png;charset=x;base64,` + img + `">`, "", "takes only"},
		"image, entity":          {`<img src="data&colon;image/png;base64,` + img + `">`, "", "without &…;"},
		"image, not one":         {`<img src="data:image/png;base64,` + base64.StdEncoding.EncodeToString([]byte("<script>x</script>")) + `">`, "", "says it is a png and is not"},
		"image, not that kind":   {`<img src="data:image/jpeg;base64,` + img + `">`, "", "says it is a jpeg and is not"},
		"image, webp that is no": {`<img src="data:image/webp;base64,` + img + `">`, "", "says it is a webp and is not"},
		"image, bad base64":      {`<img src="data:image/png;base64,****">`, "", "not valid base64"},
		"image of gigabytes":     {`<img src="data:image/png;base64,` + pngOf(t, maxImage+1, 1) + `">`, "", "a side is the most"},

		"css url":                 {"<p>a</p>", "p{}\np{background:url(x)}", "css line 2: url( is not allowed"},
		"css url, odd case":       {"<p>a</p>", "p{background:uRl(x)}", "uRl("},
		"css url in data":         {"<p>a</p>", "p{background:url(data:image/png;base64,AAAA)}", "url("},
		"css url, escape":         {"<p>a</p>", `p{background:\75\72\6c(x)}`, "backslash"},
		"css url, escaped letter": {"<p>a</p>", `p{background:u\rl(x)}`, "backslash"},
		"css url in a variable":   {"<p>a</p>", "p{--a:url(x)}", "url("},
		"css url after a comment": {"<p>a</p>", "p{background:/**/url(x)}", "url("},
		"css url after a text":    {"<p>a</p>", "p{content:'\\'';background:url(x)}", "backslash"},
		"css text never shut":     {"<p>a</p>", "p{content:'a\n;background:url(x)}", "no end on its line"},
		"css image-set":           {"<p>a</p>", `p{background:image-set("x" 1x)}`, "image-set("},
		"css -webkit-image-set":   {"<p>a</p>", `p{background:-webkit-image-set("x" 1x)}`, "image-set("},
		"css src":                 {"<p>a</p>", `p{background:src("x")}`, "src("},
		"css expression":          {"<p>a</p>", "p{width:expression(x)}", "expression("},
		"css attr":                {"<p>a</p>", "p{background:attr(x)}", "attr("},
		"css element":             {"<p>a</p>", "p{background:element(#a)}", "element("},
		"css import":              {"<p>a</p>", `@import "x";`, "@import is not allowed: a view loads nothing"},
		"css import, odd case":    {"<p>a</p>", `@ImPoRt "x";`, "@ImPoRt"},
		"css import, comment":     {"<p>a</p>", `@im/**/port "x";`, "@im is not allowed"},
		"css font-face":           {"<p>a</p>", `@font-face{font-family:x}`, "@font-face"},
		"css namespace":           {"<p>a</p>", `@namespace "x";`, "@namespace"},
		"css ends its tag":        {"<p>a</p>", "p{}</style><script>x</script>", "a < is not allowed"},
		"css ends it in a text":   {"<p>a</p>", "p{content:'</style>'}", "a < is not allowed"},
		"css ends it in comment":  {"<p>a</p>", "/* </style> */", "a < is not allowed"},
		"css html comment":        {"<p>a</p>", "<!-- p{} -->", "a < is not allowed"},
		"css closes too much":     {"<p>a</p>", "p{}}", "} closes nothing"},
		"css never closes":        {"<p>a</p>", "@media print{p{}", "{ is never closed"},
		"css crossed brackets":    {"<p>a</p>", "p{width:calc(1px}", "} closes nothing"},
		"css very deep":           {"<p>a</p>", "p{width:" + strings.Repeat("calc(", 100) + "}", "more than 16 deep"},
		"css nul":                 {"<p>a</p>", "p{background:u\x00rl(x)}", "U+0000"},

		"nul in a tag":          {"<scr\x00ipt>x</script>", "", "html line 1: the hidden character U+0000"},
		"form feed":             {"<p\fonclick='x'>a</p>", "", "U+000C"},
		"turned around":         {"<p>\u202Eabc</p>", "", "U+202E"},
		"not utf-8":             {"<p>\xff</p>", "", "UTF-8"},
		"lone bracket":          {"<p>1 < 2</p>", "", "write &lt; for it"},
		"bracket at the end":    {"<p>a</p><", "", "write &lt;"},
		"tag without an end":    {"<p>a</p><div class='a'", "", "<div has no end"},
		"closing tag, no end":   {"<p>a</p", "", "not a closing tag"},
		"closing with a value":  {"<p>a</p class='a'>", "", "not a closing tag"},
		"never closed":          {"<div>\n<p>a</p>", "", "html line 1: <div> is never closed"},
		"closed in wrong order": {"<div><b>a</div></b>", "", "</div> comes while <b> of line 1 is open"},
		"closed twice":          {"<p>a</p></p>", "", "closes a tag that is not open"},
		"div closes itself":     {"<div/><p>a</p>", "", "write <div></div>"},
		"block in p":            {"<p><div>a</div></p>", "", "<div> may not stand in <p>"},
		"block in span":         {"<div><span><b><p>a</p></b></span></div>", "", "<p> may not stand in <span>"},
		"li alone":              {"<li>a</li>", "", "<li> goes only directly into <ul> or <ol>"},
		"row in a table":        {"<table><tr><td>a</td></tr></table>", "", "<tr> goes only directly into <thead> or <tbody>"},
		"text in a table":       {"<table>a</table>", "", "stands directly in <table>"},
		"capitals":              {"<DIV>a</DIV>", "", "in small letters"},
		"class with a quote":    {`<p class="a;b">a</p>`, "", "class on <p> takes names"},
		"very deep":             {strings.Repeat("<div>", 5000) + "a", "", "65 tags deep"},
		"nothing":               {" \n ", "", "it is empty"},
		"nothing to see":        {"<div></div>", "", "nothing in it to see"},
		"too long":              {"<p>" + strings.Repeat("a", MaxHTML) + "</p>", "", "256 KB is the most"},
		"css too long":          {"<p>a</p>", strings.Repeat("a", MaxCSS+1), "64 KB is the most"},
	} {
		t.Run(name, func(t *testing.T) {
			err := Check(c.html, c.css)
			if err == nil {
				t.Fatal("it was allowed")
			}
			if !strings.Contains(err.Error(), c.says) {
				t.Errorf("it says %q, and not %q", err, c.says)
			}
			if len(err.Error()) > 3000 {
				t.Errorf("the refusal has %d letters", len(err.Error()))
			}
		})
	}
}

func TestCheckAllows(t *testing.T) {
	for name, c := range map[string]struct{ html, css string }{
		"words":     {"<main class=\"k-page\"><h1>Tea &amp; toast</h1><p>1 &lt; 2 &copy; “ü” 日本 👩‍🚀<br>b</p></main>", ""},
		"bare text": {"Good morning", ""},
		"a > alone": {"<p>2 > 1</p>", ""},
		"table": {`<table class="k-table"><caption>a</caption><colgroup><col span="2"></colgroup><thead><tr><th scope="col">a</th></tr></thead>
			<tbody><tr><td colspan="2">b</td></tr></tbody></table>`, ""},
		"lists":     {`<ol start="3" reversed><li>a<ul><li>b</li></ul></li></ol><dl><div><dt>a</dt><dd>b</dd></div></dl>`, ""},
		"details":   {`<details open><summary>a</summary><p>b</p></details>`, ""},
		"variables": {`<div style="--v:40;color:var(--k-c1);font-family:'Geist',serif">a</div>`, ""},
		"svg": {`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 10 10" role="img" aria-label="up &amp; away"><g transform="rotate(-90 5 5)">
			<path d="M0 0L1 1" fill="none" stroke="var(--k-c1)" stroke-dasharray="1 2"/><circle cx="1" cy="1" r="1"></circle></g><text x="1" y="1">a<tspan>b</tspan></text></svg>`, ""},
		"png": {`<img alt="a" width="2" height="2" src="data:image/png;base64,` + pngOf(t, 2, 2) + `">`, ""},
		"css": {"<p>a</p>", `/* url is a word here */
			@media (min-width:600px) and (prefers-reduced-motion:no-preference){.a:not(.b)::before{content:"url (a)";width:calc(100% - (2 * var(--k-space-4)))}}
			@keyframes in{from{opacity:0}to{opacity:1}}
			[data-mode=light] .a>b{background:linear-gradient(90deg,rgb(0 0 0/.5),#fff);transform:translateY(4px)}`},
	} {
		if err := Check(c.html, c.css); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	webp := make([]byte, 30)
	copy(webp, "RIFF\x16\x00\x00\x00WEBPVP8X\x0a\x00\x00\x00")
	webp[24], webp[27] = 99, 49
	if w, h := webpSize(webp); w != 100 || h != 50 {
		t.Errorf("the webp is %d by %d", w, h)
	}
	if err := Check(`<img src="data:image/webp;base64,`+base64.StdEncoding.EncodeToString(webp)+`">`, ""); err != nil {
		t.Error(err)
	}
	webp[26] = 1
	if err := Check(`<img src="data:image/webp;base64,`+base64.StdEncoding.EncodeToString(webp)+`">`, ""); err == nil {
		t.Error("a webp 65636 wide was allowed")
	}
}

// One answer says all that is wrong, so that one more try is enough.
func TestCheckSaysAllAtOnce(t *testing.T) {
	err := Check("<p id='a'>a</p>\n<a href='x'>b</a>\n<script>if (a<b) {}</script>\n<input>\n<p style='background:url(x)'>c</p>", "@import 'x';")
	if err == nil {
		t.Fatal("it was allowed")
	}
	for _, says := range []string{"line 1: id", "line 2: <a>", "line 3: <script>", "line 4: <input>", "line 5, style on <p>", "css line 1: @import"} {
		if !strings.Contains(err.Error(), says) {
			t.Errorf("%q is not in %q", says, err)
		}
	}
	if err := Check(strings.Repeat("<a>x</a>\n", 100), ""); err == nil || !strings.Contains(err.Error(), "There is more") {
		t.Errorf("a hundred faults: %v", err)
	}
}

// 256 KB of the worst has to be judged at once: a session waits for it, and the
// daemon has other work.
func TestCheckIsQuickOnHugePages(t *testing.T) {
	fill := func(s string) string { return strings.Repeat(s, MaxHTML/len(s)) }
	for name, page := range map[string]string{
		"one tag":         "<div " + strings.Repeat("a", MaxHTML-10),
		"attributes":      "<div " + strings.Repeat("title='' ", (MaxHTML-10)/9),
		"open tags":       fill("<div>"),
		"brackets":        fill("<"),
		"scripts":         fill("<script></script>"),
		"links on a line": fill("<a></a>"),
		"styles":          fill("<i style=''></i>\n"),
		"bad styles":      fill("<i style='\\'></i>\n"),
		"one long quote":  "<p title='" + strings.Repeat("a", MaxHTML-12) + "'",
		"entities":        fill("&#60;"),
	} {
		start := time.Now()
		_ = Check(page, strings.Repeat("url(", MaxCSS/4))
		if took := time.Since(start); took > 2*time.Second {
			t.Errorf("%s: it took %s", name, took)
		}
	}
}

// What the check allows is read again by a parser that works as a browser does.
// Whatever the page, the tree a browser makes of it may hold nothing that acts.
func FuzzWhatIsAllowedIsHarmless(f *testing.F) {
	for _, s := range []string{
		`<p title="a &quot; b" class='x'>a</p>`, `<svg><g><path d="M0 0"/></g></svg><p>b</p>`,
		`<table><tbody><tr><td><p>a</p></td></tr></tbody></table>`, `<p title='"><script>x</script>'>a</p>`,
		`<svg><text>a</text></svg><img alt="x">`, `<pre>a</pre><details open><summary>b</summary></details>`,
		`<!--><script>-->`, `<p title="&#34; onclick=&#34;x">a</p>`, `&lt;script&gt;x&lt;/script&gt;`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, page string) {
		if Check(page, "") != nil {
			return
		}
		doc, err := html.Parse(strings.NewReader("<!doctype html><html><head><style></style></head><body>" + page + "</body></html>"))
		if err != nil {
			t.Fatalf("a parser refuses %q: %v", page, err)
		}
		own := set("html head body style")
		for n := range doc.Descendants() {
			if n.Type == html.CommentNode {
				t.Errorf("%q holds a comment", page)
			}
			if n.Type != html.ElementNode {
				continue
			}
			if !blockTags[n.Data] && !inlineTags[n.Data] && !svgTags[n.Data] && !own[n.Data] {
				t.Errorf("%q holds <%s>", page, n.Data)
			}
			if svgTags[n.Data] && n.Namespace != "svg" || blockTags[n.Data] && n.Namespace != "" {
				t.Errorf("%q: <%s> is in the namespace %q", page, n.Data, n.Namespace)
			}
			for _, a := range n.Attr {
				v := strings.ToLower(a.Val)
				if strings.HasPrefix(a.Key, "on") || strings.Contains(a.Key, "href") || a.Key == "src" && !strings.HasPrefix(v, "data:image/") ||
					(a.Key == "style" || a.Key == "fill") && (strings.Contains(v, "url(") || strings.Contains(v, "\\")) {
					t.Errorf("%q holds %s=%q", page, a.Key, a.Val)
				}
			}
		}
	})
}
