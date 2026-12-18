package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPersonaFileComesBeforeInlinePrompt(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "PERSONA.md")
	os.WriteFile(f, []byte("# Persona\nOperators: A, B"), 0o644)
	got := withPromptFile(f, "inline tools")
	if !strings.HasPrefix(got, "# Persona") || !strings.HasSuffix(got, "inline tools") {
		t.Fatalf("persona file not placed first: %q", got)
	}
	if withPromptFile(filepath.Join(dir, "missing.md"), "inline") != "inline" {
		t.Fatal("a missing persona file must keep the inline prompt")
	}
}

func TestSkillsReadFromFrontMatter(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "ada-persona")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: ada-persona\ndescription: Who Ada is\n---\nbody"), 0o644)
	got := harnessSkills([]string{dir, filepath.Join(dir, "nope")})
	if len(got) != 1 || got[0].name != "ada-persona" || got[0].desc != "Who Ada is" {
		t.Fatalf("skills = %+v", got)
	}
}
