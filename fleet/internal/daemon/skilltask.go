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
	"github.com/MelloB1989/karmax/fleet/internal/panics"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
)

// keptSkills are the fleet's own skills every agent keeps: those `fleetctl
// skill install` writes. imageSkills are the image's (/opt/fleet/skills), as
// packaging/fleet builds it: fleetd's own list, never what a container says.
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
// the image's.
func (f *Fleet) reservedSkills() []string {
	out := append(slices.Clone(keptSkills), imageSkills...)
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
	if leadOf(*p) == from {
		return nil
	}
	if !f.OperatorAssigner(from) {
		return fmt.Errorf("%w: project %s's skills library is its lead's and the operator's", ErrForbidden, project)
	}
	// Another project's lead, or a lead-<name> of no project: not this library's.
	lp, err := f.leadProject(from)
	if err != nil {
		return err
	}
	if lp != "" {
		return fmt.Errorf("%w: %s leads project %s; project %s's skills library is not its to use", ErrForbidden, from, lp, project)
	}
	return nil
}

// fromLibrary before a skill's name takes it from the fleet's library first: a rule named it.
const fromLibrary = "library:"

// taskSkills finds each named skill in the project's library, then, with
// operator, in the operator's published skills, then in the fleet's library. admin is a run of the
// operator's side with the full scope: no one else gives skills. A name found
// in neither is the caller's error.
func (f *Fleet) taskSkills(project, from string, names []string, admin, operator bool) ([]taskSkill, error) {
	var want []string
	ruled := map[string]bool{}
	for _, w := range names {
		for _, n := range strings.Split(w, ",") {
			n = strings.TrimSpace(n)
			if r, ok := strings.CutPrefix(n, fromLibrary); ok {
				n = r
				ruled[n] = true
			}
			if n != "" && !slices.Contains(want, n) {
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
	if dirs := f.cfg.Skills.LibraryDirs(f.cfg.Home); len(dirs) > 0 {
		libs = append(libs, lib{"library", f.sourceReg("library")})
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
		in := libs
		if i := len(libs) - 1; ruled[n] && i > 0 && libs[i].source == "library" {
			in = append([]lib{libs[i]}, libs[:i]...) // what a rule names, no project replaces
		}
		for _, l := range in {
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
// script last reported it on a verified success: Skills as entries.
type installedRec struct {
	Skills []string `json:"skills"`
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

// siblingSkills is the skills of the open tasks of worker's sibling slots,
// but task's, by name; clash is why one of want's names is another skill
// there, "" when none is.
func (f *Fleet) siblingSkills(worker, task string, want []taskSkill) (held map[string]taskSkill, clash string, err error) {
	held = map[string]taskSkill{}
	for _, w := range f.cfg.Siblings(worker) {
		open, err := f.db.Tasks(true, w, 0)
		if err != nil {
			return nil, "", err
		}
		for _, t := range open {
			if t.ID == task {
				continue
			}
			es, err := f.db.TaskSkills(t.ID)
			if err != nil {
				return nil, "", err
			}
			for _, e := range es {
				s := parseEntry(e)
				if i := slices.IndexFunc(want, func(x taskSkill) bool { return x.name == s.name }); i >= 0 && clash == "" && (want[i].source != s.source || want[i].sum != s.sum) {
					clash = fmt.Sprintf("%s's open task %s has another skill named %s; this task waits for it to finish", w, t.ID, s.name)
				}
				held[s.name] = s
			}
		}
	}
	return held, clash, nil
}

// sourceReg is the registry a task's skill came from: operator or
// project/<id> or library; nil when that source is no more.
func (f *Fleet) sourceReg(source string) *skills.Registry {
	if source == "operator" {
		if !f.cfg.Skills.On() {
			return nil
		}
		return &skills.Registry{Dirs: f.cfg.Skills.SkillDirs(f.cfg.Home), Except: append(f.cfg.Skills.Unpublished(), f.reservedSkills()...)}
	}
	if dirs := f.cfg.Skills.LibraryDirs(f.cfg.Home); source == "library" && len(dirs) > 0 {
		return &skills.Registry{Dirs: dirs, Except: append(f.cfg.Skills.Unpublished(), f.reservedSkills()...)}
	}
	if p, ok := strings.CutPrefix(source, "project/"); ok && skills.Name.MatchString(p) {
		return &skills.Registry{Dirs: []string{f.libDir(p)}, Except: f.reservedSkills()}
	}
	return nil
}

// giveSkills records a task's skills and makes its agent's ~/.claude/skills
// hold exactly them, the skills of its sibling slots' open tasks, the fleet's
// own and the image's. A sibling's skill of the same name must be the same
// skill (errSkillsBusy), and is never replaced under it; one missing is sent
// again. The container is left alone only when its record says it holds that
// already; the record is dropped before the script runs and written again
// only when the script, the packing and the listing all say it worked, with
// only the skills whose sum the container lists. A failed install clears the
// task's skills. With none to give, a clear that fails is logged, not fatal:
// the task runs without.
func (f *Fleet) giveSkills(ctx context.Context, worker, task string, want []taskSkill) error {
	agent := identity.Base(worker)
	mu, _ := skillLocks.LoadOrStore(skillKey{f, agent}, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	held, clash, err := f.siblingSkills(worker, task, want)
	if err != nil {
		return err
	}
	if clash != "" {
		return fmt.Errorf("%w: %s", errSkillsBusy, clash)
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
	err = f.setInstalled(agent, nil)
	var have map[string]string
	if err == nil {
		have, err = f.installSkills(ctx, worker, want, held)
	}
	if err == nil {
		var missing []string
		for _, s := range want {
			if have[s.name] != s.sum {
				missing = append(missing, s.name)
			}
		}
		if len(missing) > 0 {
			err = fmt.Errorf("the container does not list %s as sent after the install", strings.Join(missing, ", "))
		}
	}
	if err != nil {
		if len(want) == 0 {
			f.Log("skills: clearing %s's skills for %s: %v", worker, task, err)
			return nil
		}
		if cerr := f.db.SetTaskSkills(task, nil); cerr != nil {
			f.Log("skills: clearing %s's skills record: %v", task, cerr)
		}
		names := make([]string, len(want))
		for i, s := range want {
			names[i] = s.name
		}
		return fmt.Errorf("installing skills %s on %s: %w", strings.Join(names, ", "), worker, err)
	}
	rec := installedRec{Skills: []string{}}
	for _, e := range union {
		if s := parseEntry(e); have[s.name] == s.sum {
			rec.Skills = append(rec.Skills, e)
		}
	}
	if err := f.setInstalled(agent, &rec); err != nil {
		f.Log("skills: recording %s's skills: %v", agent, err) // left dropped: the next task runs the script
	}
	return nil
}

// installSkills runs installScript in worker's container with want's skills
// and held's (kept where the container has them already) and returns the
// skills it lists after, by name, each with the sum its marker holds. An error from the container, the script or the
// packing is the install's.
func (f *Fleet) installSkills(ctx context.Context, worker string, want []taskSkill, held map[string]taskSkill) (map[string]string, error) {
	var give []taskSkill
	for _, s := range want {
		if _, ok := held[s.name]; !ok {
			give = append(give, s)
		}
	}
	keep := make([]string, 0, len(held))
	for n, s := range held {
		keep = append(keep, n)
		if s.reg = f.sourceReg(s.source); s.reg == nil {
			continue
		}
		if cur, err := s.reg.Get(n); err != nil || cur.Sum != s.sum {
			f.Log("skills: %s's %s from %s changed since its task began: not sent again", worker, n, s.source)
			continue
		}
		give = append(give, s)
	}
	slices.Sort(keep)
	slices.SortFunc(give, func(a, b taskSkill) int { return strings.Compare(a.name, b.name) })
	pr, pw := io.Pipe()
	packed := make(chan error, 1)
	go func() {
		err := panics.Caught("the packing of skills", f.Log, func() error { return f.packSkills(give, pw) })
		pw.CloseWithError(err)
		packed <- err
	}()
	var out bytes.Buffer
	res, err := f.box(worker).Rsh(ctx, append([]string{"sh", "-c", installScript, "sh"}, keep...), pr, &out)
	pr.Close()
	if perr := <-packed; err == nil && perr != nil {
		err = perr
	}
	if err == nil && res.Exit != 0 {
		err = fmt.Errorf("exit %d: %s", res.Exit, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		return nil, err
	}
	have := map[string]string{}
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		if l, ok := strings.CutPrefix(sc.Text(), "have "); ok {
			if n, sum, _ := strings.Cut(l, " "); skills.Name.MatchString(n) {
				have[n] = sum
			}
		}
	}
	return have, sc.Err()
}

// installScript makes ~/.claude/skills hold the skills in the tar on stdin,
// those named in its arguments (a copy of one of those in the tar is used
// only when it is missing), the fleet's own and the image's, and nothing
// else. It stages first and swaps after, putting everything back should a
// step fail; on success it lists, by name, the skill directories there, each
// with the sum in its marker.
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
named() {
  case "$1" in ''|[!a-z0-9]*|*[!a-z0-9._-]*) return 1 ;; esac
}
kept() {
  for k in "$@"; do [ "$k" = "$n" ] && return 0; done
  return 1
}
mkdir "$t/new" "$t/old"
tar -xf - -C "$t/new"
cat >/dev/null
for p in "$t/new"/* "$t/new"/.[!.]*; do
  [ -e "$p" ] || [ -L "$p" ] || continue
  n=${p##*/}
  if ! named "$n" || own "$n" || [ -L "$p" ] || [ ! -d "$p" ]; then
    printf '%s\n' "a skill in the archive is one of the fleet's own, or no skill: not placed" >&2
    exit 3
  fi
  if kept "$@" && [ -d "$d/$n" ] && [ ! -L "$d/$n" ]; then rm -rf "$p"; fi
done
for p in "$d"/*; do
  [ -e "$p" ] || [ -L "$p" ] || continue
  n=${p##*/}
  own "$n" && continue
  keep=
  kept "$@" && keep=1
  [ -e "$t/new/$n" ] && keep=
  [ -n "$keep" ] || mv "$p" "$t/old/$n"
done
for p in "$t/new"/*; do
  [ -e "$p" ] || continue
  n=${p##*/}
  placed="$placed $n"
  mv "$p" "$d/$n"
done
for p in "$d"/*; do
  [ -d "$p" ] && [ ! -L "$p" ] || continue
  n=${p##*/}
  named "$n" || continue
  s=
  if [ -f "$p/.fleet-skill" ] && [ ! -L "$p/.fleet-skill" ]; then
    s=$(head -c 64 "$p/.fleet-skill" | tr -cd '0-9a-f')
  fi
  printf 'have %s %s\n' "$n" "$s"
done
`

// packSkills writes the skills as one plain tar, each under its name with a
// marker holding its sum.
func (f *Fleet) packSkills(want []taskSkill, w io.Writer) error {
	tw := tar.NewWriter(w)
	for _, s := range want {
		pr, pw := io.Pipe()
		go func() {
			pw.CloseWithError(panics.Caught("the packing of "+s.name, f.Log, func() error { return s.reg.Pack(s.name, pw) }))
		}()
		err := copyTar(tw, pr)
		pr.CloseWithError(err)
		if err != nil {
			return fmt.Errorf("packing %s: %w", s.name, err)
		}
		sum := []byte(s.sum + "\n")
		if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: s.name + "/" + skills.Marker, Mode: 0o644, Size: int64(len(sum))}); err != nil {
			return err
		}
		if _, err := tw.Write(sum); err != nil {
			return err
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
