package link

import (
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/devpods/access"
)

const (
	token  = "ghp_madeUpForTests0123456789abcdefghijkl"
	secret = "made/up+secret/for0tests1234567890abcdef"
)

func maskOf(values ...string) *masks {
	m := newMasks()
	for _, v := range values {
		m.add([]byte(v))
	}
	return m
}

// forms are the ways to write a value that must all be masked.
func forms(v string) map[string]string {
	basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:" + v))
	wrapped := base64.StdEncoding.EncodeToString([]byte("some text before it, " + v + " and after it"))
	return map[string]string{
		"plain":              v,
		"url":                url.QueryEscape(v),
		"path":               url.PathEscape(v),
		"base64":             base64.StdEncoding.EncodeToString([]byte(v)),
		"base64url":          base64.RawURLEncoding.EncodeToString([]byte(v)),
		"basic":              basic,
		"base64 +1":          base64.StdEncoding.EncodeToString([]byte("a" + v + "b")),
		"base64 +2":          base64.StdEncoding.EncodeToString([]byte("ab" + v)),
		"base64, url":        url.QueryEscape(base64.StdEncoding.EncodeToString([]byte(v))),
		"base64 in lines":    wrapped[:40] + "\n" + wrapped[40:],
		"base64, JSON's \\n": wrapped[:50] + `\n` + wrapped[50:],
		"hex":                hex.EncodeToString([]byte(v)),
		"HEX in lines":       strings.ToUpper(hex.EncodeToString([]byte(v)))[:60] + "\n" + strings.ToUpper(hex.EncodeToString([]byte(v)))[60:],
		"slashes escaped":    strings.ReplaceAll(v, "/", `\/`),
	}
}

// leaks says that 12 characters of a form are still there: the few at the ends
// of a base64 text that also depend on its neighbours may be.
func leaks(out, form string) bool {
	core := form[len(form)/2-6 : len(form)/2+6]
	return strings.Contains(out, core)
}

func TestMaskEveryForm(t *testing.T) {
	for _, v := range []string{token, secret, strings.Repeat("madeUp+Session/", 60) + "=="} {
		m := maskOf(token, secret, v)
		for name, form := range forms(v) {
			out, _, found := m.apply("before "+form+" after", true)
			if found == 0 || leaks(out, form) || !strings.HasPrefix(out, "before ") || !strings.HasSuffix(out, " after") {
				t.Errorf("%s: %.200s", name, out)
			}
		}
	}
}

func TestMaskLeavesTheRest(t *testing.T) {
	m := maskOf(token, secret)
	for _, text := range []string{"", "ghp_", "an ordinary text\nwith lines \\n and made/up paths", strings.Repeat("g", 100), "é ghp é"} {
		if out, _, found := m.apply(text, true); out != text || found != 0 {
			t.Errorf("%q became %q", text, out)
		}
	}
	if out, _, _ := m.apply("user="+token+"&next=1, "+secret+",x "+token+token, true); out != "user=[masked]&next=1, [masked],x [masked][masked]" {
		t.Error(out)
	}
	if out, _, _ := m.apply("cut: "+token[:20]+"... and "+token[:30], true); strings.Contains(out, token[:8]) || !strings.HasPrefix(out, "cut: [masked]") {
		t.Error(out)
	}
}

func TestTooShortToMask(t *testing.T) {
	m := newMasks()
	for n := range least {
		if m.add([]byte(token[:n])) {
			t.Error("taken with", n)
		}
	}
	s := newServer(t.TempDir(), "x")
	s.mu.Lock()
	f := &flight{done: make(chan struct{})}
	s.keep(key{"a", "github", ""}, f, access.Reply{Values: access.Values{"token": access.Secret("short")}, Until: time.Now().Add(time.Minute)})
	if f.refuse == "" || len(s.held) != 0 {
		t.Fatal("a value that cannot be masked was kept")
	}
	s.absent.Stop()
	s.mu.Unlock()
	if err := s.setLogin([]byte(`{"token":"short","accessToken":"made-up-login-0123456789"}`)); err != nil {
		t.Fatal("a short field beside the token is no reason to refuse:", err)
	}
}

func TestMaskOverPieces(t *testing.T) {
	m := maskOf(token, secret)
	for name, form := range forms(secret) {
		text := "say " + form + " now " + form
		for cut := range len(text) + 1 {
			s := &stream{m: m}
			out := s.next(text[:cut], false) + s.next(text[cut:], false) + s.next("", true)
			if whole, _, _ := m.apply(text, true); out != whole || leaks(out, form) {
				t.Fatalf("%s cut at %d: %s", name, cut, out)
			}
		}
	}
	for range 2000 {
		text, s, out := "", &stream{m: m}, ""
		for range 5 {
			text += []string{token, secret, "text ", "ghp_", "\n", "made/", " "}[rand.IntN(7)]
		}
		for left := text; left != ""; {
			n := 1 + rand.IntN(min(len(left), 20))
			out += s.next(left[:n], false)
			left = left[n:]
		}
		out += s.next("", true)
		if whole, _, _ := m.apply(text, true); out != whole || strings.Contains(out, token) || strings.Contains(out, secret) {
			t.Fatalf("%q: %q, whole %q", text, out, whole)
		}
	}
}

func line(index int, kind, field, text string) string {
	b, _ := json.Marshal(text)
	return fmt.Sprintf(`{"type":"stream_event","session_id":"s","parent_tool_use_id":null,"event":{"type":"content_block_delta","index":%d,"delta":{"type":%q,%q:%s}}}`, index, kind, field, b)
}

func TestMaskStreamJSON(t *testing.T) {
	m := maskOf(token, secret)
	stop := `{"type":"stream_event","session_id":"s","parent_tool_use_id":null,"event":{"type":"content_block_stop","index":0}}`
	in := strings.Join([]string{
		line(0, "text_delta", "text", "the token is "+token[:3]),
		line(1, "input_json_delta", "partial_json", `{"command":"echo `+secret[:20]),
		`{"type":"system","subtype":"status","n":12345678901234567890}`,
		line(0, "text_delta", "text", token[3:25]),
		line(1, "input_json_delta", "partial_json", secret[20:]+`"}`),
		line(0, "text_delta", "text", token[25:]),
		line(0, "text_delta", "text", " <ok> g"),
		stop,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"the token is ` + token + `"}]}}`,
		`not JSON ` + token,
		line(2, "thinking_delta", "thinking", "at the end "+secret[:12]),
	}, "\n")
	var out strings.Builder
	found, err := m.filterJSON(&out, strings.NewReader(in))
	if err != nil || found < 4 {
		t.Fatal(found, err)
	}
	texts := map[string]string{}
	for _, l := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if key, field, text, msg := delta([]byte(l)); msg != nil {
			texts[key+field] += text
		} else if !strings.HasPrefix(l, "not JSON") && !json.Valid([]byte(l)) {
			t.Errorf("not JSON any more: %s", l)
		}
	}
	for key, want := range map[string]string{
		"s <nil> 0text":         "the token is [masked] <ok> g",
		"s <nil> 1partial_json": `{"command":"echo [masked]"}`,
		"s <nil> 2thinking":     "at the end [masked]",
	} {
		if texts[key] != want {
			t.Errorf("%s: %q, want %q", key, texts[key], want)
		}
	}
	if !strings.Contains(out.String(), "12345678901234567890") || strings.Contains(out.String(), token[3:25]) || strings.Contains(out.String(), secret[20:]) {
		t.Error(out.String())
	}
	if last := strings.LastIndex(out.String(), " <ok> "); last > strings.Index(out.String(), "content_block_stop") {
		t.Error("text after its block's end")
	}
}

func BenchmarkMask(b *testing.B) {
	m := maskOf(token, secret, strings.Repeat("madeUpSession", 60))
	text := strings.Repeat("an ordinary line of a transcript, with made/up paths and ghosts\n", 1<<14)
	b.SetBytes(int64(len(text)))
	for b.Loop() {
		m.apply(text, true)
	}
}
