package views

import (
	"strings"
	"testing"
	"time"
)

func TestExprMatch(t *testing.T) {
	row := Row{
		"state":      "parked",
		"blocked_on": "",
		"age":        float64(3600),
		"pct":        "42.5",
		"done":       false,
		"tags":       []any{"ui", "fleet"},
		"meta":       map[string]any{"owner": "agent-01", "n": float64(2)},
		"title":      "Fix the TUI bar",
		"dur":        90 * time.Second,
		"ver":        "v1.20",
		"quote":      `a"b'c\`,
	}
	for _, tc := range []struct {
		src  string
		want bool
	}{
		{`state == "parked"`, true},
		{`state == 'parked'`, true},
		{`state != "parked"`, false},
		{`blocked_on != ""`, false},
		{`missing == ""`, true},
		{`missing == null`, true},
		{`missing != ""`, false},
		{`blocked_on == null`, true},
		{`blocked_on != null`, false},
		{`state == null`, false},
		{`state != null`, true},
		{`missing <= ""`, false},
		{`missing >= 0`, false},
		{`blocked_on < "a"`, false},
		{`pct < 50`, true},
		{`nopct < 50`, false},
		{`nopct > 50`, false},
		{`"9%" > 80`, false},
		{`"9%" < 80`, false},
		{`state > 1`, false},
		{`ver matches "^v\d+\.\d+$"`, true},
		{`ver matches "^v\d+\.\d+\.x$"`, false},
		{`ver == "v1\.20"`, false},
		{`quote == "a\"b'c\\"`, true},
		{`quote == 'a"b\'c\\'`, true},
		{`state == "parked" || blocked_on != ""`, true},
		{`state == "working" || blocked_on != ""`, false},
		{`age > 60 && age <= 3600`, true},
		{`age >= 3601`, false},
		{`age < 1e4`, true},
		{`pct > 40`, true},
		{`pct == 42.5`, true},
		{`-1 < age`, true},
		{`!done`, true},
		{`done == false`, true},
		{`done == "false"`, false},
		{`!(state == "parked")`, false},
		{`!!done`, false},
		{`state in ["queued", "parked"]`, true},
		{`state in []`, false},
		{`state in ["queued", "working",]`, false},
		{`"ui" in tags`, true},
		{`tags contains "fleet"`, true},
		{`tags contains "go"`, false},
		{`title contains "TUI"`, true},
		{`title matches "^Fix .* bar$"`, true},
		{`title matches "(?i)fix the tui"`, true},
		{`missing matches ".*"`, false},
		{`meta.owner == "agent-01"`, true},
		{`meta.n > 1`, true},
		{`meta contains "owner"`, true},
		{`meta.none.deeper == null`, true},
		{`dur > 60`, true},
		{`state`, true},
		{`blocked_on`, false},
		{`tags`, true},
		{`true`, true},
		{`(state == "parked") && (age > 1 || false)`, true},
		{`state == "parked" && age > 1 || false && true`, true},
		{`false && true || true`, true},
		{`state < "q"`, true},
		{`missing < 0`, false},
		{"title contains \"the\\\"\"", false},
	} {
		e, err := Compile(tc.src)
		if err != nil {
			t.Errorf("%s: %v", tc.src, err)
			continue
		}
		if got := e.Match(row); got != tc.want {
			t.Errorf("%s = %v, want %v", tc.src, got, tc.want)
		}
	}
}

func TestExprErrors(t *testing.T) {
	deep := strings.Repeat("(", 40) + "a" + strings.Repeat(")", 40)
	for _, tc := range []struct{ src, want string }{
		{``, "unexpected end of expression"},
		{`a ==`, "at 5: unexpected end"},
		{`a == "x`, "unclosed string"},
		{`a = 1`, `unexpected "="`},
		{`a && && b`, `unexpected "&&"`},
		{`(a`, "expected )"},
		{`a b`, `unexpected "b"`},
		{`a matches b`, "matches takes a quoted regular expression"},
		{`a matches "("`, "bad regular expression"},
		{`in [1]`, `"in" needs a value`},
		{`a in [1 2]`, "expected , or ]"},
		{`1.2.3 > a`, "bad number"},
		{`len(a) > 1`, `unexpected "("`},
		{`a @ b`, `unexpected "@"`},
		{deep, "nested deeper than"},
		{strings.Repeat("!", 100) + "a", "nested deeper than"},
		{strings.Repeat("a", MaxExprLen+1), "longer than"},
	} {
		_, err := Compile(tc.src)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: err %v, want %q", tc.src, err, tc.want)
		}
	}
}

func TestExprNilMatchesAll(t *testing.T) {
	var e *Expr
	if !e.Match(Row{}) {
		t.Error("a nil expression must match")
	}
}

func FuzzCompile(f *testing.F) {
	for _, s := range []string{
		`state == "parked" || blocked_on != ""`,
		`a in [1, "b", true, null]`,
		`!(x > 1) && y matches "^a+$"`,
		`tags contains "x"`,
		`((((a))))`,
		`-1.5e3 <= n`,
		`"\"" == 'x'`,
	} {
		f.Add(s)
	}
	row := Row{"a": "b", "n": float64(1), "tags": []any{"x"}, "m": map[string]any{"k": "v"}, "y": nil}
	f.Fuzz(func(t *testing.T, src string) {
		e, err := Compile(src)
		if err != nil {
			return
		}
		e.Match(row)
		e.Match(Row{})
		if e.String() != src {
			t.Fatalf("String() = %q", e.String())
		}
	})
}
