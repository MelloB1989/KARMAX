package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/identity"
	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/runtime"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/spf13/cobra"
)

// importLine is a line of the file `karmax memory people import` reads.
type importLine struct {
	Slug      string         `json:"slug"`
	Name      string         `json:"name"`
	Aliases   []string       `json:"aliases"`
	Handles   []importHandle `json:"handles"`
	Companies []string       `json:"companies"`
	Sure      bool           `json:"sure"`
}

type importHandle struct {
	Channel string `json:"channel"`
	Account string `json:"account"`
	ID      string `json:"id"`
}

// operatorsOwn is what the configuration says is the operator's, and the ids of
// the WhatsApp accounts KARMAX is linked to, with those that could not be
// learned.
type operatorsOwn struct {
	names          []string
	handles        []store.PersonHandle
	linked, silent []string
}

// importOptions is how the command was called.
type importOptions struct{ apply, companies, force bool }

// linkedWhatsApp asks the bridges; a test answers itself.
var linkedWhatsApp = runtime.LinkedWhatsApp

func memoryPeopleImportCmd() *cobra.Command {
	var opt importOptions
	var undo string
	cmd := &cobra.Command{
		Use:   "import <file.jsonl>",
		Short: "Add people to the directory from a file, or take an import away again",
		Long: "Each line of the file is a JSON object: slug (their folder), name, aliases, handles (channel, account, id),\n" +
			"companies, and sure. Only a line with \"sure\": true is taken. Somebody known already, by their folder or else\n" +
			"by a handle, is only added to. What could be somebody else's, or yours, is refused and never guessed.\n" +
			"Everybody new comes in as an outsider: somebody KARMAX merely knows.\n" +
			"Without --apply nothing is written. With it, what undoes the import is first written to <file.jsonl>.undo,\n" +
			"which must not be there yet; --undo takes that file, and needs --apply as well. An undo is refused while the\n" +
			"running KARMAX files notes by person (KARMAX_MEMORY_PEOPLE_DIRS=on) or does not say, unless with --force.\n" +
			"Companies are left out unless --companies is given.",
		Example: "  karmax memory people import people.jsonl\n  karmax memory people import people.jsonl --apply\n" +
			"  karmax memory people import --undo people.jsonl.undo --apply",
		Args: cobra.MaximumNArgs(1),
		RunE: withStore(func(cmd *cobra.Command, s *store.Store, args []string) error {
			w := cmd.OutOrStdout()
			if (undo == "") == (len(args) == 0) {
				return errors.New("give the file to import, or --undo with the file an import wrote")
			}
			if undo != "" {
				return undoPeopleImport(w, s, undo, opt)
			}
			if opt.force {
				return errors.New("--force goes with --undo")
			}
			lines, err := readImport(args[0])
			if err != nil {
				return err
			}
			cfg, err := config.Load(findConfig())
			if err != nil {
				return err
			}
			var own operatorsOwn
			if own.names, own.handles, err = runtime.OperatorsOwn(cfg, s); err != nil {
				return err
			}
			if slices.ContainsFunc(lines, func(r *importRow) bool {
				return slices.ContainsFunc(r.Handles, func(h importHandle) bool { return onWhatsApp(h) })
			}) {
				own.linked, own.silent = linkedWhatsApp(cmd.Context())
			}
			return importPeople(w, s, lines, own, args[0]+".undo", opt)
		}),
	}
	cmd.Flags().BoolVar(&opt.apply, "apply", false, "write it; without this nothing is changed")
	cmd.Flags().BoolVar(&opt.companies, "companies", false, "also take the companies in the file")
	cmd.Flags().BoolVar(&opt.force, "force", false, "with --undo: also while KARMAX_MEMORY_PEOPLE_DIRS is on, or nobody can say whether it is")
	cmd.Flags().StringVar(&undo, "undo", "", "take away what the import that wrote this file added")
	return cmd
}

// strictJSON reads one JSON value that is the whole of text, with no field v
// lacks.
func strictJSON(text string, v any) error {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("more than one value on the line")
	}
	return nil
}

func readImport(path string) ([]*importRow, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows []*importRow
	for i, text := range strings.Split(string(raw), "\n") {
		if text = strings.TrimSpace(text); text == "" {
			continue
		}
		r := &importRow{n: i + 1}
		if err := strictJSON(text, &r.importLine); err != nil {
			return nil, fmt.Errorf("line %d: %w. Nothing was changed", r.n, err)
		}
		rows = append(rows, r)
	}
	return rows, nil
}

func importPeople(w io.Writer, s *store.Store, rows []*importRow, own operatorsOwn, undoPath string, opt importOptions) error {
	unresolved, err := s.UnresolvedNames()
	if err != nil && !errors.Is(err, store.ErrOldSchema) { // nobody was ever counted there
		return err
	}
	if !opt.apply {
		known, err := s.KnownPeople()
		if err != nil {
			return err
		}
		planImport(rows, known, own, opt.companies)
		adds := reportImport(w, rows, known, unresolved)
		warnImport(w, known, own)
		if adds > 0 {
			if _, err := os.Stat(undoPath); err == nil {
				fmt.Fprintf(w, "--apply will refuse: %v\n", undoInTheWay(s, undoPath))
			}
			fmt.Fprintln(w, "Nothing was changed. Run it again with --apply to add them.")
		} else {
			fmt.Fprintln(w, "There is nothing to add.")
		}
		return nil
	}
	written := false
	var known []store.KnownPerson
	err = s.ImportPeople(func(all []store.KnownPerson) ([]store.PersonImport, error) {
		known = all
		return planImport(rows, known, own, opt.companies), nil
	}, func(added []store.ImportedPerson) error {
		if err := writeUndo(undoPath, added); err != nil {
			return err
		}
		written = true
		return nil
	})
	if err != nil {
		if written { // it undoes what was never added
			_ = os.Remove(undoPath)
		}
		if errors.Is(err, os.ErrExist) {
			err = undoInTheWay(s, undoPath)
		}
		return fmt.Errorf("nobody was added: %w", err)
	}
	adds := reportImport(w, rows, known, unresolved)
	warnImport(w, known, own)
	if adds == 0 {
		fmt.Fprintln(w, "There was nothing to add.")
		return nil
	}
	fmt.Fprintf(w, "Added. To take it away again: karmax memory people import --undo %s --apply\n", undoPath)
	fmt.Fprintln(w, "A running KARMAX needs no restart: it knows the handles at once and the names within a minute.")
	return nil
}

func writeUndo(path string, added []store.ImportedPerson) (err error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			_ = os.Remove(path)
		}
	}()
	enc := json.NewEncoder(f)
	for _, a := range added {
		if err := enc.Encode(a); err != nil {
			return err
		}
	}
	return f.Sync()
}

// undoInTheWay says what the undo file that is there already is, and what to do
// about it.
func undoInTheWay(s *store.Store, path string) error {
	added, err := readUndo(path)
	if err != nil {
		return fmt.Errorf("%s is there already and is no whole undo file: look at it, and move it away or delete it (%w)", path, err)
	}
	known, err := s.KnownPeople()
	if err != nil {
		return err
	}
	done, err := s.UndoPeopleImport(added, false)
	if err != nil {
		return err
	}
	byID := map[string]store.KnownPerson{}
	for _, p := range known {
		byID[p.ID] = p
	}
	there := slices.ContainsFunc(added, func(a store.ImportedPerson) bool {
		p, ok := byID[a.ID]
		return ok && (a.New || a.Slug != "" && p.Slug == a.Slug)
	}) || slices.ContainsFunc(done, func(u store.UndonePerson) bool { return u.Handles+u.Aliases+u.Companies > 0 })
	if there {
		return fmt.Errorf("%s is there already, from an import before: keep it under another name first", path)
	}
	return fmt.Errorf("%s is there already, but nothing in it is in the directory: that import was stopped before it was done, or was undone since. Delete the file and run this again", path)
}

// daemonPeopleDirs is KARMAX_MEMORY_PEOPLE_DIRS as the running daemon has it;
// empty when it does not say.
func daemonPeopleDirs() string {
	res, err := apiGET("/api/loops/health")
	if err != nil {
		return ""
	}
	return asStr(res["memory_people_dirs"])
}

func readUndo(path string) ([]store.ImportedPerson, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var added []store.ImportedPerson
	for i, text := range strings.Split(string(raw), "\n") {
		if strings.TrimSpace(text) == "" {
			continue
		}
		var a store.ImportedPerson
		if err := strictJSON(text, &a); err != nil {
			return nil, fmt.Errorf("line %d of %s: %w. Nothing was changed", i+1, path, err)
		}
		if a.ID == "" {
			return nil, fmt.Errorf("line %d of %s names no person, so an import did not write it. Nothing was changed", i+1, path)
		}
		added = append(added, a)
	}
	return added, nil
}

func undoPeopleImport(w io.Writer, s *store.Store, path string, opt importOptions) error {
	added, err := readUndo(path)
	if err != nil {
		return err
	}
	risk := ""
	switch daemonPeopleDirs() {
	case "off", "shadow":
	case "on":
		risk = "KARMAX_MEMORY_PEOPLE_DIRS is on in the running KARMAX, so notes may be in these people's folders that only GitLoom knows of"
	default:
		risk = "the running KARMAX did not say whether KARMAX_MEMORY_PEOPLE_DIRS is on (it is stopped, older, or not reachable from here), and this shell cannot know"
	}
	if risk != "" && opt.apply && !opt.force {
		return fmt.Errorf("%s. Nothing was taken away: use --force to do it all the same", risk)
	}
	done, err := s.UndoPeopleImport(added, opt.apply)
	if err != nil {
		return err
	}
	var gone, aliases, companies, handles int
	for _, u := range done {
		if u.Removed {
			gone++
		}
		aliases, companies, handles = aliases+u.Aliases, companies+u.Companies, handles+u.Handles
	}
	fmt.Fprintf(w, "Of %d people in the file: %d go, %d stay, %d are gone already. Taken away: %d handles, %d aliases, %d companies.\n",
		len(added), gone, len(done)-gone, len(added)-len(done), handles, aliases, companies)
	for _, u := range done {
		if len(u.Stays) > 0 {
			fmt.Fprintf(w, "  %s (%s) stays: %s\n", orDash(u.Name, "-"), u.ID, strings.Join(u.Stays, "; "))
		}
	}
	if risk != "" {
		fmt.Fprintf(w, "Note: %s.\n", risk)
	}
	if !opt.apply {
		more := ""
		if risk != "" {
			more = " --force"
		}
		fmt.Fprintf(w, "Nothing was changed. Run it again with --apply%s to do it.\n", more)
	}
	return nil
}

// importRow is a line with what became of it.
type importRow struct {
	importLine
	n       int
	ids     []store.PersonHandle // the handles as they are kept
	who     *store.KnownPerson   // who it is, when known
	add     store.PersonImport
	refused []string
	dropped []string // aliases it is taken without, and why
	left    int      // companies it is taken without
}

// onWhatsApp reports a handle that may be a WhatsApp account's number or id.
func onWhatsApp(given importHandle) bool {
	h, _ := identity.NewHandle(given.Channel, given.Account, given.ID)
	return h.Channel == "whatsapp" || h.Channel == "phone"
}

// sharedWords are what an address that is no one person's is called.
var sharedWords = wordsOf(`abuse accounting accounts admin administrator alert alerts all announce announcements
	automated billing bookings bot bounce bounces care careers contact contactus customercare customerservice desk
	donotreply enquiries enquiry everyone feedback finance hello help helpdesk hostmaster hr info inquiries inquiry
	invoices it jobs legal mail mailer mailerdaemon marketing media news newsletter noreply notification
	notifications notify office ops orders partners payments payroll postmaster press privacy reception recruiting
	recruitment reply root sales security service services staff status subscriptions support system team teams
	updates webmaster`)

func wordsOf(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// sharedAddress reports a mail address that is a mailbox, a robot's or a
// group's by how it is written. One that has a part of the person's own name in
// it is theirs, unless it is nothing but such words.
func sharedAddress(address, name string) bool {
	local, domain, _ := strings.Cut(strings.ToLower(address), "@")
	if domain == "groups.google.com" || strings.HasPrefix(domain, "googlegroups.") {
		return true
	}
	local, _, _ = strings.Cut(local, "+")
	words := strings.FieldsFunc(local, func(r rune) bool { return r < 'a' || r > 'z' })
	joined := strings.Join(words, "")
	if sharedWords[joined] || strings.Contains(joined, "noreply") || strings.Contains(joined, "donotreply") {
		return true
	}
	theirs := wordsOf(store.AliasKey(name))
	shared, own := 0, false
	for _, word := range words {
		if sharedWords[word] {
			shared++
		}
		own = own || theirs[word]
	}
	return shared > 0 && (!own || shared == len(words))
}

// nobodys is why a handle, as the file gives it, can be no person's; empty when
// it can. NewHandle has filed it as h, without WhatsApp's server.
func nobodys(given importHandle, h store.PersonHandle, name string) string {
	switch id := strings.ToLower(strings.TrimSpace(given.ID)); h.Channel {
	case "whatsapp", "phone":
		_, server, has := strings.Cut(id, "@")
		switch {
		case server == "newsletter":
			return "is a WhatsApp channel, not a person"
		case server == "broadcast", id == "status":
			return "is a WhatsApp broadcast or status, not a person"
		case has && server != "s.whatsapp.net" && server != "c.us" && server != "lid":
			return "is no person's WhatsApp id"
		}
	case "email", "gchat":
		if strings.Contains(h.ID, "@") && sharedAddress(h.ID, name) {
			return "is a shared address, not one person's"
		}
	}
	return ""
}

func (r *importRow) refuse(format string, args ...any) {
	if why := fmt.Sprintf(format, args...); !slices.Contains(r.refused, why) {
		r.refused = append(r.refused, why)
	}
}

func (r *importRow) adds() bool {
	return r.Sure && len(r.refused) == 0 &&
		(r.who == nil || r.add.Slug != "" || len(r.add.Aliases)+len(r.add.Handles)+len(r.add.Person.Companies) > 0)
}

// sameName is what two folded names share when folders take one for the other:
// the name, or with any honorific the name without it ("Ravi bhai" is "Ravi
// bhaiya", and neither is "Ravi").
func sameName(name string) string {
	key := store.AliasKey(name)
	if bare := memory.BareName(key); bare != key {
		return "~" + bare
	}
	return key
}

// firstName is the word a name starts with, honorifics left out.
func firstName(name string) string {
	first, _, _ := strings.Cut(memory.BareName(store.AliasKey(name)), " ")
	return first
}

// sameID is what two handles share when they are one address: a WhatsApp
// account is its number, and Google Chat may name somebody by their email.
func sameID(h store.PersonHandle) string {
	id := strings.ToLower(h.ID)
	switch {
	case h.Channel == "phone", h.Channel == "whatsapp" && strings.Trim(id, "0123456789") == "":
		return "number " + id
	case h.Channel == "email", h.Channel == "gchat" && strings.Contains(id, "@"):
		return "address " + id
	}
	return h.Channel + " " + id
}

// holder is a handle with whose it is: a line's, or a person's.
type holder struct {
	account string
	row     *importRow
	person  string
}

// clash returns those of a handle's holders it is one with: an account left
// empty is every account.
func clash(all map[string][]holder, h store.PersonHandle) []holder {
	return slices.DeleteFunc(slices.Clone(all[sameID(h)]), func(o holder) bool {
		return o.account != "" && h.Account != "" && o.account != h.Account
	})
}

// planImport works out what each line adds to the directory as it is, or why
// it is refused. A line that is not sure adds nothing, and still counts as
// somebody else for the others.
func planImport(rows []*importRow, known []store.KnownPerson, own operatorsOwn, companies bool) []store.PersonImport {
	mine := map[string]bool{"operator": true, "the operator": true}
	bySlug, byID := map[string]*store.KnownPerson{}, map[string]*store.KnownPerson{}
	names, firsts := map[string][]string{}, map[string][]string{} // ids of people
	has, had := map[string][]holder{}, map[string][]holder{}
	name := func(n, id string) {
		if k := store.AliasKey(n); k != "" {
			names[sameName(n)] = append(names[sameName(n)], id)
			firsts[firstName(n)] = append(firsts[firstName(n)], id)
		}
	}
	operator := func(n string) {
		if k := store.AliasKey(n); k != "" {
			mine[k] = true
			firsts[firstName(n)] = append(firsts[firstName(n)], store.OperatorSlug)
		}
	}
	const theOperator, linkedAccount = "operator", "linked"
	for _, id := range own.linked {
		for _, id := range []string{id, identity.Bare(id)} { // an @lid may be given without its server
			if h, err := identity.NewHandle("whatsapp", "", id); err == nil {
				has[sameID(h)] = append(has[sameID(h)], holder{person: linkedAccount})
			}
		}
	}
	for _, n := range own.names {
		operator(n)
	}
	for _, h := range own.handles {
		has[sameID(h)] = append(has[sameID(h)], holder{account: h.Account, person: theOperator})
	}
	for i := range known {
		p := &known[i]
		byID[p.ID] = p
		if p.Slug != "" {
			bySlug[p.Slug] = p
		}
		for _, n := range append([]string{p.Name}, p.Aliases...) {
			name(n, p.ID)
			if p.Role == string(identity.RoleOperator) {
				operator(n)
			}
		}
		for _, h := range p.Handles {
			has[sameID(h)] = append(has[sameID(h)], holder{account: h.Account, person: p.ID})
			if p.Role == string(identity.RoleOperator) {
				operator(h.ID)
			}
		}
		for _, h := range p.Past {
			had[sameID(h)] = append(had[sameID(h)], holder{account: h.Account, person: p.ID})
		}
	}
	isMine := func(n string) bool {
		k := store.AliasKey(n)
		return k != "" && (mine[k] || mine[memory.BareName(k)])
	}

	// What the lines say of each other.
	lineSlugs, lineNames, lineFirsts := map[string][]*importRow{}, map[string][]*importRow{}, map[string][]*importRow{}
	lineIDs := map[string][]holder{}
	for _, r := range rows {
		r.ids, r.who, r.add, r.refused, r.dropped, r.left = nil, nil, store.PersonImport{}, nil, nil, 0
		r.Slug, r.Name = strings.TrimSpace(r.Slug), strings.TrimSpace(r.Name)
		if r.Slug != "" {
			lineSlugs[r.Slug] = append(lineSlugs[r.Slug], r)
		}
		for _, n := range append([]string{r.Name}, r.Aliases...) {
			if store.AliasKey(n) != "" {
				lineNames[sameName(n)] = append(lineNames[sameName(n)], r)
				lineFirsts[firstName(n)] = append(lineFirsts[firstName(n)], r)
			}
		}
		for _, given := range r.Handles {
			h, err := identity.NewHandle(given.Channel, given.Account, given.ID)
			if err != nil {
				r.refuse("%v", err)
				continue
			}
			if why := nobodys(given, h, r.Name); why != "" {
				r.refuse("%s %s", given.ID, why)
				continue
			}
			if slices.ContainsFunc(r.ids, func(o store.PersonHandle) bool {
				return o.Channel == h.Channel && o.Account == h.Account && o.ID == h.ID
			}) {
				r.refuse("%s is in the file twice", handleName(h))
				continue
			}
			r.ids = append(r.ids, h)
			lineIDs[sameID(h)] = append(lineIDs[sameID(h)], holder{account: h.Account, row: r})
		}
	}
	other := func(all []*importRow, r *importRow) *importRow {
		if i := slices.IndexFunc(all, func(o *importRow) bool { return o != r }); i >= 0 {
			return all[i]
		}
		return nil
	}

	lineOf := map[string][]*importRow{}
	for _, r := range rows {
		r.find(bySlug, byID, has)
		if r.who != nil {
			lineOf[r.who.ID] = append(lineOf[r.who.ID], r)
		}
	}
	for _, r := range rows {
		id, theirs := "", store.KnownPerson{}
		if r.who != nil {
			id, theirs = r.who.ID, *r.who
			if o := other(lineOf[id], r); o != nil {
				r.refuse("line %d is the same person (%s)", o.n, id)
			}
			if theirs.Role == string(identity.RoleOperator) {
				r.refuse("it is the operator")
			}
		}
		notThem := func(of string) bool { return of != id }

		switch {
		case r.Slug == "":
			r.refuse("it has no slug")
		case r.Slug == store.OperatorSlug || isMine(r.Slug):
			r.refuse("the slug %s is the operator's", r.Slug)
		case !store.SlugFits(r.Slug, append(slices.Clone(theirs.Handles), r.ids...)):
			r.refuse("%q can be no folder: use a-z, 0-9 and hyphens, and no number or handle of theirs", r.Slug)
		}
		if o := other(lineSlugs[r.Slug], r); o != nil {
			r.refuse("line %d has the slug %s too", o.n, r.Slug)
		}

		if store.AliasKey(r.Name) == "" {
			r.refuse("it has no name")
		} else {
			if isMine(r.Name) {
				r.refuse("%q is the operator's name or login", r.Name)
			} else if first := firstName(r.Name); first == memory.BareName(store.AliasKey(r.Name)) && slices.Contains(firsts[first], store.OperatorSlug) {
				r.refuse("%q is only the operator's first name, so it may be them: give the whole name", r.Name)
			}
			r.free(r.Name, names, lineNames, notThem, other)
		}

		seen := map[string]bool{store.AliasKey(r.Name): true, store.AliasKey(theirs.Name): true}
		for _, n := range theirs.Aliases {
			seen[store.AliasKey(n)] = true
		}
		for _, n := range r.Aliases {
			k := store.AliasKey(n)
			if k == "" {
				r.refuse("%q is no name", n)
				continue
			}
			if isMine(n) {
				r.refuse("the alias %q is the operator's name or login", n)
				continue
			}
			if seen[k] {
				continue
			}
			seen[k] = true
			if !strings.Contains(k, " ") {
				first := firstName(n)
				if o := other(lineFirsts[first], r); o != nil {
					r.dropped = append(r.dropped, fmt.Sprintf("%q, which is also a first name on line %d", n, o.n))
					continue
				}
				if slices.ContainsFunc(firsts[first], notThem) {
					r.dropped = append(r.dropped, fmt.Sprintf("%q, which is also the first name of somebody known", n))
					continue
				}
			} else if !r.free(n, names, lineNames, notThem, other) {
				continue
			}
			r.add.Aliases = append(r.add.Aliases, n)
		}

		for _, h := range r.ids {
			for _, o := range clash(lineIDs, h) {
				if o.row != r {
					r.refuse("%s is in the file twice, also on line %d", handleName(h), o.row.n)
				}
			}
			for _, o := range clash(has, h) {
				if o.person == theOperator {
					r.refuse("%s is the operator's", handleName(h))
				} else if o.person == linkedAccount {
					r.refuse("%s is a WhatsApp account KARMAX itself is linked to", handleName(h))
				} else if o.person != id {
					r.refuse("%s belongs to somebody else (%s)", handleName(h), o.person)
				}
			}
			if slices.ContainsFunc(theirs.Handles, func(o store.PersonHandle) bool {
				return o.Channel == h.Channel && o.Account == h.Account && o.ID == h.ID
			}) {
				continue
			}
			if isMine(h.ID) {
				r.refuse("%s is a login of the operator", handleName(h))
			}
			for _, o := range clash(had, h) {
				r.refuse("%s was taken away from %s before: link it by hand (karmax people link)", handleName(h), o.person)
			}
			h.Verified = "import"
			r.add.Handles = append(r.add.Handles, h)
		}

		in := map[string]bool{}
		for _, c := range theirs.Companies {
			in[store.AliasKey(c)] = true
		}
		for _, c := range r.Companies {
			if k := store.AliasKey(c); k == "" {
				r.refuse("%q is no company", c)
			} else if in[k] {
				continue
			} else if in[k] = true; !companies {
				r.left++
			} else {
				r.add.Person.Companies = append(r.add.Person.Companies, strings.TrimSpace(c))
			}
		}

		r.add.Person.ID, r.add.Person.Name, r.add.Person.Role = id, r.Name, string(identity.RoleOutsider)
		if r.who != nil {
			r.add.Person.Name, r.add.Person.Role = theirs.Name, theirs.Role
		}
		if theirs.Slug == "" {
			r.add.Slug = r.Slug
		}
	}
	var out []store.PersonImport
	for _, r := range rows {
		if r.adds() {
			out = append(out, r.add)
		}
	}
	return out
}

// find is who a line is: whose folder its slug is, or else whose its handles
// are.
func (r *importRow) find(bySlug, byID map[string]*store.KnownPerson, has map[string][]holder) {
	var owners []*store.KnownPerson
	for _, h := range r.ids {
		for _, o := range clash(has, h) {
			if p := byID[o.person]; p != nil && !slices.Contains(owners, p) {
				owners = append(owners, p)
			}
		}
	}
	if p := bySlug[r.Slug]; p != nil {
		called := func(n string) bool { return sameName(n) == sameName(r.Name) }
		if !called(p.Name) && !slices.ContainsFunc(p.Aliases, called) && !slices.Contains(owners, p) {
			r.refuse("the slug %s is taken by somebody of another name (%s)", r.Slug, p.ID)
			return
		}
		r.who = p
		return
	}
	switch len(owners) {
	case 0:
	case 1:
		p := owners[0]
		if p.Slug != "" {
			r.refuse("its handle belongs to somebody else (%s), whose folder is %s", p.ID, p.Slug)
			return
		}
		if store.AliasKey(p.Name) != "" && !r.sharesName(p) {
			r.refuse("its handle belongs to somebody else (%s), who has another name", p.ID)
			return
		}
		r.who = p
	default:
		r.refuse("its handles belong to %d people", len(owners))
	}
}

// sharesName reports a line that names a person as they are known: by a whole
// name or alias of theirs, or by their first name.
func (r *importRow) sharesName(p *store.KnownPerson) bool {
	theirs := append([]string{p.Name}, p.Aliases...)
	return slices.ContainsFunc(append([]string{r.Name}, r.Aliases...), func(n string) bool {
		return store.AliasKey(n) != "" && slices.ContainsFunc(theirs, func(t string) bool {
			return sameName(t) == sameName(n) || firstName(t) == firstName(n)
		})
	})
}

// free refuses a name somebody else has, in the directory or the file.
func (r *importRow) free(n string, names map[string][]string, lines map[string][]*importRow,
	notThem func(string) bool, other func([]*importRow, *importRow) *importRow) bool {
	free := true
	if i := slices.IndexFunc(names[sameName(n)], notThem); i >= 0 {
		r.refuse("%q is the name of somebody else already (%s)", n, names[sameName(n)][i])
		free = false
	}
	if o := other(lines[sameName(n)], r); o != nil {
		r.refuse("%q is a name on line %d too", n, o.n)
		free = false
	}
	return free
}

// reportImport prints what became of the lines, and returns how many add
// anything.
func reportImport(w io.Writer, rows []*importRow, known []store.KnownPerson, unresolved []store.UnresolvedName) int {
	var fresh, more, same, unsure, refused, handles, aliases, companies, bare, left int
	for _, r := range rows {
		switch {
		case !r.Sure:
			unsure++
			continue
		case len(r.refused) > 0:
			refused++
			continue
		case !r.adds():
			same++
			left += r.left
			continue
		case r.who == nil:
			fresh++
			if len(r.add.Handles) == 0 {
				bare++
			}
		default:
			more++
		}
		left += r.left
		handles, aliases, companies = handles+len(r.add.Handles), aliases+len(r.add.Aliases), companies+len(r.add.Person.Companies)
	}
	fmt.Fprintf(w, "%d lines: %d new people, %d known who get more, %d known with nothing to add, %d refused, %d not sure (never taken).\n",
		len(rows), fresh, more, same, refused, unsure)
	fmt.Fprintf(w, "They bring %d handles, %d aliases and %d companies.\n", handles, aliases, companies)
	if left > 0 {
		fmt.Fprintf(w, "%d companies are left out: --companies takes them too.\n", left)
	}
	fmt.Fprintf(w, "%d of the new people come in without a handle, so only their name finds them.\n", bare)
	fmt.Fprintf(w, "%d of the %d names nobody had (karmax memory people unresolved) find somebody with this.\n",
		nowFound(rows, known, unresolved), len(unresolved))
	for _, r := range rows {
		if r.Sure && len(r.refused) > 0 {
			fmt.Fprintf(w, "  line %d (%s) refused: %s\n", r.n, orDash(r.Slug, "-"), strings.Join(r.refused, "; "))
		}
	}
	for _, r := range rows {
		if r.Sure && len(r.refused) == 0 {
			for _, d := range r.dropped {
				fmt.Fprintf(w, "  line %d (%s) without the alias %s\n", r.n, r.Slug, d)
			}
		}
	}
	return fresh + more
}

// warnImport says what could not be compared, and so is for a person to look at.
func warnImport(w io.Writer, known []store.KnownPerson, own operatorsOwn) {
	handles := slices.Clone(own.handles)
	for _, p := range known {
		if p.Role == string(identity.RoleOperator) {
			handles = append(handles, p.Handles...)
		}
	}
	has := func(channel string) bool {
		return slices.ContainsFunc(handles, func(h store.PersonHandle) bool { return h.Channel == channel })
	}
	var missing []string
	if !has("email") {
		missing = append(missing, "mail address (KARMAX_GOOGLE_ACCOUNT)")
	}
	if !has("github") {
		missing = append(missing, "GitHub login (KARMAX_GITHUB_SCOPE)")
	}
	if len(missing) > 0 {
		fmt.Fprintf(w, "Warning: KARMAX knows no %s of the operator, so a line with theirs is not refused: compare those by hand.\n",
			strings.Join(missing, " and no "))
	}
	if len(own.silent) > 0 {
		fmt.Fprintf(w, "Warning: the WhatsApp bridge did not say which account it is linked to (%s), so a line with its number or @lid is not refused: compare those by hand.\n",
			strings.Join(own.silent, ", "))
	}
}

// nowFound counts the names nobody had that find one person with the import,
// and did not before.
func nowFound(rows []*importRow, known []store.KnownPerson, unresolved []store.UnresolvedName) int {
	names, aliases := map[string][]string{}, map[string][]string{}
	add := func(to map[string][]string, name, id string) {
		if k := store.AliasKey(name); k != "" && !slices.Contains(to[k], id) {
			to[k] = append(slices.Clip(to[k]), id)
		}
	}
	for _, p := range known {
		if p.Role == string(identity.RoleOperator) {
			continue
		}
		add(names, p.Name, p.ID)
		for _, a := range p.Aliases {
			add(names, a, p.ID)
			add(aliases, a, p.ID)
		}
	}
	before := memory.WhoIs(maps.Clone(names), maps.Clone(aliases))
	for _, r := range rows {
		if !r.adds() {
			continue
		}
		id := r.add.Person.ID
		if r.who == nil {
			id = fmt.Sprintf("line %d", r.n)
			add(names, r.Name, id)
		}
		for _, a := range r.add.Aliases {
			add(names, a, id)
			add(aliases, a, id)
		}
	}
	after, n := memory.WhoIs(names, aliases), 0
	for _, u := range unresolved {
		if _, ok := after(u.Name); ok {
			if _, had := before(u.Name); !had {
				n++
			}
		}
	}
	return n
}
