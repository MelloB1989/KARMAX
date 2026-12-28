package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestAGroupsFileHasOneConversationOnALine(t *testing.T) {
	file := filepath.Join(t.TempDir(), "groups")
	write := func(s string) {
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("conv:gchat:op@example.com/spaces/AAA\r\n\nconv:gchat:op@example.com/spaces/BBB")
	want := []string{"conv:gchat:op@example.com/spaces/AAA", "conv:gchat:op@example.com/spaces/BBB"}
	if got, err := readGroups(file); err != nil || !slices.Equal(got, want) {
		t.Errorf("%q, %v", got, err)
	}
	write("\n")
	if got, err := readGroups(file); err == nil {
		t.Errorf("an empty file gives %q", got)
	}
	if got, err := readGroups(file + "x"); err == nil {
		t.Errorf("no file gives %q", got)
	}
	if got, err := readGroups(""); err != nil || got != nil {
		t.Errorf("no flag gives %q, %v", got, err)
	}
}
