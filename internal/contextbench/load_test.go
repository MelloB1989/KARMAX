package contextbench

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const tinySet = `{
 "name": "tiny",
 "operator": "op",
 "people": [{"id": "op", "role": "operator", "chat": "chat-op"}, {"id": "ann", "role": "colleague", "chat": "chat-ann"}],
 "facts": [{"id": "f1", "text": "The office opens at nine"}],
 "cases": [{"id": "c1", "category": "org", "asker": "op", "question": "When does the office open?", "must_have": ["f1"]}]
}`

func writeSet(t *testing.T, dirMode, fileMode os.FileMode, body string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "set")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, SetFile)
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(p, fileMode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, dirMode); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLoadDirAcceptsPrivateFolder(t *testing.T) {
	s, err := LoadDir(writeSet(t, 0o700, 0o600, tinySet))
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Cases) != 1 || s.Cases[0].MustHave[0] != "f1" {
		t.Fatalf("loaded %+v", s)
	}
}

func TestLoadDirRefusesFolderOthersCanRead(t *testing.T) {
	for _, m := range []struct{ dir, file os.FileMode }{{0o755, 0o600}, {0o750, 0o600}, {0o700, 0o644}, {0o700, 0o640}} {
		_, err := LoadDir(writeSet(t, m.dir, m.file, tinySet))
		if err == nil || !strings.Contains(err.Error(), "others can read") {
			t.Errorf("dir %o file %o: err %v, want refusal", m.dir, m.file, err)
		}
	}
}

func TestValidateRejectsUnknownFactAndCategory(t *testing.T) {
	bad := []string{
		strings.Replace(tinySet, `"must_have": ["f1"]`, `"must_have": ["nope"]`, 1),
		strings.Replace(tinySet, `"category": "org"`, `"category": "gossip"`, 1),
		strings.Replace(tinySet, `"asker": "op"`, `"asker": "nobody"`, 1),
	}
	for i, b := range bad {
		if _, err := LoadDir(writeSet(t, 0o700, 0o600, b)); err == nil {
			t.Errorf("case %d: want a validation error", i)
		}
	}
}

func TestFakeOrgIsBigEnough(t *testing.T) {
	s, err := FakeOrg()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Cases) < 80 {
		t.Errorf("cases %d, want at least 80", len(s.Cases))
	}
	cats := map[string]int{}
	pairs := map[string]int{}
	for _, c := range s.Cases {
		cats[c.Category]++
		if c.Pair != "" {
			pairs[c.Pair]++
		}
	}
	for _, c := range Categories {
		if cats[c] == 0 {
			t.Errorf("category %s has no case", c)
		}
	}
	full := 0
	for _, n := range pairs {
		if n == 2 {
			full++
		}
	}
	if full < 40 {
		t.Errorf("allowed/forbidden pairs %d, want at least 40", full)
	}
}

func TestValidateRejectsANeedleInItsQuestion(t *testing.T) {
	b := strings.Replace(tinySet, `"When does the office open?"`, `"Does the office opens at nine?"`, 1)
	if _, err := LoadDir(writeSet(t, 0o700, 0o600, b)); err == nil || !strings.Contains(err.Error(), "question") {
		t.Fatalf("err %v, want a refusal of a needle the question holds", err)
	}
}
