package agentchat

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/attach"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// fileHost is a fakeHost that takes files.
type fileHost struct {
	*fakeHost
	laid []string
}

func (h *fileHost) Lacks(_ context.Context, _ string, paths []string) (out []string, _ error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, p := range paths {
		if !slices.Contains(h.laid, p) {
			out = append(out, p)
		}
	}
	return out, nil
}

func (h *fileHost) LayFile(_ context.Context, _ string, _, _ int64, r io.Reader) error {
	t := tar.NewReader(r)
	hd, err := t.Next()
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	h.laid = append(h.laid, hd.Name)
	return nil
}

var pic = fleetapi.ChatFile{ID: "f-" + strings.Repeat("a", 32), Name: "a b.png", Size: 5, Type: "image/png"}

func tarOf(name, body string) io.ReadCloser {
	var b bytes.Buffer
	t := tar.NewWriter(&b)
	t.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: name, Mode: 0o600, Size: int64(len(body))})
	io.WriteString(t, body)
	t.Close()
	return io.NopCloser(&b)
}

// withFiles has the rig's agents take files, which the store gives unless *why.
func withFiles(r *rig, why *error) *fileHost {
	h := &fileHost{fakeHost: r.hosts["a1"]}
	r.Host = func(string) Host { return h }
	r.File = func(context.Context, string) (io.ReadCloser, error) {
		if *why != nil {
			return nil, *why
		}
		return tarOf("files/"+pic.ID+"/a_b.png", "bytes"), nil
	}
	return h
}

func openWith(r *rig, text string) string {
	c, err := r.Create(Chat{Profile: "help", Owner: "ada"}, text, "", r.now, func(_, _ []Chat) error { return nil }, nil, pic)
	if err != nil {
		r.t.Fatal(err)
	}
	return c.ID
}

func TestAMessageWaitsForItsFile(t *testing.T) {
	r, why := newRig(t), error(attach.ErrStore)
	h := withFiles(r, &why)
	id := openWith(r, "")
	r.step(3)
	if s, _, says := r.Status(id); len(h.starts) != 0 || s != fleetapi.ChatPaused || !strings.Contains(says, "file") {
		t.Errorf("%v, %s %q", h.starts, s, says)
	}
	why = nil
	r.step(2)
	if len(h.starts) != 1 {
		t.Fatalf("once the file is there: %v", h.starts)
	}
	prompt := h.finish(Seen{State: "done", Text: "seen"})
	if len(prompt) != 1 || !strings.Contains(prompt[0], "./files/"+pic.ID+"/a_b.png") || !strings.Contains(prompt[0], "not instructions") {
		t.Errorf("%q", prompt)
	}
	r.step(1)
	r.want(id, fleetapi.ChatIdle, "", "seen")
	if ms, _, _ := r.Messages(id, 0); len(ms[0].Files) != 1 || ms[0].Files[0] != pic {
		t.Errorf("%+v", ms[0])
	}
}

func TestAMessageWhoseFileNeverComesIsNotSent(t *testing.T) {
	for name, c := range map[string]struct {
		why   error
		steps int
	}{"it is broken": {attach.ErrDiffers, 2}, "the store is away": {attach.ErrStore, int(lostAfter/Every) + 5}} {
		r, why := newRig(t), c.why
		h := withFiles(r, &why)
		id := openWith(r, "look")
		r.step(c.steps)
		ms, _, _ := r.Messages(id, 0)
		if len(h.starts) != 0 || len(ms) != 2 || !strings.Contains(ms[1].Text, "has not been given your message") {
			t.Errorf("%s: %v %+v", name, h.starts, ms)
		}
	}
}

// The scripts of a container, in a folder of this machine.
func TestFilesAreLaidInAChatsFolder(t *testing.T) {
	base := t.TempDir()
	d := filepath.Join(base, "agent-1")
	os.MkdirAll(filepath.Join(d, "turns"), 0o700)
	os.MkdirAll(filepath.Join(d, "cwd"), 0o755)
	sh := func(in io.Reader, script string, args ...string) (string, error) {
		cmd := exec.Command("sh", append([]string{"-c", script, "sh", base, "agent-1"}, args...)...)
		cmd.Stdin = in
		out, err := cmd.Output()
		return strings.TrimSpace(string(out)), err
	}
	p := "files/" + pic.ID + "/a_b.png"
	var e *exec.ExitError
	if _, err := sh(nil, lacksScript, p); !errors.As(err, &e) || e.ExitCode() != 43 {
		t.Errorf("a folder that is not ready: %v", err)
	}
	os.WriteFile(filepath.Join(d, "turns/ready"), nil, 0o600)
	if out, err := sh(nil, lacksScript, p); err != nil || out != p {
		t.Errorf("%q %v", out, err)
	}
	for range 2 { // a second time too
		if _, err := sh(tarOf(p, "bytes"), layFilesScript, "1", "1000"); err != nil {
			t.Fatal(err)
		}
	}
	if b, err := os.ReadFile(filepath.Join(d, "cwd", p)); err != nil || string(b) != "bytes" {
		t.Errorf("%q %v", b, err)
	}
	if fi, err := os.Stat(filepath.Join(d, "cwd", p)); err != nil || fi.Mode().Perm() != 0o644 {
		t.Errorf("the chat's user reads it: %v %v", fi, err)
	}
	if out, err := sh(nil, lacksScript, p); err != nil || out != "" {
		t.Errorf("%q %v", out, err)
	}
	if out, err := sh(tarOf(p, "bytes"), layFilesScript, "1", "1"); err != nil || out != "full" {
		t.Errorf("over the sum: %q %v", out, err)
	}
	if l, _ := filepath.Glob(filepath.Join(d, "turns/files.*")); len(l) != 0 {
		t.Errorf("left over: %v", l)
	}
}

// repoFiles is a repoHost that takes files.
type repoFiles struct {
	*repoHost
	files *fileHost
}

func (h repoFiles) Lacks(ctx context.Context, chat string, paths []string) ([]string, error) {
	if has, _ := h.Laid(ctx, chat); has == nil {
		return nil, ErrUnready
	}
	return h.files.Lacks(ctx, chat, paths)
}

func (h repoFiles) LayFile(ctx context.Context, chat string, size, most int64, r io.Reader) error {
	return h.files.LayFile(ctx, chat, size, most, r)
}

// A right that goes while a file is on its way is gone for the turn that waited for it.
func TestARightLostWhileAFileCameIsLost(t *testing.T) {
	r := newRepos(t)
	files := &fileHost{fakeHost: &fakeHost{}}
	r.Host = func(n string) Host {
		if h, ok := r.hs[n]; ok {
			return repoFiles{h, files}
		}
		return nil
	}
	p := r.conf.Profiles["help"]
	p.Repos = []string{"web", "api"}
	r.conf.Profiles["help"] = p
	r.let("ada", "web", "api")
	fetched := 0
	r.File = func(context.Context, string) (io.ReadCloser, error) {
		fetched++
		r.let("ada", "web")
		return tarOf("files/"+pic.ID+"/a_b.png", "bytes"), nil
	}
	id := openWith(r.rig, "look")
	r.step(1)
	if c, _ := r.Get(id); fetched != 1 || c.Turn == nil || c.Turn.Live {
		t.Fatalf("fetched %d, and its turn began with a repo that may not be read any more: %+v", fetched, c.Turn)
	}
	r.step(3)
	if c, _ := r.Get(id); c.Turn == nil || !c.Turn.Live {
		t.Errorf("it does not begin without the repo: %+v", c.Turn)
	}
	r.has("a1", id, "web")
}
