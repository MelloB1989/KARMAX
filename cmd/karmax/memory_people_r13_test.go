package main

import (
	"bytes"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
)

// A command that writes does not take somebody of a similar name.
func TestR13AnAliasIsNotGivenByASimilarName(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KARMAX_DATA_DIR", dir)
	t.Setenv("KARMAX_DB_URL", filepath.Join(dir, "t.db"))
	old := cfgPath
	cfgPath = filepath.Join(dir, "karmax.yaml")
	t.Cleanup(func() { cfgPath = old })
	mustWriteConfig(t, cfgPath)
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.CreatePerson(store.Person{Name: "Meena Rao", Role: "colleague"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddPersonAlias(p.ID, "मीना"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	cmd := memoryPeopleAliasCmd(true)
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"मीनू", "Minu from accounts"}) // somebody else, not in the directory
	err = cmd.Execute()
	s, _ = openStore()
	defer s.Close()
	if as, _ := s.PersonAliases(p.ID); len(as) != 1 {
		t.Errorf("Meena was given %q, and the command says %v", as, err)
	}
}
