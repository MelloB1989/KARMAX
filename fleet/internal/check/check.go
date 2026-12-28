// Package check holds the checks on finished work that are code, not advice: tests came with a source change, a
// browser really ran, a report says what was done. fleetd runs them on a report and at the merge gate, and
// cmd/fleet-check runs the first in any repository's CI.
package check

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

// Git runs git in the repository checked and returns its output.
type Git func(ctx context.Context, args ...string) (string, error)

// File is one path a change touches; Old is where a rename came from.
type File struct {
	Path, Old string
	// Status is git's letter: A, M, D, R, C, T. Same says a rename or copy left the content alone.
	Status byte
	Same   bool
}

// Changed lists what from...to changes: from their merge base, so what landed on the base meanwhile is not counted.
func Changed(ctx context.Context, git Git, from, to string) ([]File, error) {
	out, err := git(ctx, "diff", "--name-status", "-z", "-M", "--no-ext-diff", "--end-of-options", from+"..."+to)
	if err != nil {
		return nil, err
	}
	f := strings.Split(strings.TrimSuffix(out, "\x00"), "\x00")
	var files []File
	for i := 0; i+1 < len(f); i += 2 {
		if f[i] == "" {
			return nil, fmt.Errorf("git diff --name-status: no status before %q", f[i+1])
		}
		c := File{Status: f[i][0], Path: f[i+1]}
		if c.Status == 'R' || c.Status == 'C' {
			if i+2 >= len(f) {
				return nil, fmt.Errorf("git diff --name-status: %s has no new path", f[i+1])
			}
			c.Old, c.Path, c.Same = f[i+1], f[i+2], f[i][1:] == "100"
			i++
		}
		files = append(files, c)
	}
	return files, nil
}

// Paths is every path the files name, a rename's old one too.
func Paths(files []File) []string {
	var out []string
	for _, f := range files {
		out = append(out, f.Path)
		if f.Old != "" {
			out = append(out, f.Old)
		}
	}
	return out
}

var (
	testName  = regexp.MustCompile(`(?i)([._-](test|tests|spec|e2e)\.[a-z]+$)|(^test_[^/]*\.py$)|([a-z0-9](Test|Tests|Spec)\.(java|kt|cs|swift|scala|php)$)`)
	testDirs  = []string{"test", "tests", "__tests__", "spec", "e2e"}
	dataDirs  = []string{"testdata", "fixtures", "__fixtures__", "__snapshots__", "__mocks__"}
	otherDirs = []string{"vendor", "node_modules", "dist", "generated", "__generated__"}
	sourceExt = []string{".go", ".js", ".jsx", ".ts", ".tsx", ".mjs", ".cjs", ".mts", ".cts", ".vue", ".svelte", ".py", ".rb", ".rs", ".java", ".kt",
		".cs", ".php", ".swift", ".scala", ".ex", ".exs", ".c", ".cc", ".cpp", ".h", ".hpp", ".dart"}
	notSource = regexp.MustCompile(`(?i)(\.d\.ts$)|(\.pb\.go$)|(\.config\.[a-z]+$)|(\.stories\.[a-z]+$)|(\.min\.js$)|([._-](gen|generated)\.[a-z]+$)`)
)

func inDir(p string, dirs []string) bool {
	return slices.ContainsFunc(strings.Split(path.Dir(p), "/"), func(d string) bool { return slices.Contains(dirs, strings.ToLower(d)) })
}

func isCode(p string) bool {
	return slices.Contains(sourceExt, strings.ToLower(path.Ext(p))) && !inDir(p, dataDirs) && !inDir(p, otherDirs)
}

// IsTest says a path is a test: code named or placed like one. Fixtures and snapshots are not.
func IsTest(p string) bool {
	return isCode(p) && (testName.MatchString(path.Base(p)) || inDir(p, testDirs))
}

// IsSource says a path is code that a test should cover: not a test, a build's configuration or generated.
func IsSource(p string) bool { return isCode(p) && !IsTest(p) && !notSource.MatchString(p) }

// ReasonTrailer is the commit trailer that says why a source change has no test.
const ReasonTrailer = "No-Tests"

// skipped is a test switched off, or one that switches the others off.
var skipped = regexp.MustCompile(`\b(it|test|describe|context|suite|specify)(\.[A-Za-z]+)*\.(skip|only)\b|\b(xit|xtest|xdescribe|fit|fdescribe)\s*\(`)

// Tests is what is wrong with the tests of from...to, nil when nothing is: source changed and no test did, with no
// No-Tests trailer giving a reason; or a test file gained a .skip or .only, for which no reason counts.
func Tests(ctx context.Context, git Git, from, to string, files []File) ([]string, error) {
	var bad, source, tests, specs []string
	for _, f := range files {
		switch {
		case f.Status == 'D' || f.Same:
		case IsTest(f.Path):
			tests = append(tests, f.Path)
			for _, p := range Paths([]File{f}) {
				specs = append(specs, ":(top,literal)"+p)
			}
		case IsSource(f.Path):
			source = append(source, f.Path)
		}
	}
	if len(source) > 0 && len(tests) == 0 {
		why, err := reason(ctx, git, from, to)
		if err != nil {
			return nil, err
		}
		if why == "" {
			bad = append(bad, fmt.Sprintf("source changed (%s) and no test did: add a test that fails without the change, or say why there is none in a commit trailer \"%s: <reason>\"",
				some(source), ReasonTrailer))
		}
	}
	if len(tests) > 0 {
		// --text: a .gitattributes of the change's own could call its tests binary, and the patch would not show them.
		out, err := git(ctx, append([]string{"diff", "--text", "-U0", "-M", "--no-color", "--no-ext-diff", "--no-textconv", "--end-of-options", from + "..." + to, "--"}, specs...)...)
		if err != nil {
			return nil, err
		}
		for _, l := range newSkips(out) {
			bad = append(bad, "a test was switched off or singled out (.skip/.only): "+l)
		}
	}
	return bad, nil
}

// reason is the No-Tests trailer of a commit of from..to: at least two words.
func reason(ctx context.Context, git Git, from, to string) (string, error) {
	out, err := git(ctx, "log", "--format=%(trailers:key="+ReasonTrailer+",valueonly,unfold)", "--end-of-options", from+".."+to)
	if err != nil {
		return "", err
	}
	for l := range strings.Lines(out) {
		if len(strings.Fields(l)) >= 2 {
			return strings.TrimSpace(l), nil
		}
	}
	return "", nil
}

// newSkips is the added lines of a -U0 patch that switch tests off, but not those only moved.
func newSkips(patch string) []string {
	var added []string
	removed := map[string]int{}
	hunk := false
	for l := range strings.Lines(patch) {
		l = strings.TrimRight(l, "\r\n")
		switch {
		case strings.HasPrefix(l, "diff --git "):
			hunk = false
		case strings.HasPrefix(l, "@@ "):
			hunk = true
		case !hunk || l == "":
		case l[0] == '-' && skipped.MatchString(l):
			removed[strings.TrimSpace(l[1:])]++
		case l[0] == '+' && skipped.MatchString(l):
			added = append(added, strings.TrimSpace(l[1:]))
		}
	}
	return slices.DeleteFunc(added, func(l string) bool {
		if removed[l] > 0 {
			removed[l]--
			return true
		}
		return strings.HasPrefix(l, "//") || strings.HasPrefix(l, "*")
	})
}

func some(ps []string) string {
	if len(ps) > 3 {
		return fmt.Sprintf("%s and %d more", strings.Join(ps[:3], ", "), len(ps)-3)
	}
	return strings.Join(ps, ", ")
}

// BrowserFile is the artifact a browser run leaves: what Playwright's json reporter writes.
const BrowserFile = "browser-results.json"

// Browser is why a browser run's results do not count, nil when at least one test passed and none failed.
func Browser(data []byte) error {
	var r struct {
		Stats *struct{ Expected, Unexpected, Flaky, Skipped int } `json:"stats"`
		// Errors are what stopped the run outside any test.
		Errors []json.RawMessage `json:"errors"`
	}
	if err := json.Unmarshal(data, &r); err != nil {
		return fmt.Errorf("not Playwright's json report: %v", err)
	}
	switch {
	case r.Stats == nil:
		return fmt.Errorf("not Playwright's json report: it has no stats")
	case r.Stats.Unexpected > 0:
		return fmt.Errorf("%d browser tests failed", r.Stats.Unexpected)
	case len(r.Errors) > 0:
		return fmt.Errorf("the browser run had %d errors outside its tests", len(r.Errors))
	case r.Stats.Expected == 0:
		return fmt.Errorf("no browser test passed (%d flaky, %d skipped)", r.Stats.Flaky, r.Stats.Skipped)
	}
	return nil
}
