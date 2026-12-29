package views

import (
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
	"syscall"
	"testing"
	"testing/synctest"
	"time"
)

func openStore(t testing.TB, dir string) *Store {
	t.Helper()
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func draft(id, words string) Draft {
	return Draft{ID: id, Title: "A " + id, Icon: "page", HTML: "<p>" + words + "</p>", CSS: "p{color:red}", Note: "why"}
}

func save(t testing.TB, s *Store, d Draft) View {
	t.Helper()
	v, err := s.Save(d, "ada")
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func revision(s *Store) string { rev, _ := s.List(); return rev }

func TestSaveGetListRemove(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "views")
	s := openStore(t, dir)
	empty := revision(s)
	save(t, s, draft("trip", "one"))
	v := save(t, s, draft("trip", "two"))
	save(t, s, draft("day", "x"))
	if v.Version != 2 || v.UpdatedBy != "ada" || v.Bytes != len("<p>two</p>")+len("p{color:red}") || v.UpdatedAt.IsZero() {
		t.Errorf("saved as %+v", v)
	}
	p, err := s.Get("trip")
	if err != nil || p.View != v || p.HTML != "<p>two</p>" || p.CSS != "p{color:red}" {
		t.Errorf("got %+v, %v", p, err)
	}
	rev, all := s.List()
	if len(all) != 2 || all[0].ID != "day" || all[1] != v {
		t.Errorf("the list is %+v", all)
	}

	// After a restart everything is as it was, the revision too.
	again := openStore(t, dir)
	if r, a := again.List(); r != rev || !slices.Equal(a, all) {
		t.Errorf("after a restart: %s %+v, before %s %+v", r, a, rev, all)
	}

	if err := s.Remove("trip"); err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("day"); err != nil {
		t.Fatal(err)
	}
	if got := revision(s); got != empty {
		t.Errorf("the revision of nothing is %s and %s", empty, got)
	}
	if _, err := s.Get("trip"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a removed view: %v", err)
	}
	if err := s.Remove("trip"); !errors.Is(err, ErrNotFound) {
		t.Errorf("removed twice: %v", err)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "trip", "[0-9]*")); len(left) != 0 {
		t.Errorf("%v stayed after the removal", left)
	}
	// An app that kept version 2 has to see that this is another view.
	again = openStore(t, dir)
	if _, err := again.Get("trip"); !errors.Is(err, ErrNotFound) {
		t.Errorf("a removed view came back after a restart: %v", err)
	}
	if v := save(t, again, draft("trip", "new")); v.Version != 3 {
		t.Errorf("a new view of the old name has version %d, want 3", v.Version)
	}
}

// A power cut between the note of a removal and the last deleted file.
func TestARemovalCutShortHolds(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	save(t, s, draft("a", "one"))
	kept, err := os.ReadFile(filepath.Join(dir, "a", "1.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Remove("a"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a", "1.json"), kept, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openStore(t, dir).Get("a"); !errors.Is(err, ErrNotFound) {
		t.Errorf("it came back: %v", err)
	}
}

func TestVersionsAndRestore(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	for i := range 13 {
		save(t, s, draft("a", fmt.Sprint("text ", i+1)))
	}
	files, _ := filepath.Glob(filepath.Join(dir, "a", "*"))
	if len(files) != MaxVersions {
		t.Errorf("%d files are kept: %v", len(files), files)
	}
	v, err := s.Save(Draft{ID: "a", Restore: 5}, "grace")
	if err != nil {
		t.Fatal(err)
	}
	p, err := s.Get("a")
	if err != nil || v.Version != 14 || p.HTML != "<p>text 5</p>" || p.UpdatedBy != "grace" || p.Note != "Version 5 again" {
		t.Errorf("restored as %+v, %v", p, err)
	}
	for name, d := range map[string]Draft{
		"a version long gone": {ID: "a", Restore: 1},
		"one never made":      {ID: "a", Restore: 99},
		"one below zero":      {ID: "a", Restore: -1},
		"of no view":          {ID: "b", Restore: 1},
		"with html as well":   {ID: "a", Restore: 9, HTML: "<p>x</p>"},
	} {
		if _, err := s.Save(d, "ada"); err == nil {
			t.Errorf("restore %s: it was done", name)
		}
	}
	if p, _ := s.Get("a"); p.Version != 14 {
		t.Errorf("a refused restore left version %d", p.Version)
	}
}

func TestNamesStayInTheFolder(t *testing.T) {
	base := t.TempDir()
	dir := filepath.Join(base, "views")
	s := openStore(t, dir)
	for _, id := range []string{"", ".", "..", "../a", "a/../../b", "/etc", "a/b", `a\b`, "A", "a.b", "-a", "a\x00", "a\n", "ä", strings.Repeat("a", 41), "%2e%2e", ".new"} {
		if _, err := s.Save(draft(id, "x"), "ada"); err == nil {
			t.Errorf("a view was saved as %q", id)
		}
		if _, err := s.Get(id); !errors.Is(err, ErrNotFound) {
			t.Errorf("get %q: %v", id, err)
		}
		if err := s.Remove(id); err == nil {
			t.Errorf("%q was removed", id)
		}
	}
	// A link where a view's folder would be leads nowhere either.
	outside := filepath.Join(base, "outside")
	if err := os.Mkdir(outside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(draft("link", "x"), "ada"); err == nil {
		t.Error("a view was saved through a link")
	}
	if left, _ := os.ReadDir(outside); len(left) != 0 {
		t.Errorf("%v was written outside", left)
	}
	if left, _ := os.ReadDir(base); len(left) != 2 {
		t.Errorf("beside the folder there is %v", left)
	}
}

func TestSaveRefusesWhatIsNotAView(t *testing.T) {
	s := openStore(t, t.TempDir())
	for name, c := range map[string]struct {
		change func(*Draft)
		says   string
	}{
		"no title":        {func(d *Draft) { d.Title = " " }, "title: it is missing"},
		"long title":      {func(d *Draft) { d.Title = strings.Repeat("ü", 61) }, "61 letters"},
		"title of lines":  {func(d *Draft) { d.Title = "a\nb" }, "one line"},
		"title turned":    {func(d *Draft) { d.Title = "a\u202Eb" }, "U+202E"},
		"long note":       {func(d *Draft) { d.Note = strings.Repeat("a", 201) }, "note: it has 201"},
		"icon of its own": {func(d *Draft) { d.Icon = "skull" }, "icon: \"skull\" is not one of the icons: page, calendar"},
		"script":          {func(d *Draft) { d.HTML = "<script>x</script>" }, "<script>"},
	} {
		d := draft("a", "x")
		c.change(&d)
		if _, err := s.Save(d, "ada"); err == nil || !strings.Contains(err.Error(), c.says) {
			t.Errorf("%s: %v", name, err)
		}
	}
	d := draft("a", "x")
	d.Icon, d.HTML = "skull", "<script>x</script>"
	if _, err := s.Save(d, "ada"); err == nil || !strings.Contains(err.Error(), "icon") || !strings.Contains(err.Error(), "<script>") {
		t.Errorf("not all of it was said: %v", err)
	}
	d = draft("a", "x")
	d.Title = strings.Repeat("ü", 60)
	save(t, s, d)
}

func TestFiftyViewsAreTheMost(t *testing.T) {
	s := openStore(t, t.TempDir())
	for i := range MaxViews {
		save(t, s, draft(fmt.Sprint("v", i), "x"))
	}
	if _, err := s.Save(draft("more", "x"), "ada"); err == nil || !strings.Contains(err.Error(), "50 views") {
		t.Errorf("one more: %v", err)
	}
	save(t, s, draft("v7", "replaced"))
	if err := s.Remove("v7"); err != nil {
		t.Fatal(err)
	}
	save(t, s, draft("more", "x"))
}

// Two sessions save at once: every save gets a number of its own, and the
// last one is what is shown.
func TestTwoSaversAtOnce(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	var wg sync.WaitGroup
	var mu sync.Mutex
	texts := map[int]string{}
	for _, who := range []string{"ada", "grace"} {
		wg.Go(func() {
			for i := range 20 {
				words := fmt.Sprint(who, " ", i)
				v, err := s.Save(draft("a", words), who)
				if err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				if texts[v.Version] != "" {
					t.Errorf("version %d was given twice", v.Version)
				}
				texts[v.Version] = "<p>" + words + "</p>"
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	p, err := s.Get("a")
	if err != nil || p.Version != 40 || p.HTML != texts[40] {
		t.Errorf("shown is %d %q, %v; want 40 %q", p.Version, p.HTML, err, texts[40])
	}
	if again, err := openStore(t, dir).Get("a"); err != nil || again != p {
		t.Errorf("on disk is %+v, %v", again.View, err)
	}
}

// A reader never sees half a view, nor the html of one version with the css of
// another, however fast it is replaced.
func TestReaderWhileAViewIsReplaced(t *testing.T) {
	s := openStore(t, t.TempDir())
	big := strings.Repeat("a ", 20000)
	put := func(i int) {
		save(t, s, Draft{ID: "a", Title: "A", Icon: "page", HTML: fmt.Sprintf("<p>%s%d</p>", big, i), CSS: fmt.Sprintf("p{order:%d}", i)})
	}
	put(1)
	done := make(chan struct{})
	var wg sync.WaitGroup
	for range 2 {
		wg.Go(func() {
			for {
				p, err := s.Get("a")
				if err != nil {
					t.Error(err)
					return
				}
				if want := fmt.Sprint(p.Version); p.HTML != "<p>"+big+want+"</p>" || p.CSS != "p{order:"+want+"}" {
					t.Errorf("version %d is not whole", p.Version)
					return
				}
				select {
				case <-done:
					return
				default:
				}
			}
		})
	}
	for i := range 60 {
		put(i + 2)
	}
	close(done)
	wg.Wait()
}

func TestFullDisk(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	first := save(t, s, draft("a", "one"))
	rev := revision(s)
	whole := s.write
	s.write = func(w io.Writer, b []byte) error {
		_, _ = w.Write(b[:len(b)/2])
		return syscall.ENOSPC
	}
	if _, err := s.Save(draft("a", "two"), "ada"); !errors.Is(err, syscall.ENOSPC) || !strings.Contains(err.Error(), "what was there before still is") {
		t.Errorf("a save on a full disk: %v", err)
	}
	if _, err := s.Save(draft("b", "two"), "ada"); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("a new view on a full disk: %v", err)
	}
	if err := s.Remove("a"); !errors.Is(err, syscall.ENOSPC) {
		t.Errorf("a removal on a full disk: %v", err)
	}
	for _, st := range []*Store{s, openStore(t, dir)} {
		if p, err := st.Get("a"); err != nil || p.View != first || p.HTML != "<p>one</p>" {
			t.Errorf("after it there is %+v, %v", p, err)
		}
		if r, all := st.List(); r != rev || len(all) != 1 {
			t.Errorf("the list changed: %+v", all)
		}
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*", ".new")); len(left) != 0 {
		t.Errorf("%v was left", left)
	}
	s.write = whole
	if v := save(t, s, draft("a", "two")); v.Version != 2 {
		t.Errorf("with room again it is version %d", v.Version)
	}
}

// The folder is open to every session with a shell. What one writes there by
// hand is checked as well, and a damaged file costs one version only.
func TestWhatIsOnDiskIsCheckedAgain(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	save(t, s, draft("a", "one"))
	v := save(t, s, draft("a", "two"))
	name := filepath.Join(dir, "a", "2.json")
	b, err := json.Marshal(Page{v, "<script>x</script>", ""})
	if err != nil {
		t.Fatal(err)
	}
	for what, content := range map[string][]byte{"a script": b, "half a file": b[:20], "nothing": nil,
		"another view": []byte(`{"id":"b","version":2,"title":"b","icon":"page","html":"<p>b</p>"}`)} {
		if err := os.WriteFile(name, content, 0o600); err != nil {
			t.Fatal(err)
		}
		if p, err := s.Get("a"); err == nil {
			t.Errorf("%s was given out: %+v", what, p)
		}
		again := openStore(t, dir)
		if p, err := again.Get("a"); err != nil || p.HTML != "<p>one</p>" {
			t.Errorf("%s: after a restart there is %+v, %v", what, p, err)
		}
	}
	if v := save(t, openStore(t, dir), draft("a", "three")); v.Version != 3 {
		t.Errorf("the next version is %d", v.Version)
	}
}

func TestWait(t *testing.T) {
	dir := t.TempDir()
	synctest.Test(t, func(t *testing.T) {
		s, err := Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		s.Wait(t.Context(), "another") // returns at once
		back := make(chan struct{})
		rev := revision(s)
		go func() { s.Wait(context.Background(), rev); close(back) }()
		synctest.Wait()
		select {
		case <-back:
			t.Fatal("it did not wait")
		default:
		}
		save(t, s, draft("a", "x"))
		<-back

		ctx, cancel := context.WithTimeout(t.Context(), 25*time.Second)
		defer cancel()
		start := time.Now()
		s.Wait(ctx, revision(s))
		if took := time.Since(start); took != 25*time.Second {
			t.Errorf("with no change it waited %s", took)
		}
	})
}

func TestIcons(t *testing.T) {
	if len(Icons) != 40 || len(slices.Compact(slices.Sorted(slices.Values(Icons)))) != 40 {
		t.Errorf("there are %d icons, and they have to be 40 different ones", len(Icons))
	}
}

// A caller marked with OnlyOwn makes a few views and changes those alone.
func TestOnlyOwn(t *testing.T) {
	s := openStore(t, t.TempDir())
	save(t, s, draft("plan", "x"))
	was, _ := s.Get("plan")
	own := func(id, words string) Draft { d := draft(id, words); d.OnlyOwn = true; return d }
	for _, d := range []Draft{own("plan", "y"), {ID: "plan", Restore: 1, OnlyOwn: true}} {
		if _, err := s.Save(d, "grace"); err == nil || !strings.Contains(err.Error(), "last saved by somebody else") {
			t.Errorf("another's view: %v", err)
		}
	}
	if now, _ := s.Get("plan"); now != was {
		t.Errorf("the view is now %+v", now)
	}
	for i := range MaxNarrow {
		if _, err := s.Save(own(fmt.Sprint("v", i), "x"), fmt.Sprint("session ", i)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.Save(own("more", "x"), "session 0"); err == nil || !strings.Contains(err.Error(), "have 10 views") {
		t.Errorf("one more than its share: %v", err)
	}
	for _, d := range []Draft{own("v0", "again"), {ID: "v0", Restore: 1, OnlyOwn: true}} {
		if _, err := s.Save(d, "session 0"); err != nil {
			t.Errorf("its own view: %v", err)
		}
	}
	// The share is of the places, so it is free again when another takes a view over.
	save(t, s, draft("v0", "mine now"))
	if _, err := s.Save(own("v0", "x"), "session 0"); err == nil {
		t.Error("it changed a view that another saved last")
	}
	if _, err := s.Save(own("more", "x"), "session 0"); err != nil {
		t.Error(err)
	}
	save(t, s, draft("others", "x"))
}

// The share holds over a restart.
func TestTheShareIsKept(t *testing.T) {
	dir := t.TempDir()
	s := openStore(t, dir)
	for i := range MaxNarrow {
		d := draft(fmt.Sprint("v", i), "x")
		d.OnlyOwn = true
		if _, err := s.Save(d, "grace"); err != nil {
			t.Fatal(err)
		}
	}
	s.Close()
	d := draft("more", "x")
	d.OnlyOwn = true
	if _, err := openStore(t, dir).Save(d, "grace"); err == nil {
		t.Error("one more than its share was saved after a restart")
	}
}
