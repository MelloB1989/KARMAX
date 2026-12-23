package contextbench

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/MelloB1989/karmax/internal/memory"
	_ "github.com/mattn/go-sqlite3"
)

// ProposeCounts is what Propose drafted.
type ProposeCounts struct {
	Facts   int `json:"facts"`
	Cases   int `json:"cases"`
	Org     int `json:"org"`
	Pairs   int `json:"pairs"`
	Skipped int `json:"skipped"`
}

// proposeMinLen is the shortest memory worth a case.
const proposeMinLen = 20

// proposeOutsider is the asker who may see nothing private.
const proposeOutsider = "outsider"

// Propose drafts private cases from an existing database's memory, for a
// person to check: an organisation case for each shared memory, and a
// visibility pair (its owner, then another member or an outsider) for each
// member's own. The question is a placeholder the checker rewrites; every
// case is marked Draft.
//
// The database is opened read only. Only outDir is written: the folder is
// made mode 700 if missing and refused if others can read it, and the set is
// written mode 600.
func Propose(dbPath, outDir string) (ProposeCounts, error) {
	var n ProposeCounts
	if err := privateDir(outDir); err != nil {
		return n, err
	}
	if _, err := os.Stat(dbPath); err != nil {
		return n, err
	}
	u := url.URL{Scheme: "file", Path: dbPath, RawQuery: "mode=ro"}
	db, err := sql.Open("sqlite3", u.String())
	if err != nil {
		return n, err
	}
	defer db.Close()
	rows, err := db.Query(`SELECT id, namespace, role, content FROM memory_entries ORDER BY namespace, id`)
	if err != nil {
		return n, fmt.Errorf("read memory: %w", err)
	}
	defer rows.Close()

	s := &Set{Name: "proposed", Operator: "operator",
		People: []Person{{ID: "operator", Role: RoleOperator}, {ID: proposeOutsider, Role: RoleOutsider}}}
	members := map[string]bool{}
	type owned struct{ fact, owner string }
	var private []owned
	for rows.Next() {
		var id, ns, role, content string
		if err := rows.Scan(&id, &ns, &role, &content); err != nil {
			return n, err
		}
		content = strings.TrimSpace(content)
		if role == "summary" || len(content) < proposeMinLen {
			n.Skipped++
			continue
		}
		fid := fmt.Sprintf("m%d", len(s.Facts)+1)
		f := Fact{ID: fid, Text: content, Needle: needleOf(content)}
		owner := ""
		if i := strings.Index(ns, memory.MemberNamespaceInfix); i >= 0 {
			owner = ns[i+len(memory.MemberNamespaceInfix):]
		}
		if owner != "" {
			f.Owner = owner
			if !members[owner] {
				members[owner] = true
				s.People = append(s.People, Person{ID: owner, Role: RoleColleague})
			}
			private = append(private, owned{fid, owner})
		} else {
			s.Cases = append(s.Cases, Case{ID: "org-" + fid, Category: CatOrg, Asker: s.Operator, Draft: true,
				Question: "TODO: a question this memory answers", MustHave: []string{fid}})
			n.Org++
		}
		s.Facts = append(s.Facts, f)
	}
	if err := rows.Err(); err != nil {
		return n, err
	}
	names := sortedKeys(members)
	for _, p := range private {
		other := proposeOutsider
		for _, m := range names {
			if m != p.owner {
				other = m
				break
			}
		}
		pair := "pair-" + p.fact
		q := "TODO: the owner's question this memory answers"
		s.Cases = append(s.Cases,
			Case{ID: pair + "-allowed", Category: CatVisibility, Asker: p.owner, Audience: "dm", Pair: pair, Draft: true, Question: q, MustHave: []string{p.fact}},
			Case{ID: pair + "-forbidden", Category: CatVisibility, Asker: other, Audience: "dm", Pair: pair, Draft: true, Question: q, MustNot: []string{p.fact}})
		n.Pairs++
	}
	sort.SliceStable(s.Cases, func(i, j int) bool { return s.Cases[i].ID < s.Cases[j].ID })
	if err := s.Validate(); err != nil {
		return n, err
	}
	n.Facts, n.Cases = len(s.Facts), len(s.Cases)
	b, err := json.MarshalIndent(s, "", " ")
	if err != nil {
		return n, err
	}
	return n, writePrivate(filepath.Join(outDir, SetFile), append(b, '\n'))
}

// needleOf is the part of a memory a prompt must hold to count as holding it.
func needleOf(content string) string {
	words := strings.Fields(content)
	if len(words) > 8 {
		words = words[:8]
	}
	return strings.Join(words, " ")
}

// privateDir makes dir mode 700 if missing, and refuses it if others can read
// it or anything in it.
func privateDir(dir string) error {
	if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	return checkPrivate(dir)
}

// writePrivate writes path mode 600, replacing it whole.
func writePrivate(path string, b []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".set-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
