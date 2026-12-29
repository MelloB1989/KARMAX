package views

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// ErrNotFound is for a view, or a version of one, that is not kept.
var ErrNotFound = errors.New("there is no such view")

var validID = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// Store keeps the views in one folder, a folder for each view and in it a file
// for each version. A file is written beside its place and moved there when it
// is whole, so a reader finds a version or does not, and never half of one.
// All of it goes through an os.Root: no name and no link leads out of the
// folder.
type Store struct {
	root *os.Root
	now  func() time.Time
	// write puts a file's bytes down; a test makes it fail as a full disk does.
	write func(io.Writer, []byte) error

	saving sync.Mutex // held for a whole save or removal

	mu      sync.RWMutex
	views   map[string]View
	rev     string
	changed chan struct{} // closed at the next change
}

// removed stands in a view's folder once it was removed: versions up to Last
// are gone, and a new view of the same name goes on after them.
type removed struct {
	Last int `json:"last"`
}

const removedFile = "removed.json"

// Open reads what is kept in dir, and makes dir when it is not there.
func Open(dir string) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("views: %w", err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, fmt.Errorf("views: %w", err)
	}
	s := &Store{root: root, now: time.Now, views: map[string]View{}, changed: make(chan struct{}),
		write: func(w io.Writer, b []byte) error { _, err := w.Write(b); return err }}
	dirs, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		root.Close()
		return nil, fmt.Errorf("views: %w", err)
	}
	for _, d := range dirs {
		if !d.IsDir() || !validID.MatchString(d.Name()) {
			continue
		}
		// The newest version that can be read is the one shown: a damaged file
		// takes away one version and not the view.
		versions, _, err := s.versions(d.Name())
		if err != nil {
			continue
		}
		for _, v := range slices.Backward(versions) {
			if p, err := s.read(d.Name(), v); err == nil {
				s.views[p.ID] = p.View
				break
			}
		}
	}
	s.rev = revOf(s.views)
	return s, nil
}

// Close lets go of the folder.
func (s *Store) Close() error { return s.root.Close() }

func file(id string, version int) string { return path.Join(id, strconv.Itoa(version)+".json") }

// versions are the versions kept of a view, oldest first, and the last number
// one ever had.
func (s *Store) versions(id string) (kept []int, last int, err error) {
	files, err := fs.ReadDir(s.root.FS(), id)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	var gone removed
	if b, err := s.root.ReadFile(path.Join(id, removedFile)); err == nil {
		if err := json.Unmarshal(b, &gone); err != nil {
			return nil, 0, fmt.Errorf("%s of %s: %w", removedFile, id, err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, 0, err
	}
	last = gone.Last
	for _, f := range files {
		name, isJSON := strings.CutSuffix(f.Name(), ".json")
		if v, err := strconv.Atoi(name); isJSON && err == nil && v > gone.Last && file(id, v) == path.Join(id, f.Name()) {
			kept = append(kept, v)
			last = max(last, v)
		}
	}
	slices.Sort(kept)
	return kept, last, nil
}

// read gives one version. It is checked again: the file may have been written
// by something else than Save, or before the check knew what it knows now.
func (s *Store) read(id string, version int) (Page, error) {
	f, err := s.root.Open(file(id, version))
	if err != nil {
		return Page{}, err
	}
	defer f.Close()
	var p Page
	if err := json.NewDecoder(io.LimitReader(f, 8*(MaxHTML+MaxCSS))).Decode(&p); err != nil {
		return Page{}, err
	}
	if p.ID != id || p.Version != version {
		return Page{}, fmt.Errorf("version %d of %s says it is version %d of %s", version, id, p.Version, short(p.ID))
	}
	if err := checkAbout(p.Title, p.Icon, p.Note); err != nil {
		return Page{}, err
	}
	if err := Check(p.HTML, p.CSS); err != nil {
		return Page{}, err
	}
	p.Bytes = len(p.HTML) + len(p.CSS)
	return p, nil
}

func revOf(all map[string]View) string {
	b, _ := json.Marshal(sorted(all))
	return hash(b)
}

func hash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func sorted(all map[string]View) []View {
	out := make([]View, 0, len(all))
	for _, v := range all {
		out = append(out, v)
	}
	slices.SortFunc(out, func(a, b View) int { return strings.Compare(a.ID, b.ID) })
	return out
}

// List gives the views by id, and the revision of the list: it changes when,
// and only when, the list does, and is the same after a restart.
func (s *Store) List() (rev string, all []View) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.rev, sorted(s.views)
}

// Get gives a view as it is now. It holds the list while it reads: a version
// is deleted only once the list has another, so its file cannot go meanwhile.
func (s *Store) Get(id string) (Page, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	v, ok := s.views[id]
	if !ok {
		return Page{}, ErrNotFound
	}
	p, err := s.read(id, v.Version)
	if err != nil {
		return Page{}, fmt.Errorf("version %d of the view %s cannot be shown: %w", v.Version, id, err)
	}
	return p, nil
}

// Wait returns when the list is another than since, or when ctx is done.
func (s *Store) Wait(ctx context.Context, since string) {
	for {
		s.mu.RLock()
		rev, changed := s.rev, s.changed
		s.mu.RUnlock()
		if rev != since {
			return
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return
		}
	}
}

// Draft is a view as a session gives it.
type Draft struct {
	ID, Title, Icon, HTML, CSS, Note string
	// Restore, when it is not 0, brings that version back as a new one, and
	// nothing else is given but the id and a note.
	Restore int
	// OnlyOwn is for a caller that may make views, no more than MaxNarrow of
	// them, and change those last saved under its own name.
	OnlyOwn bool
}

func checkAbout(title, icon, note string) error {
	r := &Refusal{}
	oneLine := func(what, s string, most int) {
		if n := utf8.RuneCountInString(s); n > most {
			r.add(what, "it has %d letters, and %d is the most.", n, most)
		} else if strings.ContainsAny(s, "\r\n\t") {
			r.add(what, "it has to be one line.")
		} else {
			checkLetters(r, what, s)
		}
	}
	if strings.TrimSpace(title) == "" {
		r.add("title", "it is missing; give 1 to %d letters.", maxTitle)
	}
	oneLine("title", title, maxTitle)
	oneLine("note", note, maxNote)
	if !slices.Contains(Icons, icon) {
		r.add("icon", "%q is not one of the icons: %s.", short(icon), strings.Join(Icons, ", "))
	}
	return r.err()
}

func checkID(id string) error {
	if !validID.MatchString(id) {
		return &Refusal{Reasons: []string{fmt.Sprintf("id: %q is not one; take 1 to 40 small letters, digits and -, with no - first.", short(id))}}
	}
	return nil
}

// Save checks a draft and keeps it as the newest version. by is what the
// daemon knows of who saves it.
func (s *Store) Save(d Draft, by string) (View, error) {
	d.Title, d.Note = strings.TrimSpace(d.Title), strings.TrimSpace(d.Note)
	if err := checkID(d.ID); err != nil {
		return View{}, err
	}
	if d.Restore != 0 {
		if d.HTML != "" || d.CSS != "" || d.Title != "" || d.Icon != "" {
			return View{}, &Refusal{Reasons: []string{"restore: give only the id and the version, and a note if you like."}}
		}
	} else {
		about, page := checkAbout(d.Title, d.Icon, d.Note), Check(d.HTML, d.CSS)
		if err := both(about, page); err != nil {
			return View{}, err
		}
	}

	s.saving.Lock()
	defer s.saving.Unlock()
	s.mu.RLock()
	old, exists := s.views[d.ID]
	count, narrow := len(s.views), 0
	for _, v := range s.views {
		if v.Narrow {
			narrow++
		}
	}
	s.mu.RUnlock()
	if exists && d.OnlyOwn && old.UpdatedBy != by {
		return View{}, fmt.Errorf("the view was not saved: %s was last saved by somebody else, and you may change only views you saved; take another id", d.ID)
	}

	if d.Restore != 0 {
		if !exists {
			return View{}, ErrNotFound
		}
		p, err := s.read(d.ID, d.Restore)
		if errors.Is(err, fs.ErrNotExist) {
			kept, _, _ := s.versions(d.ID)
			return View{}, fmt.Errorf("version %d of %s is not kept; there are %v: %w", d.Restore, d.ID, kept, ErrNotFound)
		}
		if err != nil {
			return View{}, fmt.Errorf("version %d of %s cannot be brought back: %w", d.Restore, d.ID, err)
		}
		if d.Note == "" {
			d.Note = fmt.Sprintf("Version %d again", d.Restore)
		}
		if err := checkAbout(p.Title, p.Icon, d.Note); err != nil {
			return View{}, err
		}
		d.Title, d.Icon, d.HTML, d.CSS = p.Title, p.Icon, p.HTML, p.CSS
	}
	if !exists && count >= MaxViews {
		return View{}, fmt.Errorf("the view was not saved: there are %d views, and that is the most; remove one, or replace one by its id", count)
	}

	if d.OnlyOwn && !old.Narrow && narrow >= MaxNarrow {
		return View{}, fmt.Errorf("the view was not saved: the sessions KARMAX started have %d views, and that is the most for them; replace one of yours by its id", narrow)
	}

	kept, last, err := s.versions(d.ID)
	if err != nil {
		return View{}, fmt.Errorf("the view was not saved: %w", err)
	}
	last = max(last, old.Version)
	v := View{ID: d.ID, Title: d.Title, Icon: d.Icon, Version: last + 1, UpdatedAt: s.now().UTC().Truncate(time.Second),
		UpdatedBy: by, Note: d.Note, Bytes: len(d.HTML) + len(d.CSS), Narrow: d.OnlyOwn}
	if err := s.put(d.ID, file(d.ID, v.Version), Page{v, d.HTML, d.CSS}); err != nil {
		return View{}, fmt.Errorf("the view was not saved, what was there before still is: %w", err)
	}
	s.set(func() { s.views[d.ID] = v })
	// Old versions go only now, when the new one is whole. One that cannot be
	// deleted is tried again at the next save.
	for len(kept) >= MaxVersions {
		_ = s.root.Remove(file(d.ID, kept[0]))
		kept = kept[1:]
	}
	return v, nil
}

// both joins two refusals to one.
func both(a, b error) error {
	var x, y *Refusal
	if errors.As(a, &x) && errors.As(b, &y) {
		return &Refusal{Reasons: append(x.Reasons, y.Reasons...), more: x.more || y.more}
	}
	if a != nil {
		return a
	}
	return b
}

// put writes v as json to name in the folder of id: whole, or not at all.
func (s *Store) put(id, name string, v any) (err error) {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if err := s.root.MkdirAll(id, 0o700); err != nil {
		return err
	}
	tmp := path.Join(id, ".new")
	_ = s.root.Remove(tmp) // of a save that was cut short
	f, err := s.root.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = s.root.Remove(tmp)
		}
	}()
	err = s.write(f, b)
	if err == nil {
		err = f.Sync()
	}
	if closed := f.Close(); err == nil {
		err = closed
	}
	if err != nil {
		return err
	}
	if err = s.root.Rename(tmp, name); err != nil {
		return err
	}
	// The name has to last through a power cut as well.
	if d, openErr := s.root.Open(id); openErr == nil {
		_ = d.Sync()
		d.Close()
	}
	return nil
}

func (s *Store) set(change func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	change()
	s.rev = revOf(s.views)
	close(s.changed)
	s.changed = make(chan struct{})
}

// Remove takes a view away with all its versions.
func (s *Store) Remove(id string) error {
	if err := checkID(id); err != nil {
		return err
	}
	s.saving.Lock()
	defer s.saving.Unlock()
	s.mu.RLock()
	old, ok := s.views[id]
	s.mu.RUnlock()
	if !ok {
		return ErrNotFound
	}
	kept, last, err := s.versions(id)
	if err != nil {
		return fmt.Errorf("the view was not removed: %w", err)
	}
	// This one file removes them all at once; the rest is tidying.
	if err := s.put(id, path.Join(id, removedFile), removed{max(last, old.Version)}); err != nil {
		return fmt.Errorf("the view was not removed: %w", err)
	}
	s.set(func() { delete(s.views, id) })
	for _, v := range kept {
		_ = s.root.Remove(file(id, v))
	}
	return nil
}
