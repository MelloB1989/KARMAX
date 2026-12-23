package config

import (
	"strings"
	"testing"
	"time"
)

func TestCloseGraceDefaultsTo30m(t *testing.T) {
	c, err := Parse([]byte(example))
	if err != nil || c.Projects.CloseGrace != 30*time.Minute {
		t.Fatal(err)
	}
	c, err = Parse([]byte(example + "projects: {close_grace: 2h}\n"))
	if err != nil || c.Projects.CloseGrace != 2*time.Hour {
		t.Fatal(err)
	}
	if _, err := Parse([]byte(example + "projects: {close_grace: -1m}\n")); err == nil || !strings.Contains(err.Error(), "close_grace") {
		t.Fatal(err)
	}
}

func TestAutoCloseAndAnExplicitZeroGrace(t *testing.T) {
	c, err := Parse([]byte(example))
	if err != nil || !c.Projects.AutoCloses() {
		t.Fatal(err)
	}
	c, err = Parse([]byte(example + "projects: {auto_close: false}\n"))
	if err != nil || c.Projects.AutoCloses() || c.Projects.CloseGrace != 30*time.Minute {
		t.Fatal(err)
	}
	if _, err := Parse([]byte(example + "projects: {close_grace: 0s}\n")); err == nil || !strings.Contains(err.Error(), "close_grace") {
		t.Fatalf("close_grace 0 was taken: %v", err)
	}
}
