package memory

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/work"
	"go.uber.org/zap"
)

// StoreSubjects is the register of subjects in the store: people as their
// folders know them, and the rest from the same tables by type.
type StoreSubjects struct {
	DB     *store.Store
	People Register
	Log    *zap.Logger
}

func (r StoreSubjects) fail(what string, err error) {
	if r.Log != nil {
		r.Log.Warn("memory: subjects: "+what, zap.Error(err))
	}
}

// Slug is the slug of the one subject of a type a name names.
func (r StoreSubjects) Slug(typ, name string) (string, bool) {
	if typ == SubjectPerson {
		return r.Person(MemoryEntry{}, name)
	}
	ids, err := r.DB.SubjectsByAlias(typ, name)
	if err != nil {
		r.fail("could not read names", err)
		return "", false
	}
	if len(ids) != 1 {
		return "", false // never one of two by a guess
	}
	slug, ok, err := r.DB.SubjectSlug(typ, ids[0])
	if err != nil {
		r.fail("could not read a slug", err)
		return "", false
	}
	return slug, ok
}

// Person is the folder of the person a note is about. A note that names
// nobody is about who wrote it only where place would file it with them.
func (r StoreSubjects) Person(e MemoryEntry, name string) (string, bool) {
	if r.People == nil {
		return "", false
	}
	if cat := strings.ToLower(strings.TrimSpace(e.Category)); name == "" && (operatorsOwn[cat] || linkedOnly[cat] || subjectTag(e) != "") {
		return "", false
	}
	p := &peopleDirs{reg: r.People}
	f, ok := p.resolve(e, name, p.sender(e.Source))
	return f.Slug, ok
}

// Unresolved counts a name that is no known subject.
func (r StoreSubjects) Unresolved(typ, name, path string, at time.Time) {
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
func (r StoreSubjects) Seed(ctx context.Context, repos []string) (out Seeded, err error) {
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
func (r StoreSubjects) unnamedBoundaries() (int, error) {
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
func (r StoreSubjects) seedCompany(ctx context.Context, out *Seeded, names ...string) error {
	for _, n := range names {
		if ids, err := r.DB.SubjectsByAlias(SubjectCompany, n); err != nil || len(ids) > 0 {
			return err
		}
	}
	id := strings.ReplaceAll(store.AliasKey(names[0]), " ", "-")
	return r.seed(ctx, &out.Companies, SubjectCompany, id, names[0], names...)
}

// seedProject makes a repository a project, by its name and its full name.
// Two repositories of one name are two projects, which the name alone does
// not tell apart.
func (r StoreSubjects) seedProject(ctx context.Context, out *Seeded, repo string) error {
	repo = strings.ToLower(strings.TrimSpace(repo))
	i := strings.LastIndexByte(repo, '/')
	if i <= 0 || strings.ContainsAny(repo, `*?[\`) {
		return nil
	}
	return r.seed(ctx, &out.Projects, SubjectProject, repo, repo[i+1:], repo[i+1:], repo)
}

func (r StoreSubjects) seed(ctx context.Context, made *int, typ, id, base string, names ...string) error {
	if err := ctx.Err(); err != nil || store.AliasKey(base) == "" {
		return err
	}
	if _, has, err := r.DB.SubjectSlug(typ, id); err != nil || has {
		return err
	}
	if _, err := r.DB.GiveSubjectSlug(typ, id, base); err != nil {
		return err
	}
	*made++
	for _, n := range names {
		if store.AliasKey(n) == "" {
			continue
		}
		if err := r.DB.AddSubjectAlias(typ, id, n); err != nil {
			return err
		}
	}
	return nil
}
