package check

import (
	"regexp"
	"strings"
)

// Report is what a finished task's report says, read from the fleet's report format.
type Report struct {
	Branch, SHA string
	// Tests is its tests line and what follows it, up to the next field; NotRun says it admits none were run.
	Tests  string
	NotRun bool
	// Proof is its proof line: where the evidence is.
	Proof string
	// Jobs are the job ids its tests and proof lines name.
	Jobs []string
}

var (
	field    = regexp.MustCompile(`(?i)^(branch|did|tests|proof|undone|seen, not touched|needs|done)\b\s*(:|$)\s*(.*)$`)
	branchAt = regexp.MustCompile(`^(\S+?),?\s+@\s+([0-9a-fA-F]{7,64})\b`)
	notRun   = regexp.MustCompile(`(?i)^(not run\b|none\b|n/a\b|-?$)`)
	// JobID is a job's id, as fleetd makes it.
	JobID = regexp.MustCompile(`\bj-\d{8}-\d{6}-[0-9a-f]{6}\b`)
)

// ReadReport reads a report. A field it does not have is empty.
func ReadReport(text string) Report {
	got := map[string][]string{}
	cur := ""
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(strings.NewReplacer("*", "", "`", "").Replace(line))
		line = strings.TrimSpace(strings.TrimLeft(line, "->• "))
		if m := field.FindStringSubmatch(line); m != nil {
			cur, line = strings.ToLower(m[1]), m[3]
		}
		if cur != "" && line != "" {
			got[cur] = append(got[cur], line)
		}
	}
	first := func(k string) string {
		if len(got[k]) == 0 {
			return ""
		}
		return got[k][0]
	}
	r := Report{Tests: strings.Join(got["tests"], "\n"), Proof: strings.Join(got["proof"], "\n")}
	r.NotRun = r.Tests != "" && notRun.MatchString(strings.TrimLeft(first("tests"), "| "))
	if m := branchAt.FindStringSubmatch(first("branch")); m != nil {
		r.Branch, r.SHA = m[1], strings.ToLower(m[2])
	}
	r.Jobs = JobID.FindAllString(r.Tests+"\n"+r.Proof, -1)
	return r
}

// Missing is what a report of a finished change lacks: its commit, its tests, its proof.
func (r Report) Missing() []string {
	var out []string
	if r.Branch == "" {
		out = append(out, `no commit: a line "branch: <branch> @ <short sha>, pushed"`)
	}
	if r.Tests == "" || r.NotRun {
		out = append(out, "no tests: a line \"tests: `<command>` -> <result line>\" of a run on that commit")
	}
	if r.Proof == "" && len(r.Jobs) == 0 {
		out = append(out, `no proof: the job's id on the tests line, or a line "proof: <job id, artifact, or link to the result>"`)
	}
	return out
}
