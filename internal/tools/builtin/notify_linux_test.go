package builtin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestANotificationsWordsAreNoOptions(t *testing.T) {
	dir := t.TempDir()
	out := filepath.Join(dir, "out")
	script := "#!/bin/sh\necho \"$@\" > '" + out + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "notify-send"), []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	res, err := (&NotifyTool{}).Execute(t.Context(), map[string]any{"title": "-t", "body": "- one"})
	if err != nil || res.IsError {
		t.Fatal(res, err)
	}
	if got, _ := os.ReadFile(out); string(got) != "-u normal -- -t - one\n" {
		t.Errorf("notify-send got %q", got)
	}
}
