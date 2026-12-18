package runtime

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karma/ai/jev"
	"github.com/MelloB1989/karmax/internal/agent"
	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/memory"
	"go.uber.org/zap"
)

// rulesFolder is where standing rules live in GitLoom.
const rulesFolder = "rules"

// guidanceThreshold is how sure Jev must be that a rule or skill applies.
const guidanceThreshold = 0.5

// withPromptFile reads a persona file and puts it ahead of the inline prompt.
// A missing file keeps the inline prompt alone.
func withPromptFile(path, inline string) string {
	if strings.TrimSpace(path) == "" {
		return inline
	}
	b, err := os.ReadFile(expandHome(path))
	if err != nil || len(strings.TrimSpace(string(b))) == 0 {
		return inline
	}
	if strings.TrimSpace(inline) == "" {
		return string(b)
	}
	return string(b) + "\n\n" + inline
}

type skillInfo struct{ name, desc string }

// harnessSkills reads each configured skill's name and description from its
// SKILL.md front matter.
func harnessSkills(dirs []string) []skillInfo {
	var out []skillInfo
	for _, d := range dirs {
		f, err := os.Open(filepath.Join(d, "SKILL.md"))
		if err != nil {
			continue
		}
		si := skillInfo{name: filepath.Base(d)}
		sc := bufio.NewScanner(f)
		for i := 0; sc.Scan() && i < 30; i++ {
			line := sc.Text()
			if v, ok := strings.CutPrefix(line, "description:"); ok {
				si.desc = strings.Trim(strings.TrimSpace(v), `"'`)
			}
			if v, ok := strings.CutPrefix(line, "name:"); ok {
				si.name = strings.TrimSpace(v)
			}
		}
		f.Close()
		out = append(out, si)
	}
	return out
}

// rulesCache keeps the rules folder for a minute: rules change by the hour,
// turns come by the second.
type rulesCache struct {
	mu   sync.Mutex
	at   time.Time
	docs []memory.Doc
}

func (c *rulesCache) get(ctx context.Context, m *memory.Manager) []memory.Doc {
	c.mu.Lock()
	defer c.mu.Unlock()
	if time.Since(c.at) < time.Minute {
		return c.docs
	}
	docs, err := m.Folder(ctx, rulesFolder, 60)
	if err == nil {
		c.docs, c.at = docs, time.Now()
	}
	return c.docs
}

// guidanceFor builds the agent's per-turn picker: Jev reads the turn and
// decides which of GitLoom's standing rules and which skills it needs; the
// chosen rules go into the turn in full and the chosen skills are named for
// the session to load. When Jev is unavailable every rule and skill is sent,
// so a rule is never lost to a screening outage.
func (rt *KarmaxRuntime) guidanceFor(a *agent.Agent) func(ctx context.Context, evt bus.Event, text string) string {
	cache := &rulesCache{}
	skills := harnessSkills(harnessSkillDirs(rt.cfg.Harness.Skills))
	return func(ctx context.Context, evt bus.Event, text string) string {
		m := a.MemoryManager()
		var rules []memory.Doc
		if m != nil {
			rules = cache.get(ctx, m)
		}
		if len(rules) == 0 && len(skills) == 0 {
			return ""
		}
		pickRule := make([]bool, len(rules))
		pickSkill := make([]bool, len(skills))
		for i := range pickRule {
			pickRule[i] = true
		}
		for i := range pickSkill {
			pickSkill[i] = true
		}
		how := "all (Jev unavailable)"
		if rt.reflex != nil && rt.reflex.Available() {
			qs := jev.Questions{}
			for i, r := range rules {
				qs[fmt.Sprintf("r%d", i)] = jev.Noul(map[string]any{
					"question": "Could this standing rule affect how the assistant should handle this turn? Lean towards yes when unsure.",
					"rule":     truncate(r.Content, 800),
				})
			}
			for i, s := range skills {
				qs[fmt.Sprintf("s%d", i)] = jev.Noul(map[string]any{
					"question": "Would this skill help the assistant handle this turn? Lean towards yes when unsure.",
					"skill":    s.name + ": " + s.desc,
				})
			}
			state := map[string]any{"event_kind": string(evt.Kind), "turn": truncate(text, 3000)}
			if res, err := rt.reflex.Ask(ctx, state, qs); err == nil && res != nil {
				how = "jev"
				for i := range rules {
					pickRule[i] = probOf(res, fmt.Sprintf("r%d", i)) >= guidanceThreshold
				}
				for i := range skills {
					pickSkill[i] = probOf(res, fmt.Sprintf("s%d", i)) >= guidanceThreshold
				}
			} else if err != nil {
				rt.log.Debug("guidance: jev failed, sending all rules", zap.Error(err))
			}
		}
		var b strings.Builder
		var chosen []string
		for i, r := range rules {
			if !pickRule[i] {
				continue
			}
			if b.Len() == 0 {
				b.WriteString("## Standing rules for this turn (from GitLoom rules/; these override older habits)\n\n")
			}
			chosen = append(chosen, r.Path)
			fmt.Fprintf(&b, "### %s\n%s\n\n", r.Path, r.Content)
		}
		var sk []string
		for i, s := range skills {
			if pickSkill[i] {
				sk = append(sk, s.name)
			}
		}
		sort.Strings(sk)
		if len(sk) > 0 {
			b.WriteString("## Skills to load for this turn\nLoad these with the Skill tool before acting: " + strings.Join(sk, ", ") + ".\n\n")
		}
		rt.log.Info("guidance picked", zap.String("how", how), zap.Strings("rules", chosen), zap.Strings("skills", sk), zap.Int("of_rules", len(rules)))
		return b.String()
	}
}

func probOf(res *jev.Result, id string) float64 {
	p, err := res.Noul(id)
	if err != nil {
		return 1 // unanswered: keep it
	}
	return p
}
