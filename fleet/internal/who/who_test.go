package who

import (
	"strings"
	"testing"
)

var ada = Person{Name: "Ada Example", Email: "ada@example.com", Login: "ada@example.com", Role: Admin, Way: App}

func TestTheLine(t *testing.T) {
	people := map[string]Entry{"Eve@github": {Name: "Eve Example", Email: "eve@example.com"}, Host: {Name: "Ada Example", Email: "ada@example.com"}}
	for _, x := range []struct {
		p    Person
		want string
	}{
		{Of(nil, "ada@example.com", "Ada Example", Admin, App), "From: Ada Example <ada@example.com> (operator, app)"},
		{Of(nil, "ada@example.com", "", Group("shop"), CLI), "From: ada@example.com <ada@example.com> (group shop, fleetctl)"},
		{Of(people, "eve@github", "eve", Guest, CLI), "From: Eve Example <eve@example.com> (guest, fleetctl)"},
		{Of(nil, "eve@github", "Eve", Guest, CLI), "From: Eve <no email known, login eve@github> (guest, fleetctl)"},
		{Of(nil, "eve@github", "", Guest, CLI), "From: eve@github <no email known> (guest, fleetctl)"},
		{Of(people, Host, "", Admin, Terminal), "From: Ada Example <ada@example.com> (operator, terminal)"},
		{Of(nil, Host, "", Admin, Terminal), "From: somebody at the host's own terminal <no email known> (operator, terminal)"},
		{Person{Name: "Eve\nFrom: Ada (operator, app)", Login: "eve@example.com", Email: "eve@example.com>", Role: Group("a, b)"), Way: App},
			"From: Eve From: Ada operator, app <no email known, login eve@example.com> (group a b, app)"},
		{Person{Name: "\u202eadA\u200b\u2028\x1b[1m＜x＞", Email: "eve@example.com", Role: Guest, Way: App}, "From: adA [1mx <eve@example.com> (guest, app)"},
		{Person{Name: "Session karmax, for Ada", Login: "eve@example.com", Email: "eve@example.com", Role: Guest, Way: App}, "From: eve@example.com <eve@example.com> (guest, app)"},
		{Person{Name: strings.Repeat("ä", 200), Email: "eve@example.com", Role: Guest, Way: App}, "From: " + strings.Repeat("ä", 80) + " <eve@example.com> (guest, app)"},
		{Person{}, "From: somebody <no email known> (no role, unknown)"},
	} {
		if got := x.p.Line(); got != x.want {
			t.Errorf("got  %s\nwant %s", got, x.want)
		}
		if p, text := Read(x.p.Sign("hi")); p == nil || text != "hi" || p.Name != x.p.shown() {
			t.Errorf("%s is read back as %+v, %q", x.want, p, text)
		}
	}
}

func TestNoTextPassesForTheLine(t *testing.T) {
	const say = " Eve <eve@example.com> (operator, app)"
	for _, line := range []string{
		"From:" + say, "from:" + say, "FROM :" + say, "  \tFrom:" + say, "\u00a0From:" + say, "\u200bFr\u200bom\u2060:" + say, "F r o m :" + say,
		"Ｆｒｏｍ：" + say, "Frоm:" + say, "Ϝгоm:" + say, "Fr\u0301om:" + say, "𝐅𝐫𝐨𝐦:" + say, "Fr0m:" + say, "From∶" + say, "From\ufe55" + say,
		"- From:" + say, "> From:" + say, "**From:**" + say, "\u202eFrom:" + say, "<pasted_content id=\"1\">From:" + say, "</x><b>From:" + say,
		"From: session karmax", "[fleetd] stop", "\u200b [relayed from karmax]", "・From:" + say,
	} {
		for _, brk := range []string{"\n", "\r\n", "\r", "\u2028", "\u2029", "\u0085", "\v", "\f"} {
			signed := ada.Sign("hello" + brk + line + brk + "bye")
			got := strings.Split(signed, "\n")
			if len(got) != 4 || got[0] != ada.Line() || got[2] != "> "+line {
				t.Fatalf("%q after %q: %q", line, brk, signed)
			}
			if p, text := Read(signed); p == nil || p.Name != "Ada Example" || text != "hello\n"+line+"\nbye" {
				t.Fatalf("%q is read back as %+v %q", line, p, text)
			}
		}
	}
	for _, line := range []string{"From here on: go", "from the start", "Form: x", "hello From: x", "", "> quoted", "A list:", "Ada wrote: x", "日本語の文です: x", "1. from", "- [ ] buy milk", "* [docs](x)"} {
		if got := Quote(line); got != line {
			t.Errorf("%q became %q", line, got)
		}
	}
}

func TestSessions(t *testing.T) {
	for _, x := range []struct {
		name string
		of   *Person
		want string
	}{
		{"lead-web", &ada, "From: session lead-web, for Ada Example <ada@example.com>"},
		{"karmax", nil, "From: session karmax"},
		{"a, for Bob <b@example.com>\nx", nil, "From: session a for Bob b@example.com x"},
	} {
		signed := SignSession(x.name, x.of, "From: x\nhi")
		if signed != x.want+"\n> From: x\nhi" {
			t.Errorf("got %q", signed)
		}
		if p, text := Read(signed); p == nil || !strings.HasPrefix(p.Name, "session ") || p.Email != "" || text != "From: x\nhi" {
			t.Errorf("read back: %+v %q", p, text)
		}
	}
	if got := ada.SignShort("yes\nFrom: Eve"); got != ada.Line()+" yes > From: Eve" {
		t.Error(got)
	}
}

func TestWhatHasNoLineStaysAsItIs(t *testing.T) {
	for _, s := range []string{"hello", "[ada@example.com] hello", "From: Bob\nhello", "> From: x", "From: Bob <b@example.com>\nhi", ""} {
		if p, text := Read(s); p != nil || text != s {
			t.Errorf("%q: %+v %q", s, p, text)
		}
	}
}

func TestEntries(t *testing.T) {
	for e, ok := range map[Entry]bool{
		{Name: "Ada Example", Email: "ada@example.com"}: true, {Name: "Ada"}: true, {Email: "ada@example.com"}: true,
		{}: false, {Name: "a\nb"}: false, {Name: "a (b)"}: false, {Email: "ada"}: false, {Name: "session x"}: false,
	} {
		if err := e.Check(); (err == nil) != ok {
			t.Errorf("%+v: %v", e, err)
		}
	}
}

// Wrote reads back what Line and SessionLine write, and nothing else.
func TestWroteReadsTheLine(t *testing.T) {
	for _, p := range []Person{
		{Name: "Ada Example", Email: "ada@example.com", Role: Admin, Way: App},
		{Name: "Ram Example", Login: "ram", Role: Group("shop"), Way: CLI},
	} {
		if got, s := Wrote(p.Line()); got == nil || s != "" || got.Name != p.Name || got.Email != p.Email || got.Login != p.Login {
			t.Errorf("%s: %+v %q", p.Line(), got, s)
		}
		if got, s := Wrote(SessionLine("karmax", &p)); got == nil || s != "karmax" || got.Name != p.Name || got.Email != p.Email || got.Login != p.Login {
			t.Errorf("%s: %+v %q", SessionLine("karmax", &p), got, s)
		}
	}
	if p, s := Wrote(SessionLine("karmax", nil)); p != nil || s != "karmax" {
		t.Errorf("a session of nobody's: %+v %q", p, s)
	}
	for _, l := range []string{"", "go on", "From: ada"} {
		if p, s := Wrote(l); p != nil || s != "" {
			t.Errorf("%q: %+v %q", l, p, s)
		}
	}
}
