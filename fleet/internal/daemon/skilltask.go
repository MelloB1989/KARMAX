package daemon

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/MelloB1989/karmax/fleet/internal/identity"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
	"github.com/MelloB1989/karmax/fleet/internal/skills"
)

// keptSkills are never cleared from an agent: those `fleetctl skill install`
// writes. The image's own skills (/opt/fleet/skills) stay too.
var keptSkills = []string{"fleet", "fleet-memory", "karmax"}

// taskSkill is a skill a task names and the registry it comes from.
type taskSkill struct {
	name string
	reg  *skills.Registry
}

// taskSkills finds each named skill in the project's library, then in the
// operator's published skills, which only the operator's side is given. A
// name found in neither is the caller's error.
func (f *Fleet) taskSkills(project, from string, names []string) ([]taskSkill, error) {
	var libs []*skills.Registry
	if project != "" {
		if !skills.Name.MatchString(project) {
			return nil, fmt.Errorf("%w: project %q is not a project's name", ErrBadInput, project)
		}
		libs = append(libs, &skills.Registry{Dirs: []string{filepath.Join(f.cfg.Projects.SkillsDir, project)}})
	}
	if f.cfg.Skills.On() && f.OperatorAssigner(from) {
		libs = append(libs, &skills.Registry{Dirs: f.cfg.Skills.SkillDirs(f.cfg.Home), Except: f.cfg.Skills.Unpublished()})
	}
	var out []taskSkill
	for _, w := range names {
		for _, n := range strings.Split(w, ",") {
			n = strings.TrimSpace(n)
			if n == "" || slices.Contains(keptSkills, n) || slices.ContainsFunc(out, func(s taskSkill) bool { return s.name == n }) {
				continue
			}
			i := slices.IndexFunc(libs, func(r *skills.Registry) bool { _, err := r.Get(n); return err == nil })
			if i < 0 {
				where := "the operator's published skills"
				if project != "" {
					where = "project " + project + "'s library or " + where
				}
				return nil, fmt.Errorf("%w: no skill named %s in %s", ErrBadInput, n, where)
			}
			out = append(out, taskSkill{name: n, reg: libs[i]})
		}
	}
	return out, nil
}

// skillLocks serialises installs into one container: its slots share a home.
var skillLocks sync.Map // skillKey → *sync.Mutex

type skillKey struct {
	f     *Fleet
	agent string
}

// giveSkills records a task's skills and installs them in its agent's
// ~/.claude/skills, clearing every other skill but the kept ones, the
// image's and those a sibling slot's open task names. The container is left
// alone when there is nothing to give and no slot's last task had any. With
// none to give, a clear that fails is logged, not fatal: the task runs without.
func (f *Fleet) giveSkills(ctx context.Context, worker, task string, want []taskSkill) error {
	mu, _ := skillLocks.LoadOrStore(skillKey{f, identity.Base(worker)}, &sync.Mutex{})
	mu.(*sync.Mutex).Lock()
	defer mu.(*sync.Mutex).Unlock()
	names := make([]string, len(want))
	for i, s := range want {
		names[i] = s.name
	}
	if err := f.db.SetTaskSkills(task, names); err != nil {
		return err
	}
	keep := append(slices.Clone(keptSkills), names...)
	var stale []string
	for _, w := range append([]string{worker}, f.cfg.Siblings(worker)...) {
		open, err := f.db.Tasks(true, w, 0)
		if err != nil {
			return err
		}
		recent, err := f.db.Tasks(false, w, len(open)+2)
		if err != nil {
			return err
		}
		if i := slices.IndexFunc(recent, func(t ledger.Task) bool { return !t.Closed.IsZero() }); i >= 0 {
			open = append(open, recent[i]) // the slot's last task: what may still be installed
		}
		for _, t := range open {
			if t.ID == task {
				continue
			}
			s, err := f.db.TaskSkills(t.ID)
			if err != nil {
				return err
			}
			if t.Closed.IsZero() {
				keep = append(keep, s...)
			} else {
				stale = append(stale, s...)
			}
		}
	}
	if len(want) == 0 && !slices.ContainsFunc(stale, func(n string) bool { return !slices.Contains(keep, n) }) {
		return nil
	}
	slices.Sort(keep)
	keep = slices.Compact(keep)
	pr, pw := io.Pipe()
	go func() { pw.CloseWithError(packSkills(want, pw)) }()
	res, err := f.box(worker).Rsh(ctx, append([]string{"sh", "-c", installScript, "sh"}, keep...), pr, io.Discard)
	pr.Close()
	if err == nil && res.Exit != 0 {
		err = fmt.Errorf("exit %d: %s", res.Exit, strings.TrimSpace(res.Stderr))
	}
	if err != nil {
		if len(want) == 0 {
			f.Log("skills: clearing %s's skills for %s: %v", worker, task, err)
			return nil
		}
		return fmt.Errorf("installing skills %s on %s: %w", strings.Join(names, ", "), worker, err)
	}
	return nil
}

// installScript unpacks the tar on stdin beside ~/.claude/skills, removes
// every skill not named in its arguments nor in the image, then moves the
// new ones in.
const installScript = `set -e
d="$HOME/.claude/skills"
mkdir -p "$d"
t=$(mktemp -d "$d/.fleet-task.XXXXXX")
trap 'rm -rf "$t"' EXIT
tar -xf - -C "$t"
for p in "$d"/*; do
  [ -e "$p" ] || [ -L "$p" ] || continue
  n=${p##*/}
  keep=
  for k in "$@"; do [ "$k" = "$n" ] && keep=1; done
  [ -e "${FLEET_OPT:-/opt/fleet}/skills/$n" ] && keep=1
  [ -n "$keep" ] || rm -rf "$p"
done
for p in "$t"/*; do
  [ -e "$p" ] || continue
  n=${p##*/}
  rm -rf "$d/$n"
  mv "$p" "$d/$n"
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
