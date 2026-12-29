package observe

import (
	"bufio"
	"cmp"
	"encoding/json"
	"io"
	"path"
	"regexp"
	"strings"
	"time"
)

// SkillUse is one time a session opened a skill: the Skill tool, or the skill's SKILL.md read by hand.
type SkillUse struct {
	Call  string // the tool call's id
	Skill string
	At    time.Time
}

// skillFile is a skill's file where Claude Code looks for skills: the user's, a repository's or a plugin's. A SKILL.md
// elsewhere is a source somebody works on.
var skillFile = regexp.MustCompile(`(?:^|/)\.claude/(?:.*/)?skills/([A-Za-z0-9][A-Za-z0-9._-]*)/SKILL\.md$`)

// skillNamed is what a skill can be called, a plugin's (tools:go-test) and a folder's (apps/web:deploy) too. An agent writes
// its transcript, so anything else in the place of a name is no skill.
var skillNamed = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

const (
	maxCallID = 200      // bytes of a tool call's id
	maxLine   = 64 << 20 // of a transcript's line: a longer one is passed over
)

// quoted is what a shell does not take apart.
var quoted = regexp.MustCompile(`'[^']*'|"[^"]*"`)

// Skills reads from a transcript (.jsonl) which skills were opened. failed are the tool calls that ended in an error:
// what they were to open was not opened, also when the call is in a part of the transcript read before. A use without a
// valid time is left out: nobody can say whose it is.
func Skills(r io.Reader) (uses []SkillUse, failed []string, _ error) {
	br := bufio.NewReaderSize(r, 256<<10)
	var buf []byte
	for {
		text, err := nextLine(br, &buf)
		if err != nil && err != io.EOF {
			return nil, nil, err
		}
		if err == io.EOF && len(text) == 0 {
			return uses, failed, nil
		}
		var l line
		if json.Unmarshal(text, &l) != nil || l.Type != "assistant" && l.Type != "user" {
			continue
		}
		var blocks []struct {
			Type    string `json:"type"`
			ID      string `json:"id"`
			Name    string `json:"name"`
			Result  string `json:"tool_use_id"`
			IsError bool   `json:"is_error"`
			Input   struct {
				Skill   string `json:"skill"`
				File    string `json:"file_path"`
				Command string `json:"command"`
			} `json:"input"`
		}
		_ = json.Unmarshal(l.Message.Content, &blocks) // a block of another shape is none of these; the others are read
		at, badTime := time.Parse(time.RFC3339Nano, l.Timestamp)
		for _, b := range blocks {
			if b.Type == "tool_result" && b.IsError && b.Result != "" && len(b.Result) <= maxCallID {
				failed = append(failed, b.Result)
			}
			if b.Type != "tool_use" || badTime != nil || at.Unix() <= 0 || len(b.ID) > maxCallID {
				continue
			}
			var names []string
			switch b.Name {
			case "Skill":
				names = []string{strings.TrimPrefix(strings.TrimSpace(b.Input.Skill), "/")}
			case "Read":
				names = skillAt(l.Cwd, b.Input.File)
			case "Bash":
				names = skillsRead(l.Cwd, b.Input.Command)
			}
			for _, n := range names {
				if skillNamed.MatchString(n) {
					uses = append(uses, SkillUse{Call: cmp.Or(b.ID, l.Timestamp), Skill: n, At: at})
				}
			}
		}
	}
}

// nextLine is the next line, in buf when it is a long one; empty, without an error, when it is longer than maxLine.
func nextLine(br *bufio.Reader, buf *[]byte) ([]byte, error) {
	*buf = (*buf)[:0]
	for long := false; ; {
		part, err := br.ReadSlice('\n')
		if err != bufio.ErrBufferFull && len(*buf) == 0 && !long {
			return part, err
		}
		if long = long || len(*buf)+len(part) > maxLine; !long {
			*buf = append(*buf, part...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if long {
			return nil, err
		}
		return *buf, err
	}
}

func skillAt(dir, file string) []string {
	if !strings.HasPrefix(file, "/") && !strings.HasPrefix(file, "~") && !strings.HasPrefix(file, "$") {
		file = path.Join(dir, file)
	}
	if m := skillFile.FindStringSubmatch(file); m != nil {
		return []string{m[1]}
	}
	return nil
}

// skillsRead are the skills whose file a shell command prints. It knows plain commands and cd, not the whole shell: a
// command that only lists, copies or searches such a file does not open the skill.
func skillsRead(dir, command string) (names []string) {
	if !strings.Contains(command, "SKILL.md") {
		return nil
	}
	command = quoted.ReplaceAllStringFunc(command, func(q string) string {
		return strings.NewReplacer(";", "_", "|", "_", "&", "_", "(", "_", ")", "_").Replace(q)
	})
	for _, part := range strings.FieldsFunc(command, func(r rune) bool { return strings.ContainsRune(";|&\n()", r) }) {
		words := strings.Fields(strings.NewReplacer(`"`, "", `'`, "").Replace(part))
		if len(words) < 2 {
			continue
		}
		switch path.Base(words[0]) {
		case "cd":
			if to := words[1]; strings.HasPrefix(to, "/") || strings.HasPrefix(to, "~") || strings.HasPrefix(to, "$") {
				dir = to
			} else {
				dir = path.Join(dir, to)
			}
		case "cat", "head", "tail", "sed", "less", "more", "bat", "nl", "awk":
			for _, w := range words[1:] {
				if strings.HasPrefix(w, ">") || w == "-i" { // written, not read
					break
				}
				names = append(names, skillAt(dir, w)...)
			}
		}
	}
	return names
}
