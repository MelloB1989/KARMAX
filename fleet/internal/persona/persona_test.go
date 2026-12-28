package persona

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const text = `# Robin

Hello.

## Voice

Short and warm.

` + "```" + `
# Private is no heading here
` + "```" + `

### Humour

Dry.

## Private

The operator's keys are in the drawer.

## Values

Honest.
`

func TestWhatIsTold(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "persona.md")
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		sections []string
		has, not string
	}{
		{nil, "drawer", "\x00"},
		{[]string{"Voice", "values"}, "Dry.", "drawer"},
		{[]string{"## Voice"}, "warm", "Honest"},
		{[]string{"Humour"}, "Dry", "warm"},
	} {
		p := Persona{file, x.sections}
		got, err := p.Read()
		if err != nil || !strings.Contains(got, x.has) || strings.Contains(got, x.not) || !strings.Contains(got, "you keep every tool") {
			t.Errorf("%v: %q %v", x.sections, got, err)
		}
	}
	says, err := Persona{file, []string{"Voice"}}.Says()
	if err != nil || !strings.Contains(says, "not told: Robin, Private, Values") || strings.Contains(says, "drawer") {
		t.Errorf("%q %v", says, err)
	}
	if got, err := (Persona{}).Read(); got != "" || err != nil {
		t.Errorf("none: %q %v", got, err)
	}
}

func TestWhatIsNotRead(t *testing.T) {
	dir, out := t.TempDir(), filepath.Join(t.TempDir(), "secret")
	put := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	os.WriteFile(out, []byte("secret"), 0o600)
	link := filepath.Join(dir, "link.md")
	if err := os.Symlink(out, link); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]Persona{
		"a link": {link, nil}, "a folder": {dir, nil}, "none": {filepath.Join(dir, "none"), nil}, "relative": {"persona.md", nil},
		"a way out": {dir + "/../x", nil}, "too long": {put("long", strings.Repeat("x", Max+1)), nil}, "empty": {put("empty", " \n"), nil},
		"binary": {put("bin", "a\x00b"), nil}, "an escape": {put("esc", "a\x1b[2J"), nil}, "no such section": {put("a", text), []string{"Vocie"}},
		"twice": {put("b", "# A\nx\n# A\ny\n"), []string{"A"}}, "no sections": {put("c", text), []string{}}, "no file": {"", []string{"A"}},
	} {
		if got, err := p.Read(); got != "" || err == nil && name != "no file" {
			t.Errorf("%s: %q %v", name, got, err)
		}
	}
	if (Persona{"", []string{"A"}}).Check() == nil {
		t.Error("sections without a file pass")
	}
}
