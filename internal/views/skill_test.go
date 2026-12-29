package views

import (
	"regexp"
	"strings"
	"testing"
)

// The skill is all that most sessions know of the check, so what it lists has to
// be what the check allows.
func TestSkillListsWhatIsAllowed(t *testing.T) {
	skill := readFile(t, "../../packaging/fleet/library/karmax-views/SKILL.md")
	words := set(regexp.MustCompile(`[^A-Za-z0-9-]+`).ReplaceAllString(skill, " "))
	need := append([]string{}, Icons...)
	for _, tags := range []map[string]bool{blockTags, inlineTags, svgTags} {
		for tag := range tags {
			if !regexp.MustCompile(`^h[2-5]$`).MatchString(tag) {
				need = append(need, tag)
			}
		}
	}
	for name := range everywhere {
		need = append(need, name)
	}
	for _, more := range attrs {
		for name := range more {
			need = append(need, name)
		}
	}
	for _, w := range need {
		if !words[w] {
			t.Errorf("the skill does not name %q", w)
		}
	}
	// Its own snippets have to pass, and use what is there.
	for _, m := range regexp.MustCompile("`(<(?:div|ul|ol|dl|svg|span) class=\"k-[^`]*>)`").FindAllStringSubmatch(skill, -1) {
		html := m[1]
		if strings.HasSuffix(html, `<div class="k-card">`) || html == `<tr class="k-on">` {
			continue // an opening tag alone
		}
		if err := Check(html, ""); err != nil && !strings.Contains(err.Error(), "nothing in it to see") {
			t.Errorf("%s: %v", html, err)
		}
		for _, c := range regexp.MustCompile(`k-[a-z]+[a-z0-9-]*`).FindAllString(html, -1) {
			if !strings.Contains(Design, c) {
				t.Errorf("the skill uses %s, which is not in karmax.css", c)
			}
		}
	}
}
