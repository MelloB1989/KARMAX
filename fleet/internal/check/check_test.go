package check

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type repo struct {
	t   *testing.T
	dir string
}

func newRepo(t *testing.T) *repo {
	r := &repo{t, t.TempDir()}
	r.git("init", "-q", "-b", "main")
	r.write("app/cart.ts", "export const a = 1\n")
	r.write("app/cart.test.ts", "it('adds', () => {})\nit.skip('old one', () => {})\n")
	r.commit("base")
	r.git("checkout", "-q", "-b", "work")
	return r
}

func (r *repo) git(args ...string) string {
	r.t.Helper()
	c := exec.Command("git", append([]string{"-C", r.dir, "-c", "user.name=op", "-c", "user.email=op@example.com"}, args...)...)
	out, err := c.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v %s", args, err, out)
	}
	return string(out)
}

func (r *repo) write(name, body string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		r.t.Fatal(err)
	}
}

func (r *repo) commit(msg string) { r.git("add", "-A"); r.git("commit", "-q", "-m", msg) }

func (r *repo) tests() string {
	r.t.Helper()
	git := func(ctx context.Context, args ...string) (string, error) {
		out, err := exec.CommandContext(ctx, "git", append([]string{"-C", r.dir}, args...)...).Output()
		return string(out), err
	}
	files, err := Changed(context.Background(), git, "main", "work")
	if err != nil {
		r.t.Fatal(err)
	}
	bad, err := Tests(context.Background(), git, "main", "work", files)
	if err != nil {
		r.t.Fatal(err)
	}
	return strings.Join(bad, "\n")
}

func TestASourceChangeNeedsATestOrAReason(t *testing.T) {
	const red, green = "no test did", ""
	for name, c := range map[string]struct {
		do   func(r *repo)
		want string
	}{
		"source alone":       {func(r *repo) { r.write("app/cart.ts", "export const a = 2\n"); r.commit("x") }, red},
		"odd name":           {func(r *repo) { r.write("app/корзина \"1\".ts", "x\n"); r.commit("x") }, red},
		"with a test":        {func(r *repo) { r.write("app/cart.ts", "2\n"); r.write("app/new.spec.ts", "it('x')\n"); r.commit("x") }, green},
		"go":                 {func(r *repo) { r.write("a.go", "package a\n"); r.write("a_test.go", "package a\n"); r.commit("x") }, green},
		"with a reason":      {func(r *repo) { r.write("app/cart.ts", "2\n"); r.commit("x\n\nNo-Tests: only a log line moved") }, green},
		"an empty reason":    {func(r *repo) { r.write("app/cart.ts", "2\n"); r.commit("x\n\nNo-Tests: none") }, red},
		"only docs":          {func(r *repo) { r.write("README.md", "it.only\n"); r.commit("x") }, green},
		"only configuration": {func(r *repo) { r.write("vite.config.ts", "x\n"); r.commit("x") }, green},
		"a fixture is none":  {func(r *repo) { r.write("app/cart.ts", "2\n"); r.write("tests/fixtures/a.ts", "x\n"); r.commit("x") }, red},
		"a deleted test":     {func(r *repo) { r.write("app/cart.ts", "2\n"); r.git("rm", "-q", "app/cart.test.ts"); r.commit("x") }, red},
		"a moved test": {func(r *repo) {
			r.write("app/cart.ts", "2\n")
			r.git("mv", "app/cart.test.ts", "app/c.test.ts")
			r.commit("x")
		}, red},
		"the base moved on": {func(r *repo) {
			r.write("notes.md", "x\n")
			r.commit("x")
			r.git("checkout", "-q", "main")
			r.write("app/other.ts", "x\n")
			r.commit("elsewhere")
			r.git("checkout", "-q", "work")
		}, green},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			c.do(r)
			if got := r.tests(); (c.want == green) != (got == "") || !strings.Contains(got, c.want) {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}

func TestANewSkipOrOnlyIsRedWhateverTheReason(t *testing.T) {
	const old = "it('adds', () => {})\nit.skip('old one', () => {})\n"
	for name, c := range map[string]struct {
		file, body string
		red        bool
	}{
		"skip":            {"app/cart.test.ts", old + "it.skip('new', () => {})\n", true},
		"only":            {"app/cart.test.ts", "it.only('adds', () => {})\nit.skip('old one', () => {})\n", true},
		"describe.only":   {"e2e/a.spec.ts", "test.describe.only('x', () => {})\n", true},
		"xit":             {"app/new.test.js", "xit('x', () => {})\n", true},
		"an old one kept": {"app/cart.test.ts", old + "it('new', () => {})\n", false},
		"moved":           {"app/cart.test.ts", "  it.skip('old one', () => {})\nit('adds', () => {})\n", false},
		"index":           {"app/new.test.ts", "it['skip']('x', () => {})\n", true},
		"in a string":     {"app/new.test.ts", "it('says it.only( and it.skip(', () => {})\n", false},
		"a word":          {"app/new.test.ts", "it('can skip', () => list.skip(1))\n", false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRepo(t)
			r.write(c.file, c.body)
			r.commit("x\n\nNo-Tests: it is flaky today")
			if got := r.tests(); strings.Contains(got, "switched off") != c.red {
				t.Fatalf("got %q", got)
			}
		})
	}
	// Moved with its file, an old skip is not new.
	r := newRepo(t)
	r.git("mv", "app/cart.test.ts", "app/basket.test.ts")
	r.write("app/basket.test.ts", "it('adds', () => {})\nit.skip('old one', () => {})\nit('b', () => {})\n")
	r.commit("x")
	if got := r.tests(); got != "" {
		t.Fatalf("a renamed file's old skip: %q", got)
	}
}

func TestWhatIsASkipAndWhatOnlySaysSo(t *testing.T) {
	for in, want := range map[string]string{ // file: text -> off, may
		"a.test.ts: it['skip']('x', f)":                                    "off",
		"a.test.ts: test[ \"only\" ]('x', f)":                              "off",
		"a.test.ts: test\n  .skip('x', f)":                                 "off",
		"a.test.ts: it('never .skip or it.only(this)', f)":                 "",
		"a.test.ts: // it.only('x', f)":                                    "",
		"a.test.ts: /* it.only('x')\n it.skip('y') */ it('x', f)":          "",
		"a.test.ts: const s = `\n it.only('x')\n`":                         "",
		"a.test.ts: const r = /['\"`]/; it.only('x', f)":                   "off",
		"a.test.ts: const n = a / b; it.only('x', f) // c / d":             "off",
		"a.test.ts: const s = 'it\\'s'; it.only('x', f)":                   "off",
		"a.test.tsx: <p>Don't</p>\nit.only('x', f)":                        "off",
		"a.test.ts: `${a ? `b` : 'c'}`; it.skip('x', f)":                   "off",
		"a.test.ts: const m = { it: list.skip(1) }":                        "",
		"a_test.go: t.Skip(\"later\")":                                     "may",
		"a_test.go: if testing.Short() { t.SkipNow() }":                    "may",
		"a_test.go: s := `it.only('x') t.Skip()`":                          "",
		"a_test.go: s := \"t.Skip()\"; r := '\"'; tb.Skipf(\"x\")":         "may",
		"test_a.py: @pytest.mark.skip(reason='x')":                         "off",
		"test_a.py: @pytest.mark.skipif(sys.platform == 'x')":              "may",
		"test_a.py: pytest.skip('no db')":                                  "may",
		"test_a.py: # pytest.skip('no db')":                                "",
		"test_a.py: \"\"\"\n@pytest.mark.skip\n\"\"\"\nself.skipTest('x')": "may",
	} {
		name, text, _ := strings.Cut(in, ": ")
		off, may := skips(name, text)
		got := ""
		if len(off) > 0 {
			got = "off"
		}
		if len(may) > 0 {
			got += "may"
		}
		if got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

func TestATestThatMaySkipItselfNeedsAReason(t *testing.T) {
	const body = "package a\n\nfunc TestA(t *testing.T) {\n\tt.Skip(\"needs a database\")\n}\n"
	r := newRepo(t)
	r.write("a_test.go", body)
	r.commit("x")
	if got := r.tests(); !strings.Contains(got, "skip itself") {
		t.Fatalf("no reason: %q", got)
	}
	r.write("b_test.go", "package a\n")
	r.commit("y\n\nNo-Tests: it runs where there is a database")
	if got := r.tests(); got != "" {
		t.Fatalf("with a reason: %q", got)
	}
}

func TestBrowserResultsCountOnlyWhenATestPassedAndNoneFailed(t *testing.T) {
	for in, ok := range map[string]bool{
		`{"stats":{"expected":2,"unexpected":0,"flaky":0,"skipped":1},"errors":[]}`:  true,
		`{"stats":{"expected":2,"unexpected":1},"errors":[]}`:                        false,
		`{"stats":{"expected":0,"unexpected":0,"skipped":4},"errors":[]}`:            false,
		`{"stats":{"expected":1,"unexpected":0},"errors":[{"message":"no server"}]}`: false,
		`{}`:    false,
		`hello`: false,
	} {
		if err := Browser([]byte(in)); (err == nil) != ok {
			t.Errorf("%s: %v", in, err)
		}
	}
}

func TestAReportWithoutTestsCommitOrProofMissesThem(t *testing.T) {
	const job = "j-20261228-101112-abcdef"
	full := "branch: fleet/agent-01/cart @ 1a2b3c4, pushed\ndid: cart.go — adds\ntests: `go test ./...` → ok 12, " + job + "\nundone: none\nneeds: none\ndone\n"
	r := ReadReport(full)
	if r.Branch != "fleet/agent-01/cart" || r.SHA != "1a2b3c4" || len(r.Jobs) != 1 || r.Jobs[0] != job || len(r.Missing()) != 0 {
		t.Fatalf("%+v missing %v", r, r.Missing())
	}
	for name, c := range map[string]struct{ text, want string }{
		"no commit":     {strings.Replace(full, " @ 1a2b3c4", "", 1), "no commit"},
		"no tests":      {"branch: b @ 1a2b3c4\nproof: https://ci.example.com/1\ndone", "no tests"},
		"not run":       {"branch: b @ 1a2b3c4\ntests: not run: no time\nproof: x\ndone", "no tests"},
		"no proof":      {"branch: b @ 1a2b3c4\ntests: `make test` → ok\ndone", "no proof"},
		"only words":    {"All finished, it works.", "no commit"},
		"job elsewhere": {"branch: b @ 1a2b3c4\ntests: ok\nundone: " + job + "\ndone", "no proof"},
	} {
		if got := strings.Join(ReadReport(c.text).Missing(), "\n"); !strings.Contains(got, c.want) {
			t.Errorf("%s: %q", name, got)
		}
	}
	// Bold, bulleted and on the next line it is the same report.
	if r := ReadReport("**branch:** `b @ 1a2b3c4`\n- **tests:**\n  - `make` → ok, " + job + "\ndone"); len(r.Missing()) != 0 {
		t.Fatalf("%+v missing %v", r, r.Missing())
	}
}
