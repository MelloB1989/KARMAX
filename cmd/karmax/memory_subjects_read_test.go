package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// `karmax memory subjects` without --apply writes nothing: not the keys either.
func TestR12SubjectsWithoutApplyWritesNothing(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KARMAX_DATA_DIR", dir)
	t.Setenv("KARMAX_DB_URL", filepath.Join(dir, "t.db"))
	oldCfg := cfgPath
	cfgPath = filepath.Join(dir, "karmax.yaml")
	t.Cleanup(func() { cfgPath = oldCfg })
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
	if _, err := s.DB().Exec(`UPDATE subject_aliases SET alias_key = 'मन'`); err != nil { // as 65325cac wrote it
		t.Fatal(err)
	}
	if _, err := s.GiveSubjectSlug("project", "contoso/kite", "kite"); err != nil {
		t.Fatal(err)
	}
	s.Close()
	dump := func() (out string) {
		s, err := openStore()
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		for _, q := range []string{`SELECT 'a'||type||id||alias_key||alias FROM subject_aliases ORDER BY 1`, `SELECT 's'||type||id||slug FROM subject_slugs ORDER BY 1`,
			`SELECT 'u'||type||name_key||seen FROM subject_unresolved ORDER BY 1`, `SELECT 'p'||id||name||role FROM people ORDER BY 1`} {
			rows, err := s.DB().Query(q)
			if err != nil {
				t.Fatal(err)
			}
			for rows.Next() {
				var x string
				_ = rows.Scan(&x)
				out += x + "\n"
			}
			rows.Close()
		}
		return out
	}
	was := dump()
	for _, args := range [][]string{{"add", "company", "Northwind"}, {"alias", "add", "project", "kite", "The Kite"}, {"unresolved"}, {"list"}} {
		cmd := memorySubjectsCmd()
		var out bytes.Buffer
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(args)
		if err := cmd.Execute(); err != nil {
			t.Fatal(err)
		}
		if now := dump(); now != was {
			t.Errorf("%v wrote:\n%s\nwas:\n%s", args, now, was)
			was = now
		}
	}
}

// A person found by a similar name only is said to be; an exact one is not.
func TestASimilarNameIsSaidToBeOne(t *testing.T) {
	s, err := store.New(filepath.Join(t.TempDir(), "t.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, err := s.CreatePerson(store.Person{Name: "Meena Rao", Role: "colleague"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddPersonAlias(p.ID, "मीना"); err != nil {
		t.Fatal(err)
	}
	for name, similar := range map[string]bool{"मीना": false, "Meena Rao": false, "मीनू": true} {
		f, err := os.Create(filepath.Join(t.TempDir(), "err"))
		if err != nil {
			t.Fatal(err)
		}
		was := os.Stderr
		os.Stderr = f
		got, err := personNamed(s, name)
		os.Stderr = was
		f.Close()
		if err != nil || got.ID != p.ID {
			t.Errorf("%q is %+v %v", name, got, err)
		}
		if said, _ := os.ReadFile(f.Name()); strings.Contains(string(said), "similar name") != similar {
			t.Errorf("%q: said %q", name, said)
		}
	}
}

// Read only, a database that has no people yet says so and stays as it is.
func TestSubjectsOfADatabaseWithoutPeople(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("KARMAX_DATA_DIR", dir)
	t.Setenv("KARMAX_DB_URL", filepath.Join(dir, "t.db"))
	oldCfg := cfgPath
	cfgPath = filepath.Join(dir, "karmax.yaml")
	t.Cleanup(func() { cfgPath = oldCfg })
	mustWriteConfig(t, cfgPath)
	s, err := openStore()
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
	cmd := memorySubjectsCmd()
	cmd.SetOut(&bytes.Buffer{})
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs([]string{"list"})
	if err := cmd.Execute(); !errors.Is(err, store.ErrOldSchema) {
		t.Errorf("%v", err)
	}
}
