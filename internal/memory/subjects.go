package memory

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// StoreSubjects is the register of subjects in the store: people as their
// folders know them, the operator, and the rest from the same tables by type.
// It is read from memory (subjectTable). Use it by pointer.
type StoreSubjects struct {
	DB     *store.Store
	People StoreRegister
	// Operator is every name and login the configuration gives the operator.
	Operator []string
	Log      *zap.Logger

	mu    sync.Mutex
	table *subjectTable
	now   func() time.Time // nil is time.Now

	folders atomic.Bool // people's folders are on (tellSubjects)
}

// tableFor is how long a table is read before it is loaded again although
// this process changed nothing: another one (`karmax memory subjects`) may have.
const tableFor = time.Minute

// subjectTable is what the store knew of names when it was loaded.
type subjectTable struct {
	StoreRegister // for what is not asked for a record, and a person with no folder yet
	rev           int64
	old           time.Time

	aliases, full map[string][]string  // people but the operator, by folded alias, and by full name
	names         map[string][]string  // everybody by either, the operator too
	known         nameIndex            // names by their words
	knownOthers   nameIndex            // others by their words
	before        nameIndex            // known, as it was read before (peopleDirs.asBefore)
	beforeOthers  nameIndex            // knownOthers likewise
	all           nameIndex            // known, with the aliases of the operator too
	others        map[string][]string  // as names, without the operator
	folders       map[string]Folder    // of those who have one, by id
	slugs         map[string]string    // whose folder a slug is
	operator      map[string]bool      // the operator's names, folded
	theirs        map[string]bool      // the operator's ids
	subjects      map[[2]string]string // slug by type and folded name; "" when it names two

	mu     sync.Mutex
	owners map[[3]string]string // whose a login is, as asked so far; "" is nobody's
	woulds map[string]Folder    // folders worked out so far for who has none; no slug is none
}

func (r *StoreSubjects) fail(what string, err error) {
	if r.Log != nil {
		r.Log.Warn("memory: subjects: "+what, zap.Error(err))
	}
}

// names is the table, loaded again when it is out of date. When it cannot be,
// the one before is as good as there is; nil is none.
func (r *StoreSubjects) names() *subjectTable {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	if r.now != nil {
		now = r.now()
	}
	rev := r.DB.SubjectsRev() // before the load: a change during it loads again
	if t := r.table; t != nil && t.rev == rev && now.Before(t.old) {
		return t
	}
	t, err := r.load()
	if err != nil {
		r.fail("could not read names", err)
		return r.table
	}
	t.rev, t.old = rev, now.Add(tableFor)
	r.table = t
	return t
}

func (r *StoreSubjects) load() (*subjectTable, error) {
	t := &subjectTable{StoreRegister: r.People, full: map[string][]string{}, names: map[string][]string{},
		others: map[string][]string{}, woulds: map[string]Folder{}, folders: map[string]Folder{}, slugs: map[string]string{},
		operator: map[string]bool{}, subjects: map[[2]string]string{}, owners: map[[3]string]string{}}
	var err error
	if t.aliases, err = r.DB.PersonAliasKeys(); err != nil {
		return nil, err
	}
	people, err := r.DB.ListPeople()
	if err != nil {
		return nil, err
	}
	known, err := r.DB.Subjects()
	if err != nil {
		return nil, err
	}
	operator := append([]string{"operator", "the operator"}, r.Operator...)
	byID, theirs := map[string]store.Person{}, map[string]bool{}
	t.theirs = theirs
	for _, p := range people {
		byID[p.ID] = p
		if k := store.AliasKey(p.Name); k != "" {
			t.names[k] = append(t.names[k], p.ID)
		}
		if p.Role != "operator" {
			if k := store.AliasKey(p.Name); k != "" {
				t.full[k] = append(t.full[k], p.ID)
			}
			continue
		}
		theirs[p.ID] = true
		handles, err := r.DB.PersonHandles(p.ID)
		if err != nil {
			return nil, err
		}
		operator = append(operator, p.Name)
		for _, h := range handles {
			operator = append(operator, h.ID)
		}
	}
	aliases := maps.Clone(t.aliases)
	for k, ids := range t.aliases {
		for _, id := range ids {
			if !slices.Contains(t.names[k], id) {
				t.names[k] = append(t.names[k], id)
			}
		}
		others := slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return theirs[id] })
		if len(others) < len(ids) {
			operator = append(operator, k)
		}
		t.aliases[k] = others
	}
	for k, ids := range t.names {
		if ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return theirs[id] }); len(ids) > 0 {
			t.others[k] = ids
		}
	}
	t.known, t.knownOthers = indexNames(t.names, t.aliases), indexNames(t.others, nil)
	t.before, t.beforeOthers = indexAsBefore(t.names, t.aliases), indexAsBefore(t.others, nil)
	t.all = t.known
	t.all.aliases = aliases
	for _, n := range operator {
		if k := store.AliasKey(n); k != "" {
			t.operator[k] = true
		}
	}
	for _, s := range known {
		if s.Type == SubjectPerson {
			if p, ok := byID[s.ID]; ok && !theirs[s.ID] {
				t.folders[s.ID] = Folder{Slug: s.Slug, Name: p.Name, Names: s.Names, Companies: p.Companies}
				t.slugs[s.Slug] = s.ID
			}
			continue
		}
		for _, n := range s.Names {
			at := [2]string{s.Type, store.AliasKey(n)}
			if other, taken := t.subjects[at]; taken && other != s.Slug {
				t.subjects[at] = "" // never one of two by a guess
				continue
			}
			t.subjects[at] = s.Slug
		}
	}
	return t, nil
}

// Named, Names, Owner, Would and BySlug are what a person is resolved by, as
// StoreRegister answers them.
func (t *subjectTable) Named(name string) []string {
	key := store.AliasKey(name)
	if key == "" {
		return nil
	}
	return peopleNamed(key, t.aliases, t.full[key])
}

func (t *subjectTable) Owner(channel, account, handle string) (string, bool) {
	at := [3]string{channel, account, handle}
	t.mu.Lock()
	id, asked := t.owners[at]
	t.mu.Unlock()
	if !asked {
		id, _ = t.StoreRegister.Owner(channel, account, handle)
		t.mu.Lock()
		t.owners[at] = id
		t.mu.Unlock()
	}
	return id, id != ""
}

func (t *subjectTable) Names() map[string][]string { return t.names }

// Aliases is every alias of people but the operator.
func (t *subjectTable) Aliases() map[string][]string { return t.aliases }

func (t *subjectTable) index() nameIndex { return t.known }

// Would is the folder a person has, or would be given: a record gives none.
func (t *subjectTable) Would(id string) (Folder, bool) {
	if f, ok := t.folders[id]; ok {
		return f, true
	}
	t.mu.Lock()
	f, asked := t.woulds[id]
	t.mu.Unlock()
	if !asked {
		f, _ = t.StoreRegister.Would(id)
		t.mu.Lock()
		t.woulds[id] = f
		t.mu.Unlock()
	}
	return f, f.Slug != ""
}

func (t *subjectTable) BySlug(slug string) (Folder, bool) {
	f, ok := t.folders[t.slugs[slug]]
	return f, ok
}

// Slug is the slug of the one subject of a type a name names.
func (r *StoreSubjects) Slug(typ, name string) (string, bool) {
	if typ == SubjectPerson {
		return r.Person(MemoryEntry{}, name)
	}
	t := r.names()
	if t == nil {
		return "", false
	}
	slug := t.subjects[[2]string{typ, store.AliasKey(name)}]
	return slug, slug != ""
}

// Person is the person a note is about: the operator, or whose folder it
// would go to. A note that names nobody is about who wrote it only where place
// would file it with them, and about the operator when they say of themselves
// what they prefer. A name that may be anybody's where it was said names nobody
// (namesNobody).
func (r *StoreSubjects) Person(e MemoryEntry, name string) (string, bool) {
	t := r.names()
	if t == nil {
		return "", false
	}
	if name == "" {
		cat := strings.ToLower(strings.TrimSpace(e.Category))
		switch {
		case linkedOnly[cat] || subjectTag(e) != "":
			return "", false
		case operatorsOwn[cat]:
			return store.OperatorSlug, e.Source.Operator
		}
	}
	// Not on: folders are worked out, never given.
	p, others := &peopleDirs{reg: t, asBefore: !r.folders.Load()}, t.knownOthers
	if p.asBefore {
		others = t.beforeOthers
	}
	if p.namesNobody(e, name) {
		return "", false
	}
	f, ok, known := p.whose(e, name, p.sender(e.Source), p.other(e.Source))
	if t.operators(name) {
		// Somebody else of the same name, or first name, and it names neither.
		key := store.AliasKey(name)
		return store.OperatorSlug, !known && len(t.Named(key)) == 0 && !others.firstOfOthers(key, "")
	}
	return f.Slug, ok && f.Slug != store.OperatorSlug
}

// operators reports a name or login of the operator.
func (t *subjectTable) operators(name string) bool {
	if t == nil {
		return false
	}
	key := store.AliasKey(name)
	return key != "" && (t.operator[key] || t.operator[bareName(key)])
}

// saysOperator reports a text plainly about the operator, whom key may name: one
// that opens with I and does not say key ("I met Quinn"), or that has "the
// operator" or a name of theirs of several words.
func (t *subjectTable) saysOperator(text, key string) bool {
	said := " " + store.AliasKey(text) + " "
	if strings.HasPrefix(said, " i ") && !strings.Contains(said, " "+key+" ") {
		return true
	}
	for name := range t.operator {
		if strings.Contains(name, " ") && strings.Contains(said, " "+name+" ") {
			return true
		}
	}
	return false
}

// Unresolved counts a name that is no known subject.
func (r *StoreSubjects) Unresolved(typ, name, path string, at time.Time) {
	if err := r.DB.CountUnresolvedSubject(typ, name, path, at); err != nil {
		r.fail("could not count a name", err)
	}
}

// Seeded is what a pass of Seed found.
type Seeded struct {
	Companies, Projects int // made now
	// Boundaries are those of the work map no company has the name of: the
	// operator's private life, or a company nobody has said is one.
	Boundaries int
}

// Seed gives a slug to every company and project KARMAX already knows of:
// companies from the organisation's profile and the directory of people,
// projects from the repositories in repos (owner/repo, as configured) and
// those the record of work holds pull requests of. A boundary alone makes no
// company. What has a slug already is left as it is, so a name taken away from
// it stays away.
func (r *StoreSubjects) Seed(ctx context.Context, repos []string) (out Seeded, err error) {
	orgs, err := r.DB.OrgNames()
	if err != nil {
		return out, err
	}
	companies, err := r.DB.CompanyNames()
	if err != nil {
		return out, err
	}
	seen, err := r.DB.PullRequestRepos()
	if err != nil {
		return out, err
	}
	for _, org := range slices.Sorted(maps.Keys(orgs)) {
		names := []string{org, orgs[org]}
		if org == store.DefaultOrg {
			names = names[1:]
		}
		if err := r.seedCompany(ctx, &out, names...); err != nil {
			return out, err
		}
	}
	for _, name := range companies {
		if err := r.seedCompany(ctx, &out, name); err != nil {
			return out, err
		}
	}
	for _, repo := range append(seen, repos...) {
		if err := r.seedProject(ctx, &out, repo); err != nil {
			return out, err
		}
	}
	out.Boundaries, err = r.unnamedBoundaries()
	return out, err
}

// unnamedBoundaries counts the boundaries of the work map no company is named
// as. KARMAX's own and those that stand for "unknown" are not counted.
func (r *StoreSubjects) unnamedBoundaries() (int, error) {
	var rows []store.WorkMapRow
	err := r.DB.WorkRead(func(t *store.WorkTx) (err error) {
		rows, err = t.MapRows()
		return err
	})
	if err != nil {
		return 0, err
	}
	asked, n := map[string]bool{"": true, work.SelfBoundary: true}, 0
	for _, row := range rows {
		b := row.Boundary
		if asked[b] || work.IsIsland(b) {
			continue
		}
		asked[b] = true
		ids, err := r.DB.SubjectsByAlias(SubjectCompany, b)
		if err != nil {
			return 0, err
		}
		if len(ids) == 0 {
			n++
		}
	}
	return n, nil
}

// seedCompany makes a company with the names, unless one has any of them.
func (r *StoreSubjects) seedCompany(ctx context.Context, out *Seeded, names ...string) error {
	for _, n := range names {
		if ids, err := r.DB.SubjectsByAlias(SubjectCompany, n); err != nil || len(ids) > 0 {
			return err
		}
	}
	id, _ := SubjectID(SubjectCompany, names[0])
	return r.seed(ctx, &out.Companies, SubjectCompany, id, names[0], names...)
}

// seedProject makes a repository a project, by its name and its full name.
// Two repositories of one name are two projects, which the name alone does
// not tell apart.
func (r *StoreSubjects) seedProject(ctx context.Context, out *Seeded, repo string) error {
	if !strings.Contains(strings.Trim(repo, "/ "), "/") || strings.ContainsAny(repo, `*?[\`) {
		return nil
	}
	id, names := SubjectID(SubjectProject, repo)
	return r.seed(ctx, &out.Projects, SubjectProject, id, names[0], names...)
}

// SubjectID is the id a subject of a type is kept under when it is first named
// name, and the names it has by that, the first of which its slug is made of.
// A repository (owner/repo) is a project of both names. Empty when name has no
// letter or digit.
func SubjectID(typ, name string) (id string, names []string) {
	name = strings.TrimSpace(name)
	if i := strings.LastIndexByte(name, '/'); typ == SubjectProject && i > 0 && store.AliasKey(name[i+1:]) != "" {
		repo := strings.ToLower(name)
		return repo, []string{repo[i+1:], repo}
	}
	return strings.ReplaceAll(store.AliasKey(name), " ", "-"), []string{name}
}

func (r *StoreSubjects) seed(ctx context.Context, made *int, typ, id, base string, names ...string) error {
	if err := ctx.Err(); err != nil || store.AliasKey(base) == "" {
		return err
	}
	// Slug and names in one go: a pass cut off between them would leave a
	// subject no name finds, which looks like one whose names were taken away.
	did, err := r.DB.MakeSubject(typ, id, base, names...)
	if did {
		*made++
	}
	return err
}
