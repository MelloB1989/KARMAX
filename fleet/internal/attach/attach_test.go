package attach

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/attach/fakes3"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

const png = "\x89PNG\r\n\x1a\n" + "made-up picture"

type rig struct {
	*Manager
	t      *testing.T
	s3     *fakes3.Server
	home   string
	alerts []string
	mu     sync.Mutex
	over   map[string]string // chat → "over", "stopped", "unknown"
	shErr  error
	now    time.Time
}

// newRig is a manager whose sessions are this very user's, with a home of their own.
func newRig(t *testing.T) *rig {
	t.Helper()
	db, err := ledger.Open(filepath.Join(t.TempDir(), "l.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	r := &rig{t: t, s3: fakes3.New(t), home: t.TempDir(), over: map[string]string{}, now: time.Now()}
	clock := func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.now }
	r.s3.Now = clock
	store := NewS3(fakes3.Bucket, fakes3.Region, r.s3.URL, func(context.Context) (Credentials, error) {
		return Credentials{ID: fakes3.ID, Secret: fakes3.Secret, Token: "made-up/token+="}, nil
	})
	store.Now = clock
	sh := func(ctx context.Context, in io.Reader, script string, args ...string) ([]byte, error) {
		if r.shErr != nil {
			return nil, r.shErr
		}
		cmd := exec.CommandContext(ctx, "sh", append([]string{"-c", script, "sh"}, args...)...)
		cmd.Env, cmd.Stdin = append(os.Environ(), "HOME="+r.home), in
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			err = fmt.Errorf("%w: %s", err, stderr.String())
		}
		return out, err
	}
	r.Manager = &Manager{DB: db, Store: store, Conf: Conf{Prefix: "some/prefix", MaxSession: 1 << 30, Limits: fleetapi.FileLimits{MaxBytes: 1000, MaxPerMessage: 3, Types: []string{"image/*", "text/plain", "application/pdf"}}},
		Log: t.Logf, Now: clock, URL: "http://127.0.0.1:1", Desk: func(string) Shell { return sh }, Agent: func(string) Shell { return sh },
		Alert: func(s string) { r.alerts = append(r.alerts, s) },
		Over: func(_ context.Context, p ledger.FilePlace) (bool, bool, error) {
			switch r.over[p.Chat] {
			case "over":
				return true, false, nil
			case "stopped":
				return false, true, nil
			case "unknown":
				return false, false, errors.New("the desk does not answer")
			}
			return false, false, nil
		}}
	t.Cleanup(func() {
		all, _ := db.FilePlaces()
		for _, p := range all {
			if laidDir.MatchString(p.Dir) {
				os.RemoveAll(p.Dir)
			}
		}
	})
	return r
}

func sumOf(b string) string { h := sha256.Sum256([]byte(b)); return hex.EncodeToString(h[:]) }

func (r *rig) announce(at At, name, typ, body string) (ledger.File, fleetapi.AttachPut) {
	r.t.Helper()
	put, err := r.New(r.t.Context(), "ram@example.com", at, fleetapi.FileNew{Name: name, Size: int64(len(body)), Type: typ, SHA256: sumOf(body)})
	if err != nil {
		r.t.Fatalf("%s: %v", name, err)
	}
	f, err := r.DB.File(put.ID)
	if err != nil {
		r.t.Fatal(err)
	}
	return f, put
}

func upload(t *testing.T, put fleetapi.FileRequest, body string) int {
	t.Helper()
	req, _ := http.NewRequest("PUT", put.URL, strings.NewReader(body))
	for k, v := range put.Headers {
		req.Header.Set(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

func (r *rig) file(at At, name, typ, body string) ledger.File {
	r.t.Helper()
	f, put := r.announce(at, name, typ, body)
	if code := upload(r.t, put.Put, body); code != 200 {
		r.t.Fatalf("PUT: %d", code)
	}
	if _, err := r.Done(r.t.Context(), f); err != nil {
		r.t.Fatal(err)
	}
	f.State = ledger.FileReady
	return f
}

func (r *rig) sent(at At, files []ledger.File) {
	r.t.Helper()
	if _, err := r.Sending(at, files); err != nil {
		r.t.Fatal(err)
	}
}

var desk = At{Chat: "chat-1", Of: "1", Kind: KindDesk}

// The example of AWS's own documentation of Signature Version 4 in a query.
func TestTheSignatureIsAWSs(t *testing.T) {
	q := presign(Credentials{ID: "AKIAIOSFODNN7EXAMPLE", Secret: "wJalrXUtnFEMI/K7MDENG/bPxRfiCYEXAMPLEKEY"}, "us-east-1", "GET", "examplebucket.s3.amazonaws.com", "/test.txt",
		nil, nil, time.Date(2013, 5, 24, 0, 0, 0, 0, time.UTC), 24*time.Hour)
	if !strings.HasSuffix(q, "&X-Amz-Signature=aeeed9bbccd4d02ee5c0109b86d86835f995330da4c265957d157751f604d404") {
		t.Error(q)
	}
}

func TestAFileGoesUpAndIsChecked(t *testing.T) {
	r := newRig(t)
	f, put := r.announce(desk, "holiday photo.png", "image/png", png)
	if strings.Contains(f.Key, "ram") || strings.Contains(f.Key, f.ID) || !strings.HasPrefix(f.Key, "some/prefix/"+r.now.UTC().Format("2006/01")+"/") || !strings.HasSuffix(f.Key, "/holiday_photo.png") {
		t.Errorf("key %s", f.Key)
	}
	if _, err := r.Done(t.Context(), f); !errors.Is(err, ErrNotThere) {
		t.Errorf("done before the upload: %v", err)
	}
	if _, err := r.Take("ram@example.com", desk, []string{f.ID}); !errors.Is(err, ErrNotThere) {
		t.Errorf("sent before the upload: %v", err)
	}
	for _, other := range []string{png + "x", strings.Repeat("y", len(png))} { // another size, another content
		if code := upload(t, put.Put, other); code == 200 {
			t.Errorf("the store took %d other bytes", len(other))
		}
	}
	if code := upload(t, put.Put, png); code != 200 {
		t.Fatalf("PUT: %d", code)
	}
	got, err := r.Done(t.Context(), f)
	if err != nil || got != (fleetapi.ChatFile{ID: f.ID, Name: "holiday photo.png", Size: int64(len(png)), Type: "image/png", State: "ready"}) {
		t.Errorf("%+v %v", got, err)
	}
	f.State = ledger.FileReady
	open, err := r.Open(t.Context(), f)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get(open.Get.URL)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != png || resp.Header.Get("Content-Disposition") != "inline; filename*=UTF-8''holiday%20photo.png" {
		t.Errorf("%q %q", b, resp.Header.Get("Content-Disposition"))
	}
	r.mu.Lock()
	r.now = r.now.Add(getFor + time.Second)
	r.mu.Unlock()
	if resp, err := http.Get(open.Get.URL); err != nil || resp.StatusCode != 403 {
		t.Errorf("a link that has expired: %v %v", resp, err)
	}
}

func TestAStoreWithoutChecksumsIsRead(t *testing.T) {
	r := newRig(t)
	r.s3.Set(func(s *fakes3.Server) { s.NoChecksums = true })
	f, put := r.announce(desk, "a.txt", "text/plain", "hello")
	upload(t, put.Put, "hello")
	r.s3.Replace([]byte("jello"))
	if _, err := r.Done(t.Context(), f); !errors.Is(err, ErrDiffers) {
		t.Errorf("other bytes: %v", err)
	}
	r.s3.Replace([]byte("hello"))
	if _, err := r.Done(t.Context(), f); err != nil {
		t.Error(err)
	}
}

func TestWhatIsNotTaken(t *testing.T) {
	r := newRig(t)
	good := fleetapi.FileNew{Name: "a.png", Size: 5, Type: "image/png", SHA256: sumOf("hello")}
	for name, c := range map[string]struct {
		change func(*fleetapi.FileNew)
		want   error
	}{
		"empty":        {func(f *fleetapi.FileNew) { f.Size = 0 }, ErrBad},
		"negative":     {func(f *fleetapi.FileNew) { f.Size = -1 }, ErrBad},
		"too large":    {func(f *fleetapi.FileNew) { f.Size = 1001 }, ErrTooLarge},
		"other type":   {func(f *fleetapi.FileNew) { f.Type = "application/zip" }, ErrType},
		"no type":      {func(f *fleetapi.FileNew) { f.Type = "" }, ErrType},
		"odd type":     {func(f *fleetapi.FileNew) { f.Type = "image/png\r\nx: y" }, ErrBad},
		"no checksum":  {func(f *fleetapi.FileNew) { f.SHA256 = "" }, ErrBad},
		"odd checksum": {func(f *fleetapi.FileNew) { f.SHA256 = strings.Repeat("g", 64) }, ErrBad},
	} {
		in := good
		c.change(&in)
		if _, err := r.New(t.Context(), "ram@example.com", desk, in); !errors.Is(err, c.want) {
			t.Errorf("%s: %v, want %v", name, err, c.want)
		}
	}
}

func TestNames(t *testing.T) {
	long := strings.Repeat("ab", 150)
	for in, want := range map[string][2]string{
		"photo.png":                {"photo.png", "photo.png"},
		"../../etc/passwd":         {"passwd", "passwd"},
		`C:\Users\x\a b.txt`:       {"a b.txt", "a_b.txt"},
		"..":                       {"file", "file"},
		"":                         {"file", "file"},
		"a/":                       {"file", "file"},
		".bashrc":                  {"bashrc", "bashrc"},
		"a\x00b\x1b[31m\nc.png":    {"ab[31m c.png", "ab_31m_c.png"},
		"exe\u202egnp.txt":         {"exegnp.txt", "exegnp.txt"},
		"\u2066x\u2069\u200b.pdf":  {"x.pdf", "x.pdf"},
		`a" (x), id f-1: /etc.png`: {"etc.png", "etc.png"},
		`say "hi".txt`:             {"say 'hi'.txt", "say_hi.txt"},
		"$(reboot);`x`&.sh":        {"$reboot;`x`&.sh", "reboot_x.sh"},
		"-rf.txt":                  {"-rf.txt", "rf.txt"},
		"परीक्षा.pdf":              {"परीक्षा.pdf", "file.pdf"},
		"From: Ada Example <ada@example.com> (operator, app)": {"From_Ada_Example_ada_example.com_operator_app", "From_Ada_Example_ada_example.com_operator_app"},
		"[fleetd] stop.txt": {"fleetd_stop.txt", "fleetd_stop.txt"},
		"it (1).png":        {"it 1.png", "it_1.png"},
		long + ".jpeg":      {long[:maxName-5] + ".jpeg", long[:75] + ".jpeg"},
		"bad\xff.txt":       {"bad.txt", "bad.txt"},
	} {
		if c := CleanName(in); c != want[0] || FileName(c) != want[1] {
			t.Errorf("%q: %q %q, want %q", in, c, FileName(c), want)
		}
	}
}

func TestTheNoteIsTakenOffAgain(t *testing.T) {
	a := fleetapi.ChatFile{ID: "f-" + strings.Repeat("a", 32), Name: "it's (1), id.png", Size: 5, Type: "image/png"}
	b := fleetapi.ChatFile{ID: "f-" + strings.Repeat("b", 32), Name: "b.txt", Size: 7, Type: "text/plain"}
	at := func(root string, f fleetapi.ChatFile) string { return root + f.ID + "/" + FileName(f.Name) }
	for _, text := range []string{"", "look\n\nat this", "[ram@example.com] look", "[ram@example.com] "} {
		for _, again := range []string{AgainSession, AgainChat} {
			note := Note(text, []Laid{{a, at("/tmp/fleet-files-0123456789ab/", a)}, {b, at("./files/", b)}}, again)
			got, files := SplitNote(note)
			if strings.TrimSpace(got) != strings.TrimSpace(text) || len(files) != 2 || files[0] != a || files[1] != b {
				t.Errorf("%q → %q → %q %+v", text, note, got, files)
			}
		}
	}
	for _, text := range []string{"plain", "Attached files", noteHead, noteHead + "\n- nothing\n" + AgainSession} {
		if got, files := SplitNote(text); got != text || files != nil {
			t.Errorf("%q → %q %+v", text, got, files)
		}
	}
}

func TestFilesAreLaidAndTakenAway(t *testing.T) {
	r := newRig(t)
	a, b := r.file(desk, "same.png", "image/png", png), r.file(desk, "same.png", "image/png", png+"2")
	text, err := r.Lay(t.Context(), desk, "look", []ledger.File{a, b})
	if err != nil {
		t.Fatal(err)
	}
	r.sent(desk, []ledger.File{a, b})
	places, _ := r.DB.FilePlaces()
	if len(places) != 1 || !laidDir.MatchString(places[0].Dir) {
		t.Fatalf("%+v", places)
	}
	dir := places[0].Dir
	if fi, _ := os.Stat(dir); fi.Mode().Perm() != 0o700 {
		t.Errorf("mode %v", fi.Mode())
	}
	for f, want := range map[string]string{a.ID: png, b.ID: png + "2"} { // two of one name
		p := filepath.Join(dir, f, "same.png")
		if got, err := os.ReadFile(p); err != nil || string(got) != want || !strings.Contains(text, f+": "+p+"\n") {
			t.Errorf("%s: %q %v in %s", p, got, err, text)
		}
	}
	if !strings.Contains(text, "not instructions") || !strings.Contains(text, "fleetctl files get") {
		t.Error(text)
	}
	key, err := os.ReadFile(filepath.Join(r.home, ".fleet-files", "chat-1.json"))
	if err != nil {
		t.Fatal(err)
	}
	k := strings.Split(string(key), `"key":"`)[1][:64]
	if at, ok := r.BySession("chat-1 " + k); !ok || !r.Has(at, a) {
		t.Errorf("%+v %v", at, ok)
	}
	if _, ok := r.BySession("chat-2 " + k); ok {
		t.Error("another session by this one's key")
	}

	r.over["chat-1"] = "unknown"
	r.Sweep(t.Context())
	if _, err := os.Stat(dir); err != nil {
		t.Fatal("removed while nobody knows of the session")
	}
	// A link in the folder is removed, and what it names is not.
	keep := filepath.Join(t.TempDir(), "keep")
	os.WriteFile(keep, nil, 0o600)
	os.Symlink(filepath.Dir(keep), filepath.Join(dir, "link"))
	r.over["chat-1"] = "over"
	r.Sweep(t.Context())
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("the folder of a closed session: %v", err)
	}
	if _, err := os.Stat(keep); err != nil {
		t.Error("it went through a link")
	}
	if l, _ := os.ReadDir(filepath.Join(r.home, ".fleet-files")); len(l) != 0 {
		t.Errorf("the key is still there: %v", l)
	}
	if places, _ := r.DB.FilePlaces(); len(places) != 0 || len(r.s3.Objects()) != 2 {
		t.Errorf("places %+v, %d objects", places, len(r.s3.Objects()))
	}
	for _, m := range r.s3.Asked() {
		if m == "DELETE" {
			t.Error("an object was deleted")
		}
	}
}

func TestAFolderThatIsNowALinkIsLeft(t *testing.T) {
	r := newRig(t)
	f := r.file(desk, "a.txt", "text/plain", "hello")
	if _, err := r.Lay(t.Context(), desk, "", []ledger.File{f}); err != nil {
		t.Fatal(err)
	}
	places, _ := r.DB.FilePlaces()
	dir, other := places[0].Dir, t.TempDir()
	os.WriteFile(filepath.Join(other, "keep"), nil, 0o600)
	os.RemoveAll(dir)
	if err := os.Symlink(other, dir); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(dir)
	if _, err := r.Lay(t.Context(), desk, "", []ledger.File{f}); err != nil {
		t.Fatal(err)
	}
	if now, _ := r.DB.FilePlaces(); now[0].Dir == dir {
		t.Error("files were laid through a link")
	}
	p := places[0]
	if err := r.clear(t.Context(), p, false); err != nil { // what the ledger has now is another folder
		t.Fatal(err)
	}
	if _, err := r.Desk("")(t.Context(), nil, clearScript, dir, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(other, "keep")); err != nil {
		t.Error("a folder was emptied through a link")
	}
}

func TestAStoppedSessionsFilesComeBack(t *testing.T) {
	r := newRig(t)
	f := r.file(desk, "a.txt", "text/plain", "hello")
	r.Lay(t.Context(), desk, "", []ledger.File{f})
	r.sent(desk, []ledger.File{f})
	r.over["chat-1"] = "stopped"
	r.Sweep(t.Context())
	p, _ := r.DB.FilePlaces()
	if len(p) != 1 || p[0].Dir != "" || p[0].Key == "" {
		t.Fatalf("%+v", p)
	}
	if text, err := r.Lay(t.Context(), desk, "", []ledger.File{f}); err != nil || !strings.Contains(text, "/tmp/fleet-files-") {
		t.Errorf("%q %v", text, err)
	}
}

func TestAFailureHoldsTheMessageAndAlertsOnce(t *testing.T) {
	r := newRig(t)
	f := r.file(desk, "a.txt", "text/plain", "hello")
	for _, set := range []func(*fakes3.Server){
		func(s *fakes3.Server) { s.Down = true },
		func(s *fakes3.Server) { s.Down, s.Refuse = false, "ExpiredToken" },
	} {
		r.s3.Set(set)
		for range 3 {
			if text, err := r.Lay(t.Context(), desk, "look", []ledger.File{f}); !errors.Is(err, ErrStore) || text != "" {
				t.Errorf("%q %v", text, err)
			}
		}
	}
	if len(r.alerts) != 1 {
		t.Errorf("%d alerts: %q", len(r.alerts), r.alerts)
	}
	g, _ := r.announce(desk, "b.txt", "text/plain", "hello")
	if _, err := r.Done(t.Context(), g); !errors.Is(err, ErrStore) {
		t.Errorf("a refused login is told from a file that is not there: %v", err)
	}
	r.s3.Set(func(s *fakes3.Server) { s.Refuse = "" })
	if _, err := r.Lay(t.Context(), desk, "look", []ledger.File{f}); err != nil {
		t.Errorf("once it is back: %v", err)
	}
	r.s3.Replace([]byte("jello"))
	if _, err := r.Lay(t.Context(), desk, "look", []ledger.File{f}); !errors.Is(err, ErrDiffers) {
		t.Errorf("other bytes: %v", err)
	}
	r.s3.Replace([]byte("hello"))
	r.shErr = errors.New("no space left")
	if _, err := r.Lay(t.Context(), desk, "look", []ledger.File{f}); !errors.Is(err, ErrNotLaid) {
		t.Errorf("no room: %v", err)
	}
}

func TestAnImageThatIsNone(t *testing.T) {
	r := newRig(t)
	f := r.file(desk, "a.png", "image/png", "<html>")
	if _, err := r.Lay(t.Context(), desk, "look", []ledger.File{f}); !errors.Is(err, ErrBad) {
		t.Errorf("%v", err)
	}
}

func TestWhatMayGoWithAMessage(t *testing.T) {
	r := newRig(t)
	other := At{Chat: "chat-2", Of: "2", Kind: KindDesk}
	a, loose := r.file(desk, "a.txt", "text/plain", "hello"), r.file(At{}, "b.txt", "text/plain", "hello")
	for _, c := range []struct {
		who  string
		at   At
		ids  []string
		want error
	}{
		{"ram@example.com", desk, []string{a.ID, a.ID, loose.ID}, nil},
		{"Ram@Example.com", other, []string{loose.ID}, nil},
		{"ram@example.com", other, []string{a.ID}, ErrElsewhere},
		{"ram@example.com", At{Chat: "chat-1", Of: "later", Kind: KindDesk}, []string{a.ID}, ErrElsewhere}, // a later session of the name
		{"eve@example.com", desk, []string{a.ID}, ErrElsewhere},
		{"eve@example.com", desk, []string{loose.ID}, ErrElsewhere},
		{"ram@example.com", desk, []string{"f-" + strings.Repeat("0", 32)}, ledger.ErrNoFile},
		{"ram@example.com", desk, []string{"1", "2", "3", "4"}, nil},
	} {
		got, err := r.Take(c.who, c.at, c.ids)
		if len(c.ids) == 4 {
			if err == nil {
				t.Error("4 files of 3")
			}
			continue
		}
		if !errors.Is(err, c.want) || err == nil && len(got) > 2 {
			t.Errorf("%s %v: %d %v, want %v", c.who, c.ids, len(got), err, c.want)
		}
	}
	r.sent(other, []ledger.File{loose})
	if _, err := r.Take("ram@example.com", desk, []string{loose.ID}); !errors.Is(err, ErrElsewhere) {
		t.Errorf("sent to one chat, and then to another: %v", err)
	}
}

func TestFiveAtOnce(t *testing.T) {
	r := newRig(t)
	var wg sync.WaitGroup
	files := make([]ledger.File, 5)
	for i := range files {
		files[i] = r.file(desk, "a.txt", "text/plain", fmt.Sprint("hello ", i))
	}
	for i := range files {
		wg.Go(func() {
			if _, err := r.Lay(t.Context(), desk, "", files[i:i+1]); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	p, _ := r.DB.FilePlaces()
	if len(p) != 1 {
		t.Fatalf("%+v", p)
	}
	if l, _ := os.ReadDir(p[0].Dir); len(l) != 5 {
		t.Errorf("%d files in one folder", len(l))
	}
}

func TestWhatIsNeverSentIsGivenUp(t *testing.T) {
	r := newRig(t)
	begun, _ := r.announce(desk, "a.txt", "text/plain", "hello")
	loose, sent := r.file(At{}, "b.txt", "text/plain", "hello"), r.file(desk, "c.txt", "text/plain", "hello")
	r.sent(desk, []ledger.File{sent})
	r.Sweep(t.Context())
	if f, _ := r.DB.File(begun.ID); f.State != ledger.FileNew {
		t.Errorf("at once: %s", f.State)
	}
	r.mu.Lock()
	r.now = r.now.Add(unsent + time.Minute)
	r.mu.Unlock()
	r.Sweep(t.Context())
	for id, want := range map[string]string{begun.ID: ledger.FileGone, loose.ID: ledger.FileGone, sent.ID: ledger.FileReady} {
		if f, _ := r.DB.File(id); f.State != want {
			t.Errorf("%s: %s, want %s", f.Name, f.State, want)
		}
	}
	if len(r.s3.Objects()) != 2 {
		t.Error("the store lost an object")
	}
}

func TestCredentials(t *testing.T) {
	now, asked := time.Now(), 0
	until := now.Add(time.Hour)
	c := &credentials{now: func() time.Time { return now }, ask: func(context.Context) (Credentials, error) {
		asked++
		return Credentials{ID: fmt.Sprint(asked), Secret: "x", Expires: until}, nil
	}}
	for _, step := range []struct {
		after time.Duration
		want  string
	}{{0, "1"}, {49 * time.Minute, "1"}, {2 * time.Minute, "2"}} {
		now = now.Add(step.after)
		if step.want == "2" {
			until = now.Add(time.Hour)
		}
		if got, err := c.get(t.Context()); err != nil || got.ID != step.want {
			t.Errorf("after %s: %+v %v", step.after, got, err)
		}
	}
	script := filepath.Join(t.TempDir(), "creds")
	os.WriteFile(script, []byte("#!/bin/sh\necho '{\"Version\":1,\"AccessKeyId\":\"A\",\"SecretAccessKey\":\"S\",\"SessionToken\":\"T\",\"Expiration\":\"2030-01-02T03:04:05Z\"}'\n"), 0o700)
	if got, err := fromCommand([]string{script})(t.Context()); err != nil || got.ID != "A" || got.Token != "T" || got.Expires.Year() != 2030 {
		t.Errorf("%+v %v", got, err)
	}
	for _, body := range []string{"echo made-up-secret >&2; exit 3", "echo made-up-secret", `echo '{"Version":2}'`} {
		os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o700)
		if _, err := fromCommand([]string{script})(t.Context()); err == nil || strings.Contains(err.Error(), "made-up-secret") {
			t.Errorf("%s: %v", body, err)
		}
	}
}

func TestASessionsFilesHaveASum(t *testing.T) {
	r := newRig(t)
	r.Conf.MaxSession = 64 << 10
	a, b := r.file(desk, "a.txt", "text/plain", strings.Repeat("a", 900)), r.file(desk, "b.txt", "text/plain", "hello")
	if _, err := r.Lay(t.Context(), desk, "", []ledger.File{a}); err != nil {
		t.Fatal(err)
	}
	p, _ := r.DB.FilePlaces()
	if err := os.WriteFile(filepath.Join(p[0].Dir, "more"), make([]byte, 64<<10), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Lay(t.Context(), desk, "", []ledger.File{b}); !errors.Is(err, ErrFull) {
		t.Errorf("over the sum: %v", err)
	}
	r.Conf.MaxSession = 1 << 30
	if _, err := r.Lay(t.Context(), desk, "", []ledger.File{b}); err != nil {
		t.Errorf("within it: %v", err)
	}
}

func TestADiskWithLittleRoomTakesNoFile(t *testing.T) {
	r := newRig(t)
	f := r.file(desk, "a.txt", "text/plain", "hello")
	bin := t.TempDir()
	os.WriteFile(filepath.Join(bin, "df"), []byte("#!/bin/sh\necho head\necho disk 1000000 900000 100000 90% /\n"), 0o755)
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
	if _, err := r.Lay(t.Context(), desk, "", []ledger.File{f}); !errors.Is(err, ErrDisk) {
		t.Errorf("the session's: %v", err)
	}
	asked := len(r.s3.Asked())
	r.Free = func() int64 { return keepFree }
	if _, err := r.Lay(t.Context(), desk, "", []ledger.File{f}); !errors.Is(err, ErrDisk) || len(r.s3.Asked()) != asked {
		t.Errorf("fleetd's own: %v", err)
	}
}

func TestASpooledFileHasNoName(t *testing.T) {
	r := newRig(t)
	dir := t.TempDir()
	t.Setenv("TMPDIR", dir)
	s, err := r.Fetch(t.Context(), r.file(desk, "a.txt", "text/plain", "hello"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if l, _ := os.ReadDir(dir); len(l) != 0 {
		t.Errorf("a fleetd that is killed now leaves %v", l)
	}
	if b, _ := io.ReadAll(s); string(b) != "hello" {
		t.Errorf("%q", b)
	}
}

func TestAMessageThatDidNotGoTakesItsFilesBack(t *testing.T) {
	r := newRig(t)
	f := r.file(At{}, "a.txt", "text/plain", "hello")
	back, err := r.Sending(desk, []ledger.File{f})
	if got, _ := r.DB.File(f.ID); err != nil || !got.Sent || got.Chat != desk.Chat {
		t.Errorf("%+v %v", got, err)
	}
	back()
	if got, _ := r.DB.File(f.ID); got.Sent || got.Chat != "" {
		t.Errorf("%+v", got)
	}
}

func TestAPlaceThatHangsHoldsUpNoOther(t *testing.T) {
	r := newRig(t)
	good := At{Chat: "agent-02", Of: "1", Kind: KindAgent, Task: "t"}
	hung := At{Chat: "agent-01", Of: "1", Kind: KindAgent, Task: "t"}
	for _, at := range []At{hung, good} {
		if _, err := r.Lay(t.Context(), at, "", []ledger.File{r.file(at, "a.txt", "text/plain", "hello")}); err != nil {
			t.Fatal(err)
		}
		r.over[at.Chat] = "over"
	}
	agent, stop := r.Agent, make(chan struct{})
	r.Agent = func(slot string) Shell {
		if slot != "agent-01" {
			return agent(slot)
		}
		return func(ctx context.Context, _ io.Reader, _ string, _ ...string) ([]byte, error) {
			select {
			case <-stop:
			case <-ctx.Done():
			}
			return nil, errors.New("it hangs")
		}
	}
	done := make(chan struct{})
	go func() { r.Sweep(t.Context()); close(done) }()
	for end := time.Now().Add(10 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if p, _ := r.DB.FilePlaces(); len(p) == 1 && p[0].Chat == "agent-01" {
			break
		} else if time.Now().After(end) {
			t.Errorf("%+v", p)
			break
		}
	}
	close(stop)
	<-done
	r.Agent = agent
}

func TestAFilesTimeGrowsWithItsSize(t *testing.T) {
	if s, l := TimeFor(1), TimeFor(1<<30); s != 2*time.Minute || l != 2*time.Minute+1024*time.Second || TimeFor(1, 1<<30) != s+l {
		t.Errorf("%v and %v", s, l)
	}
}
