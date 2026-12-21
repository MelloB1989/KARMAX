package daemon

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
)

// keptSkills are the fleet's own skills every agent keeps: those `fleetctl
// skill install` writes. The image's (/opt/fleet/skills) are kept too:
// imageSkills until a container has said which it has (installed).
var (
	keptSkills  = []string{"fleet", "fleet-memory", "karmax"}
	imageSkills = []string{"fleet-agent", "fleet-memory", "worktrunk"}
)

// errSkillsBusy is a task whose skill a sibling slot's open task has as a
// different skill of the same name: it waits for that slot.
var errSkillsBusy = fmt.Errorf("%w: skills", ErrConflict)

// taskSkill is a skill a task names, where it comes from (operator or
// project/<id>) and its sum when it was looked up.
type taskSkill struct {
	name, source, sum string
	reg               *skills.Registry
}

// entry is how a task's skill is kept in the ledger: name:source:sum.
func (s taskSkill) entry() string { return s.name + ":" + s.source + ":" + s.sum }

func parseEntry(e string) taskSkill {
	p := strings.SplitN(e, ":", 3)
	for len(p) < 3 {
		p = append(p, "")
	}
	return taskSkill{name: p[0], source: p[1], sum: p[2]}
}

// reservedSkills is every name a task may not be given: the fleet's own and
// the images' (as containers reported them).
func (f *Fleet) reservedSkills() []string {
	out := append(slices.Clone(keptSkills), imageSkills...)
	ents, _ := os.ReadDir(f.installedDir())
	for _, e := range ents {
		if rec, ok := f.installed(strings.TrimSuffix(e.Name(), ".json")); ok {
			out = append(out, rec.Image...)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// libDir is a project's skills library.
func (f *Fleet) libDir(project string) string {
	return filepath.Join(f.cfg.Projects.SkillsDir, project)
}

// mayUseLibrary says whether from may use a project's skills library: the
// project's lead, or the operator's side, but not another project's lead.
// The caller has checked the scope.
func (f *Fleet) mayUseLibrary(project, from string) error {
	if !skills.Name.MatchString(project) {
		return fmt.Errorf("%w: project %q is not a project's name", ErrBadInput, project)
	}
	p, err := f.db.Project(project)
	if errors.Is(err, ledger.ErrNoProject) {
		return fmt.Errorf("%w: no project %s", ErrBadInput, project)
	}
	if err != nil {
		return err
	}
	if p.Lead != "" && p.Lead == from {
		return nil
	}
	if !f.OperatorAssigner(from) {
		return fmt.Errorf("%w: project %s's skills library is its lead's and the operator's", ErrForbidden, project)
	}
	all, err := f.db.Projects(true)
	if err != nil {
		return err
	}
	for _, q := range all {
		if q.Lead == from {
			return fmt.Errorf("%w: %s leads project %s; project %s's skills library is not its to use", ErrForbidden, from, q.ID, project)
		}
	}
	return nil
}

// taskSkills finds each named skill in the project's library, then, with
// operator, in the operator's published skills. admin is a run of the
// operator's side with the full scope: no one else gives skills. A name found
// in neither is the caller's error.
func (f *Fleet) taskSkills(project, from string, names []string, admin, operator bool) ([]taskSkill, error) {
	var want []string
	for _, w := range names {
		for _, n := range strings.Split(w, ",") {
			if n = strings.TrimSpace(n); n != "" && !slices.Contains(want, n) {
				want = append(want, n)
			}
		}
	}
	if len(want) == 0 && project == "" {
		return nil, nil
	}
	if !admin {
		return nil, fmt.Errorf("%w: only the operator's side gives a task skills or a project's library", ErrForbidden)
	}
	reserved := f.reservedSkills()
	type lib struct {
		source string
		reg    *skills.Registry
	}
	var libs []lib
	if project != "" {
		if err := f.mayUseLibrary(project, from); err != nil {
			return nil, err
		}
		libs = append(libs, lib{"project/" + project, &skills.Registry{Dirs: []string{f.libDir(project)}, Except: reserved}})
	}
	if operator && f.cfg.Skills.On() {
		libs = append(libs, lib{"operator", &skills.Registry{Dirs: f.cfg.Skills.SkillDirs(f.cfg.Home), Except: append(f.cfg.Skills.Unpublished(), reserved...)}})
	}
	var out []taskSkill
	for _, n := range want {
		if !skills.Name.MatchString(n) {
			return nil, fmt.Errorf("%w: %q is not a skill's name", ErrBadInput, n)
		}
		if slices.Contains(reserved, n) {
			return nil, fmt.Errorf("%w: %s is one of the fleet's own skills, which every agent keeps: a task is not given it", ErrBadInput, n)
		}
		found := false
		for _, l := range libs {
			if s, err := l.reg.Get(n); err == nil {
				out = append(out, taskSkill{name: n, source: l.source, sum: s.Sum, reg: l.reg})
				found = true
				break
			}
		}
		if !found {
			var where []string
			for _, l := range libs {
				where = append(where, strings.Replace(l.source, "/", " ", 1))
			}
			if len(where) == 0 {
				return nil, fmt.Errorf("%w: no skill named %s: name a --project for its library", ErrBadInput, n)
			}
			return nil, fmt.Errorf("%w: no skill named %s in %s", ErrBadInput, n, strings.Join(where, " or "))
		}
	}
	return out, nil
}

// installedRec is what a container's ~/.claude/skills holds, as the install
// script last reported it: Skills as entries, Image the image's skills.
type installedRec struct {
	Skills []string `json:"skills"`
	Image  []string `json:"image"`
}

func (f *Fleet) installedDir() string { return filepath.Join(f.cfg.StateDir, "agent-skills") }

// installed is a container's record; false when it is unknown.
func (f *Fleet) installed(agent string) (installedRec, bool) {
	var rec installedRec
	b, err := os.ReadFile(filepath.Join(f.installedDir(), agent+".json"))
	if err != nil || json.Unmarshal(b, &rec) != nil {
		return installedRec{}, false
	}
	return rec, true
}

// setInstalled writes a container's record whole, or with nil forgets it.
func (f *Fleet) setInstalled(agent string, rec *installedRec) error {
	file := filepath.Join(f.installedDir(), agent+".json")
	if rec == nil {
		if err := os.Remove(file); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(f.installedDir(), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(rec)
	tmp := file + ".tmp"
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, file)
}

// skillLocks serialises installs into one container: its slots share a home.
var skillLocks sync.Map // skillKey → *sync.Mutex

type skillKey struct {
	f     *Fleet
	agent string
}

// giveSkills records a task's skills and makes its agent's ~/.claude/skills
// hold exactly them, the skills of its sibling slots' open tasks, the fleet's
// own and the image's. A sibling's skill of the same name must be the same
// skill (errSkillsBusy), and is never replaced under it. The container is
// left alone only when its record says it holds that already. With none to
// give, a clear that fails is logged, not fatal: the task runs without.
func (f *Fleet) giveSkills(ctx context.Context, worker, task string, want []taskSkill) error {
	agent := identity.Base(worker)
	mu, _ := skillLocks.LoadOrStore(skillKey{f, agent}, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	held := map[string]taskSkill{}
	for _, w := range f.cfg.Siblings(worker) {
		open, err := f.db.Tasks(true, w, 0)
		if err != nil {
			return err
		}
		for _, t := range open {
			if t.ID == task {
				continue
			}
			es, err := f.db.TaskSkills(t.ID)
			if err != nil {
				return err
			}
			for _, e := range es {
				s := parseEntry(e)
				if i := slices.IndexFunc(want, func(x taskSkill) bool { return x.name == s.name }); i >= 0 && (want[i].source != s.source || want[i].sum != s.sum) {
					return fmt.Errorf("%w: %s's open task %s has another skill named %s; this task waits for it to finish", errSkillsBusy, w, t.ID, s.name)
				}
				held[s.name] = s
			}
		}
	}
	entries := make([]string, len(want))
	for i, s := range want {
		entries[i] = s.entry()
	}
	if err := f.db.SetTaskSkills(task, entries); err != nil {
		return err
	}
	union := slices.Clone(entries)
	for _, s := range held {
		union = append(union, s.entry())
	}
	slices.Sort(union)
	union = slices.Compact(union)
	if rec, ok := f.installed(agent); ok && slices.Equal(rec.Skills, union) {
		return nil
	}
	var give []taskSkill
	for _, s := range want {
		if _, ok := held[s.name]; !ok {
			give = append(give, s) // a sibling's copy is the same skill: left as it is
		}
	}
	keep := make([]string, 0, len(held))
	for n := range held {
		keep = append(keep, n)
	}
	slices.Sort(keep)
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(packSkills(give, pw)) }()
	var out bytes.Buffer
	res, err := f.box(worker).Rsh(ctx, append([]string{"sh", "-c", installScript, "sh"}, keep...), pr, &out)
	pr.Close()
	if err == nil && res.Exit != 0 {
		err = fmt.Errorf("exit %d: %s", res.Exit, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		if rerr := f.setInstalled(agent, nil); rerr != nil {
			f.Log("skills: forgetting %s's skills: %v", agent, rerr)
		}
		if len(want) == 0 {
			f.Log("skills: clearing %s's skills for %s: %v", worker, task, err)
			return nil
		}
		names := make([]string, len(want))
		for i, s := range want {
			names[i] = s.name
		}
		return fmt.Errorf("installing skills %s on %s: %w", strings.Join(names, ", "), worker, err)
	}
	rec := installedRec{Skills: []string{}}
	have := map[string]bool{}
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		switch k, n, _ := strings.Cut(sc.Text(), " "); k {
		case "image":
			rec.Image = append(rec.Image, n)
		case "have":
			have[n] = true
		}
	}
	for _, e := range union {
		if have[parseEntry(e).name] {
			rec.Skills = append(rec.Skills, e)
		}
	}
	if err := f.setInstalled(agent, &rec); err != nil {
		f.Log("skills: recording %s's skills: %v", agent, err)
	}
	return nil
}

// installScript makes ~/.claude/skills hold the skills in the tar on stdin,
// those named in its arguments, the fleet's own and the image's, and nothing
// else. It stages first and swaps after, putting everything back should a
// step fail; on success it lists the image's skills and what is there.
const installScript = `set -e
d="$HOME/.claude/skills"
o="${FLEET_OPT:-/opt/fleet}/skills"
mkdir -p "$d"
t=$(mktemp -d "$d/.fleet-task.XXXXXX")
placed=
undo() {
  set +e
  for n in $placed; do rm -rf "$d/$n"; done
  for p in "$t/old"/* "$t/old"/.[!.]*; do
    [ -e "$p" ] || [ -L "$p" ] || continue
    mv "$p" "$d/${p##*/}"
  done
}
trap 'rc=$?; [ $rc -eq 0 ] || undo; rm -rf "$t"; exit $rc' EXIT
own() {
  case "$1" in fleet|fleet-memory|karmax) return 0 ;; esac
  [ -e "$o/$1" ]
}
mkdir "$t/new" "$t/old"
tar -xf - -C "$t/new"
for p in "$t/new"/*; do
  [ -e "$p" ] || continue
  n=${p##*/}
  if own "$n" || [ ! -d "$p" ]; then
    echo "$n is one of the fleet's own skills: not replaced" >&2
    exit 3
  fi
done
for p in "$d"/*; do
  [ -e "$p" ] || [ -L "$p" ] || continue
  n=${p##*/}
  own "$n" && continue
  keep=
  for k in "$@"; do [ "$k" = "$n" ] && keep=1; done
  [ -e "$t/new/$n" ] && keep=
  [ -n "$keep" ] || mv "$p" "$t/old/$n"
done
for p in "$t/new"/*; do
  [ -e "$p" ] || continue
  n=${p##*/}
  placed="$placed $n"
  mv "$p" "$d/$n"
done
for p in "$o"/*; do
  if [ -e "$p" ]; then echo "image ${p##*/}"; fi
done
for p in "$d"/*; do
  if [ -e "$p" ] || [ -L "$p" ]; then echo "have ${p##*/}"; fi
done
`

// packSkills writes the skills as one plain tar, each under its name.
func packSkills(want []taskSkill, w io.Writer) error {
	tw := tar.NewWriter(w)
	for _, s := range want {
		pr, pw := io.Pipe()
		go func() { pw.CloseWithError(s.reg.Pack(s.name, pw)) }()
		err := copyTar(tw, pr)
		pr.CloseWithError(err)
		if err != nil {
			return fmt.Errorf("packing %s: %w", s.name, err)
		}
	}
	return tw.Close()
}

// copyTar copies a gzipped tar's entries into tw.
func copyTar(tw *tar.Writer, r io.Reader) error {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
		if _, err := io.Copy(tw, tr); err != nil {
			return err
		}
	}
}
