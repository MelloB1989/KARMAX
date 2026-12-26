package main

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"go.uber.org/zap"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/store"
)

// memoryPeopleCmd is `karmax memory people`: the folders of people in memory
// (KARMAX_MEMORY_PEOPLE_DIRS), their other names, the names nobody has, and
// moving notes into the folders.
func memoryPeopleCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "people",
		Short: "The folders of people in memory, their names, and moving notes into them",
		Long: "Everything memory keeps about one person lives in facts/people/<person>/ (KARMAX_MEMORY_PEOPLE_DIRS).\n" +
			"People themselves are kept with `karmax people`; this names their folders and moves notes there.",
	}
	alias := &cobra.Command{Use: "alias", Short: "Other names a person goes by"}
	alias.AddCommand(memoryPeopleAliasCmd(true), memoryPeopleAliasCmd(false))
	cmd.AddCommand(memoryPeopleListCmd(), memoryPeopleShowCmd(), alias, memoryPeopleUnresolvedCmd(), memoryPeopleMoveCmd(), memoryPeopleImportCmd())
	return cmd
}

func memoryPeopleListCmd() *cobra.Command {
	return &cobra.Command{
		Use: "list", Short: "Everybody, with their folder and other names", Args: cobra.NoArgs,
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, _ []string) error {
			people, err := s.ListPeople()
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "ID\tNAME\tFOLDER\tALIASES\tCOMPANIES")
			for _, p := range people {
				slug, _, err := s.PersonSlug(p.ID)
				if err != nil {
					return err
				}
				aliases, err := s.PersonAliases(p.ID)
				if err != nil {
					return err
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", p.ID, orDash(p.Name, "-"), orDash(slug, "-"),
					orDash(strings.Join(aliases, ", "), "-"), orDash(strings.Join(p.Companies, ", "), "-"))
			}
			return w.Flush()
		}),
	}
}

// personNamed is a person by id, folder, full name or an alias only they have.
func personNamed(s *store.Store, name string) (store.Person, error) {
	if p, ok, err := s.GetPerson(name); err != nil || ok {
		return p, err
	}
	if p, ok, err := s.PersonBySlug(name); err != nil || ok {
		return p, err
	}
	people, err := s.ListPeople()
	if err != nil {
		return store.Person{}, err
	}
	var ids []string
	for _, p := range people {
		if store.AliasKey(p.Name) == store.AliasKey(name) {
			ids = append(ids, p.ID)
		}
	}
	more, err := s.PeopleByAlias(name)
	if err != nil {
		return store.Person{}, err
	}
	for _, id := range more {
		if !slices.Contains(ids, id) {
			ids = append(ids, id)
		}
	}
	switch len(ids) {
	case 0:
		return store.Person{}, fmt.Errorf("%w: nobody is called %q", store.ErrNoPerson, name)
	case 1:
		p, _, err := s.GetPerson(ids[0])
		if _, similar, serr := s.PersonBySimilarName(name); err == nil && serr == nil && similar {
			fmt.Fprintf(os.Stderr, "similar name: nobody is called %q; taken as %s (%s)\n", name, orDash(p.Name, "-"), p.ID)
		}
		return p, err
	}
	return store.Person{}, fmt.Errorf("%q is %d people (%s): give an id", name, len(ids), strings.Join(ids, ", "))
}

// personExactly is personNamed for a command that writes: it takes nobody of a
// similar name, and says who has one.
func personExactly(s *store.Store, name string) (store.Person, error) {
	_, known, err := s.GetPerson(name)
	if err != nil {
		return store.Person{}, err
	}
	if !known {
		if _, known, err = s.PersonBySlug(name); err != nil {
			return store.Person{}, err
		}
	}
	if !known {
		similar, err := s.PeopleBySimilarName(name)
		if err != nil {
			return store.Person{}, err
		}
		if len(similar) > 0 {
			who := make([]string, len(similar))
			for i, id := range similar {
				p, _, err := s.GetPerson(id)
				if err != nil {
					return store.Person{}, err
				}
				who[i] = fmt.Sprintf("%s (%s)", orDash(p.Name, "-"), id)
			}
			return store.Person{}, fmt.Errorf("%w: nobody is called %q; similar names: %s: give an id", store.ErrNoPerson, name, strings.Join(who, ", "))
		}
	}
	return personNamed(s, name)
}

func memoryPeopleShowCmd() *cobra.Command {
	return &cobra.Command{
		Use: "show <person>", Short: "One person's folder, names and handles", Args: cobra.ExactArgs(1),
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			p, err := personNamed(s, args[0])
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			slug, has, err := s.PersonSlug(p.ID)
			if err != nil {
				return err
			}
			aliases, err := s.PersonAliases(p.ID)
			if err != nil {
				return err
			}
			hs, err := s.PersonHandles(p.ID)
			if err != nil {
				return err
			}
			fmt.Fprintf(w, "%s  %s, %s\ncompanies: %s\naliases: %s\n", p.ID, orDash(p.Name, "-"), p.Role,
				orDash(strings.Join(p.Companies, ", "), "-"), orDash(strings.Join(aliases, ", "), "-"))
			for _, h := range hs {
				fmt.Fprintf(w, "handle: %s\n", handleName(h))
			}
			if !has {
				fmt.Fprintln(w, "folder: none yet (given with the first note about them)")
				return nil
			}
			fmt.Fprintf(w, "folder: %s\n", memory.PeopleDir(slug))
			for _, part := range []string{memory.PartProfile, memory.PartPersonality, memory.PartRules, memory.PartFacts, memory.PartDecisions, memory.PartHistory} {
				fmt.Fprintf(w, "  %s\n", memory.PersonPath(slug, part))
			}
			return nil
		}),
	}
}

func memoryPeopleAliasCmd(add bool) *cobra.Command {
	use, short := "add <person> <alias>", "Say that a person goes by another name"
	if !add {
		use, short = "remove <person> <alias>", "Take a name away from a person"
	}
	return &cobra.Command{
		Use: use, Short: short, Args: cobra.ExactArgs(2),
		Example: "  karmax memory people alias add omar-haddad 'Omar bhai'",
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			p, err := personExactly(s, args[0])
			if err != nil {
				return err
			}
			if add {
				if err := s.AddPersonAlias(p.ID, args[1]); err != nil {
					return err
				}
				if others, err := s.PeopleByAlias(args[1]); err == nil && len(others) > 1 {
					fmt.Fprintf(cmd.OutOrStdout(), "%q is also another person's name: it now names neither, until one of them loses it\n", args[1])
				}
				_ = s.ForgetUnresolvedName(args[1])
				fmt.Fprintf(cmd.OutOrStdout(), "%s goes by %q\n", orDash(p.Name, p.ID), args[1])
				return nil
			}
			had, err := s.RemovePersonAlias(p.ID, args[1])
			if err != nil {
				return err
			}
			if !had {
				return fmt.Errorf("%s does not go by %q", orDash(p.Name, p.ID), args[1])
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s no longer goes by %q\n", orDash(p.Name, p.ID), args[1])
			return nil
		}),
	}
}

func memoryPeopleUnresolvedCmd() *cobra.Command {
	return &cobra.Command{
		Use: "unresolved", Short: "Names notes were about that are nobody's folder, most seen first", Args: cobra.NoArgs,
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, _ []string) error {
			names, err := s.UnresolvedNames()
			if err != nil {
				return err
			}
			w := tabwriter.NewWriter(cmd.OutOrStdout(), 0, 4, 2, ' ', 0)
			fmt.Fprintln(w, "NAME\tSEEN\tLAST\tFILED AT")
			for _, n := range names {
				fmt.Fprintf(w, "%s\t%d\t%s\t%s\n", n.Name, n.Seen, n.LastAt.Local().Format(time.DateOnly), n.LastPath)
			}
			if err := w.Flush(); err != nil {
				return err
			}
			if len(names) > 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "\nGive a name to somebody with `karmax memory people alias add <person> <name>`, or a handle with `karmax people link`.")
			}
			return nil
		}),
	}
}

// moveLine is one line of a plan of moves: a document or one section of it,
// and the person's file it goes to. To, Facts and Was are an undo file's: the
// place a move came from, the facts it took, and how it found both places. A line moves only when it
// says "sure": true; one without it is held back like "sure": false, so a
// line nobody vouched for never moves.
type moveLine struct {
	From    string           `json:"from"`
	Section string           `json:"section,omitempty"`
	Person  string           `json:"person"`
	File    string           `json:"file,omitempty"`
	To      string           `json:"to,omitempty"`
	Facts   []string         `json:"facts,omitempty"`
	Was     *memory.Standing `json:"was,omitempty"`
	Pending string           `json:"pending,omitempty"`
	Sure    bool             `json:"sure"`
}

// handle is what the line moves.
func (l moveLine) handle() string {
	if l.Section != "" {
		return l.From + "#" + l.Section
	}
	return l.From
}

// part tells a line from the others between the same two documents: what it
// moves, and for an undo line, which starts at the page others start at too,
// also where to and which facts.
func (l moveLine) part() string {
	if l.To == "" {
		return l.handle()
	}
	return strings.Join(append([]string{l.handle(), l.To}, slices.Sorted(slices.Values(l.Facts))...), "\x00")
}

// held is a line the plan itself holds back: an open question, or a guess.
func (l moveLine) held() bool { return l.Pending != "" || !l.Sure }

var incidentRe = regexp.MustCompile(`^incidents/\d{4}/\d{2}/([a-z0-9-]+?)(-until-\d{4}-\d{2}-\d{2})?\.md$`)

// planned is a plan read and checked: the lines that may move, by number
// from 1, and what is wrong with the others.
type planned struct {
	id       string
	lines    []moveLine
	targets  []string
	bad      []string
	pending  int
	unsure   int
	incident int
}

// readPlan reads a plan and checks every line against the directory of
// people. Nothing is written.
func readPlan(path string, s *store.Store) (planned, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return planned{}, err
	}
	sum := sha256.Sum256(raw)
	p := planned{id: hex.EncodeToString(sum[:8])}
	seen := map[string]int{}
	sc := bufio.NewScanner(strings.NewReader(string(raw)))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for n := 1; sc.Scan(); n++ {
		text := strings.TrimSpace(sc.Text())
		var l moveLine
		bad := func(why string) { p.bad = append(p.bad, fmt.Sprintf("line %d: %s", n, why)) }
		p.lines, p.targets = append(p.lines, l), append(p.targets, "")
		if text == "" {
			continue
		}
		dec := json.NewDecoder(strings.NewReader(text))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&l); err != nil {
			bad("not a plan line: " + err.Error())
			continue
		}
		p.lines[n-1] = l
		if l.Pending != "" {
			p.pending++
		}
		if !l.Sure {
			p.unsure++
		}
		to, why := l.target(s)
		switch {
		case why != "":
			bad(why)
			continue
		case l.To == "" && seen[l.handle()] > 0:
			bad(fmt.Sprintf("%s is moved by line %d already", l.handle(), seen[l.handle()]))
			continue
		}
		if l.To == "" {
			seen[l.handle()] = n
		}
		p.targets[n-1] = to
		if strings.HasPrefix(to, "incidents/") {
			p.incident++
		}
	}
	p.latest()
	return p, sc.Err()
}

// latest leaves each fact of an undo file to the last line that has it: a move
// done again after its undo writes a new line when it found something else.
func (p *planned) latest() {
	had := map[string]bool{}
	for i := len(p.lines) - 1; i >= 0; i-- {
		l := p.lines[i]
		if l.To == "" || p.targets[i] == "" {
			continue
		}
		l.Facts = slices.DeleteFunc(slices.Clone(l.Facts), func(f string) bool { return had[undoKey(l, f)] })
		for _, f := range l.Facts {
			had[undoKey(l, f)] = true
		}
		if p.lines[i] = l; len(l.Facts) == 0 {
			p.targets[i] = ""
		}
	}
}

// onlyOut refuses to apply a plan while KARMAX_MEMORY_PEOPLE_DIRS is not on,
// unless it only leads out of people's folders. It writes nothing.
func onlyOut(plan, dsn string) error {
	const refusal = "--apply needs KARMAX_MEMORY_PEOPLE_DIRS=on, unless every move leads out of a person's folder: nothing was moved"
	s, err := store.OpenReadOnly(dsn, zap.NewNop())
	if err != nil {
		return fmt.Errorf("%s (the plan could not be checked: %w)", refusal, err)
	}
	defer s.Close()
	p, err := readPlan(plan, s)
	if err != nil {
		return err
	}
	if !p.leadsOut() {
		return errors.New(refusal)
	}
	return nil
}

// leadsOut reports a plan that moves something, and only out of people's
// folders: the way back, for when notes are no longer filed there. What a move
// had put into a person's incidents goes back with the rest.
func (p planned) leadsOut() bool {
	out := false
	for i, to := range p.targets {
		if to == "" || p.lines[i].held() {
			continue
		}
		l := p.lines[i]
		_, _, from := memory.PersonOfPath(l.From)
		if m := incidentRe.FindStringSubmatch(l.From); m != nil && l.To != "" && m[1] == l.Person {
			from = true
		}
		if _, _, in := memory.PersonOfPath(to); in || !from {
			return false
		}
		out = true
	}
	return out
}

// order is the lines as they are to be done: an undo from its last line to its
// first, as a later move found what an earlier one had brought.
func (p planned) order() []int {
	out := make([]int, len(p.lines))
	for i := range out {
		out[i] = i
	}
	if slices.ContainsFunc(p.lines, func(l moveLine) bool { return l.To != "" }) {
		slices.Reverse(out)
	}
	return out
}

// target is where a line moves to, or why it cannot.
func (l moveLine) target(s *store.Store) (string, string) {
	if !strings.HasSuffix(l.From, ".md") || strings.Contains(l.From, "#") {
		return "", fmt.Sprintf("from %q is not a document's path (a section goes in section)", l.From)
	}
	if l.To != "" { // an undo line: back where it came from
		if !strings.HasSuffix(l.To, ".md") || strings.Contains(l.To, "#") || len(l.Facts) == 0 {
			return "", "an undo line needs to, a document's path, and the facts it moved"
		}
		return l.To, ""
	}
	who, ok, err := s.PersonBySlug(l.Person)
	if err != nil {
		return "", err.Error()
	} else if !ok || who.ID == "" {
		return "", fmt.Sprintf("no person has the folder %q", l.Person)
	}
	if m := incidentRe.FindStringSubmatch(l.File); m != nil {
		if m[1] != l.Person {
			return "", fmt.Sprintf("%s is not %s's", l.File, l.Person)
		}
		return l.File, ""
	}
	switch l.File {
	case memory.PartProfile, memory.PartPersonality, memory.PartRules, memory.PartFacts, memory.PartDecisions, memory.PartHistory,
		memory.KindTrait, memory.KindPreference, memory.KindRule, memory.KindFact, memory.KindState,
		memory.KindDecision, memory.KindEvent:
		to := memory.PersonPath(l.Person, l.File)
		if to == l.From {
			return "", "it is there already"
		}
		return to, ""
	}
	return "", fmt.Sprintf("file %q is none of profile, personality, rules, facts, decisions, history or incidents/yyyy/mm/%s.md", l.File, l.Person)
}

// mover is memory as a move sees it.
type mover interface {
	// Holds are the facts a Move would take now.
	Holds(ctx context.Context, from string, only []string) ([]string, error)
	Move(ctx context.Context, from, to string, only []string) (memory.Moved, error)
	MoveBack(ctx context.Context, from, to string, only []string, was memory.Standing) (memory.Moved, error)
	Finds(ctx context.Context, from, to string, facts []string) (memory.Standing, error)
}

// undoLog is the undo file: a line for what each move takes, written before the
// move, so that a run killed between them leaves nothing without its undo.
type undoLog struct {
	w   io.Writer
	had map[string]string // each fact with its move, once written, and how it was found (found)
}

// openUndo opens an undo file to add to it, and reads what it has.
func openUndo(path string) (*undoLog, func() error, error) {
	raw, err := os.ReadFile(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, nil, err
	}
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		return nil, nil, fmt.Errorf("the last line of %s is not whole, as a run was stopped while writing it: remove that line (nothing was moved under it) and run this again", path)
	}
	u := &undoLog{had: map[string]string{}}
	for _, line := range strings.Split(string(raw), "\n") {
		var l moveLine
		if json.Unmarshal([]byte(line), &l) == nil {
			for _, f := range l.Facts {
				u.had[undoKey(l, f)] = l.found(f)
			}
		}
	}
	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return nil, nil, err
	}
	u.w = f
	return u, f.Close, nil
}

func undoKey(l moveLine, fact string) string { return l.From + "\x00" + l.To + "\x00" + fact }

// found is how a move found one fact, to be compared.
func (l moveLine) found(fact string) string {
	if l.Was == nil {
		return ""
	}
	was := l.Was.Only([]string{fact})
	was.At = time.Time{}
	raw, _ := json.Marshal(was)
	return string(raw)
}

// add writes a line for the facts of l it has none for yet, to the disk. For a
// move that starts anew, it writes one also when that finds something else than
// the last time.
func (u *undoLog) add(l moveLine, anew bool) error {
	differs := func(f string) bool { was, ok := u.had[undoKey(l, f)]; return !ok || was != l.found(f) }
	if !anew || !slices.ContainsFunc(l.Facts, differs) {
		l.Facts = slices.DeleteFunc(slices.Clone(l.Facts), func(f string) bool { _, ok := u.had[undoKey(l, f)]; return ok })
	}
	if len(l.Facts) == 0 {
		return nil
	}
	if l.Was != nil {
		was := l.Was.Only(l.Facts)
		l.Was = &was
	}
	if err := json.NewEncoder(u.w).Encode(l); err != nil {
		return err
	}
	if f, ok := u.w.(*os.File); ok {
		if err := f.Sync(); err != nil {
			return err
		}
	}
	for _, f := range l.Facts {
		u.had[undoKey(l, f)] = l.found(f)
	}
	return nil
}

// moveRefused counts the lines that would change who may read what they move, or
// when it ends.
const moveRefused memory.MoveStep = "refused"

// pageBefore is the tags a page had before the first of the moves of an undo
// file, and when that was.
func (p planned) pageBefore(page string) (tags []string, at time.Time) {
	for i, l := range p.lines {
		if l.From != page || l.To == "" || p.targets[i] == "" || l.Was == nil || l.Was.At.IsZero() {
			continue
		}
		if at.IsZero() || l.Was.At.Before(at) {
			tags, at = l.Was.PageTags, l.Was.At
		}
	}
	return tags, at
}

// moveBegun is the state of a line whose undo is written and that moved nothing
// yet.
const moveBegun = "begun"

// shares reports two undo lines that take a fact from the same page.
func (l moveLine) shares(o moveLine) bool {
	return l.From == o.From && slices.ContainsFunc(l.Facts, func(f string) bool {
		return slices.ContainsFunc(o.Facts, func(g string) bool { return memory.SameFact(f, g) })
	})
}

// sameFile reports two paths of one file, which need not be there yet.
func sameFile(a, b string) bool {
	x, errA := os.Stat(a)
	y, errB := os.Stat(b)
	if errA == nil && errB == nil {
		return os.SameFile(x, y)
	}
	a, errA = filepath.Abs(a)
	b, errB = filepath.Abs(b)
	return errA == nil && errB == nil && a == b
}

// applyPlan moves every line that may move, through the outbox, and writes
// what undoes each to undo before it moves. A line done is skipped, so a
// second run goes on from where the first stopped. A move forgets what is done
// of the moves back, so that a plan and its undo can each run again after the
// other.
func applyPlan(ctx context.Context, p planned, s *store.Store, m mover, undo *undoLog, w io.Writer) (map[memory.MoveStep]int, error) {
	counts := map[memory.MoveStep]int{}
	key := func(i int) string { return store.MoveKey(p.id, p.lines[i].From, p.targets[i], p.lines[i].part()) }
	// A move whose undo is still under way goes on, and does not start anew:
	// what it finds now is partly its own doing.
	for i, l := range p.lines {
		if p.targets[i] == "" || l.held() {
			continue
		}
		open, err := s.MovesOpen(p.targets[i], l.From, string(memory.MoveDone))
		if err != nil {
			return counts, err
		}
		state, err := s.MoveState(key(i), i+1)
		if err != nil {
			return counts, err
		}
		if open && state == "" {
			if err := s.SetMoveState(key(i), i+1, moveBegun, time.Now()); err != nil {
				return counts, err
			}
		}
	}
	var undone []moveLine // undo lines of this plan that are not done yet
	for _, i := range p.order() {
		l, n, to, key := p.lines[i], i+1, p.targets[i], key(i)
		if to == "" || l.held() {
			continue
		}
		state, err := s.MoveState(key, n)
		if err != nil {
			return counts, err
		}
		if state == string(memory.MoveDone) {
			counts[memory.MoveDone]++
			continue
		}
		if l.To != "" && slices.ContainsFunc(undone, l.shares) {
			// The other line leaves the fact at the page for this one to take.
			undone = append(undone, l)
			counts[memory.MoveQueued]++
			continue
		}
		begun := state != ""
		if !begun {
			if begun, err = s.MoveBegun(l.From, to, l.part()); err != nil { // by the plan before it was edited
				return counts, err
			}
		}
		back := moveLine{From: to, Person: l.Person, To: l.From, Sure: true}
		if back.Facts, err = m.Holds(ctx, l.handle(), l.Facts); err != nil {
			return counts, fmt.Errorf("line %d: %w", n, err)
		}
		found, err := m.Finds(ctx, l.handle(), to, back.Facts)
		if err != nil {
			return counts, fmt.Errorf("line %d: %w", n, err)
		}
		refused := found.Refused
		if l.Was != nil {
			refused = found.Exposed
		}
		if refused != nil {
			fmt.Fprintf(w, "line %d: refused: %v\n", n, refused)
			counts[moveRefused]++
			continue
		}
		back.Was = &found
		if err := undo.add(back, !begun); err != nil {
			return counts, err
		}
		if err := s.ForgetMoves(to, l.From); err != nil {
			return counts, err
		}
		if state == "" {
			if err := s.SetMoveState(key, n, moveBegun, time.Now()); err != nil {
				return counts, err
			}
		}
		var got memory.Moved
		if l.Was != nil {
			was := *l.Was
			was.PageTags, was.At = p.pageBefore(l.From)
			got, err = m.MoveBack(ctx, l.handle(), to, l.Facts, was)
		} else {
			got, err = m.Move(ctx, l.handle(), to, l.Facts)
		}
		if errors.Is(err, memory.ErrNothingToMove) {
			fmt.Fprintf(w, "line %d: %s holds nothing to move\n", n, l.handle())
			continue
		} else if err != nil {
			return counts, fmt.Errorf("line %d: %w", n, err)
		}
		back.Facts = got.Facts // one that came between the two
		if err := undo.add(back, false); err != nil {
			return counts, err
		}
		if l.To != "" && got.Step != memory.MoveDone {
			undone = append(undone, l)
		}
		if err := s.SetMoveState(key, n, string(got.Step), time.Now()); err != nil {
			return counts, err
		}
		counts[got.Step]++
	}
	return counts, nil
}

func memoryPeopleMoveCmd() *cobra.Command {
	var plan, undoPath string
	var apply bool
	cmd := &cobra.Command{
		Use:   "move --plan <file.jsonl>",
		Short: "Check a plan of moves into people's folders, and with --apply, move",
		Long: "Each line of the plan is a JSON object: from (a document's path), section (optional), person (a folder),\n" +
			"file (profile, personality, rules, facts, decisions, history, or incidents/yyyy/mm/<person>.md).\n" +
			"A line moves only with \"sure\": true and no \"pending\"; any other is counted and never moved.\n" +
			"Without --apply nothing is written. With it (only while KARMAX_MEMORY_PEOPLE_DIRS is on, or if every move leads out of a person's folder), each move goes through the outbox, the new place first;\n" +
			"the old place is removed once the store shows the new one, so run it again until all are done.\n" +
			"A line that would change who may read a note (only a rules.md does) or when it ends is refused.\n" +
			"What undoes each move is added to the undo file, itself a plan, before the move.",
		Example: "  karmax memory people move --plan moves.jsonl\n  karmax memory people move --plan moves.jsonl --apply --undo undo.jsonl",
		Args:    cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if plan == "" {
				return errors.New("--plan is required")
			}
			if apply && undoPath == "" {
				return errors.New("--apply needs --undo <file>: where to keep what undoes each move")
			}
			if undoPath != "" && sameFile(plan, undoPath) {
				return errors.New("--undo names the plan itself: give it another file. Nothing was moved")
			}
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			if apply && memory.PeopleDirsFromEnv() != memory.PeopleDirsOn {
				if err := onlyOut(plan, cfg.DatabaseDSN()); err != nil {
					return err
				}
			}
			var s *store.Store
			if apply {
				s, err = store.New(cfg.DatabaseDSN(), zap.NewNop())
			} else {
				s, err = store.OpenReadOnly(cfg.DatabaseDSN(), zap.NewNop())
			}
			if err != nil {
				return err
			}
			defer s.Close()
			p, err := readPlan(plan, s)
			if err != nil {
				return err
			}
			w := cmd.OutOrStdout()
			moves := 0
			for i, to := range p.targets {
				if to != "" && !p.lines[i].held() {
					moves++
				}
			}
			fmt.Fprintf(w, "plan %s: %d lines, %d to move (%d into incidents/), %d wrong, %d pending, %d not sure\n",
				p.id, len(p.lines), moves, p.incident, len(p.bad), p.pending, p.unsure)
			for _, b := range p.bad {
				fmt.Fprintln(w, "  "+b)
			}
			if !apply {
				fmt.Fprintln(w, "dry run: nothing was written")
				return nil
			}
			if len(p.bad) > 0 {
				return errors.New("the plan has wrong lines: nothing was moved")
			}
			ns := howtoNamespace(cfg)
			gl, ok := memory.GitLoomConfigFromEnv(ns)
			if !ok {
				return errors.New("a move needs GitLoom (GITLOOM_API_KEY)")
			}
			dir, err := os.MkdirTemp("", "karmax-move-")
			if err != nil {
				return err
			}
			defer os.RemoveAll(dir)
			m := memory.NewManager("memory-move", ns, dir, s, zap.NewNop())
			defer m.Stop()
			m.UseGitLoom(gl)
			if err := m.QueueOnly(); err != nil {
				return err
			}
			undo, closeUndo, err := openUndo(undoPath)
			if err != nil {
				return err
			}
			defer closeUndo()
			counts, err := applyPlan(cmd.Context(), p, s, m, undo, w)
			fmt.Fprintf(w, "done %d, old place being removed %d, queued for the new place %d\n",
				counts[memory.MoveDone], counts[memory.MoveRemoving], counts[memory.MoveQueued])
			if n := counts[moveRefused]; n > 0 {
				fmt.Fprintf(w, "refused %d: moving them would change who may read them, or when they end\n", n)
			}
			if err == nil && counts[memory.MoveDone]+counts[moveRefused] < moves {
				fmt.Fprintln(w, "KARMAX sends what is queued; run this again once it has, until all are done.")
			}
			return err
		},
	}
	cmd.Flags().StringVar(&plan, "plan", "", "the plan, one JSON object a line")
	cmd.Flags().BoolVar(&apply, "apply", false, "move; without it, only check the plan")
	cmd.Flags().StringVar(&undoPath, "undo", "", "with --apply: the file to add what undoes each move to")
	return cmd
}
