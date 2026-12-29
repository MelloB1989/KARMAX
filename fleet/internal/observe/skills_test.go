package observe

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
)

func toolLine(id, name, input string) string {
	return fmt.Sprintf(`{"type":"assistant","timestamp":"2026-03-02T09:00:00.000Z","cwd":"/work/shop","message":{"role":"assistant","content":[{"type":"tool_use","id":%q,"name":%q,"input":%s}]}}`, id, name, input)
}

func TestSkillsReadsWhatWasOpened(t *testing.T) {
	t.Parallel()
	bash := func(cmd string) string {
		b, _ := json.Marshal(map[string]string{"command": cmd})
		return string(b)
	}
	const dir = "/home/op/.claude/skills"
	for _, c := range []struct{ tool, input, want string }{
		{"Skill", `{"skill":"go-test"}`, "go-test"},
		{"Skill", `{"skill":"/go-test","args":"x"}`, "go-test"},
		{"Skill", `{"skill":"tools:go-test"}`, "tools:go-test"},
		{"Skill", `{}`, ""},
		{"Read", `{"file_path":"` + dir + `/go-test/SKILL.md"}`, "go-test"},
		{"Read", `{"file_path":".claude/skills/go-test/SKILL.md"}`, "go-test"},
		{"Read", `{"file_path":"/home/op/.claude/plugins/cache/tools/1.0/skills/go-test/SKILL.md"}`, "go-test"},
		{"Read", `{"file_path":"/work/shop/internal/skills/go-test/SKILL.md"}`, ""}, // a source
		{"Read", `{"file_path":"` + dir + `/go-test/notes.md"}`, ""},
		{"Bash", bash("cat ~/.claude/skills/go-test/SKILL.md"), "go-test"},
		{"Bash", bash(`cat "$HOME/.claude/skills/go-test/SKILL.md" | head -40`), "go-test"},
		{"Bash", bash("cd ~/.claude/skills && cat go-test/SKILL.md; cat postgres/SKILL.md"), "go-test postgres"},
		{"Bash", bash("sed -n '1,20p;30,40p' " + dir + "/go-test/SKILL.md"), "go-test"},
		{"Bash", bash("ls " + dir + "/go-test/SKILL.md"), ""},
		{"Bash", bash("grep -l test " + dir + "/go-test/SKILL.md"), ""},
		{"Bash", bash("cat notes > " + dir + "/go-test/SKILL.md"), ""},
		{"Bash", bash("sed -i s/a/b/ " + dir + "/go-test/SKILL.md"), ""},
		{"Edit", `{"file_path":"` + dir + `/go-test/SKILL.md"}`, ""},
	} {
		uses, _, err := Skills(strings.NewReader(toolLine("c1", c.tool, c.input)))
		var got []string
		for _, u := range uses {
			got = append(got, u.Skill)
			if u.Call != "c1" || u.At.IsZero() {
				t.Errorf("%s %s: %+v", c.tool, c.input, u)
			}
		}
		if err != nil || strings.Join(got, " ") != c.want {
			t.Errorf("%s %s: %q, %v; want %q", c.tool, c.input, got, err, c.want)
		}
	}
}

func TestSkillsNamesTheCallsThatFailed(t *testing.T) {
	t.Parallel()
	_, failed, err := Skills(strings.NewReader(`half a li
{"type":"user","message":{"content":"a prompt"}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c1","is_error":true,"content":"no such skill"}]}}
{"type":"user","message":{"content":[{"type":"tool_result","tool_use_id":"c2","content":[{"type":"text","text":"fine"}]}]}}
`))
	if err != nil || !slices.Equal(failed, []string{"c1"}) {
		t.Fatalf("%q, %v", failed, err)
	}
}
