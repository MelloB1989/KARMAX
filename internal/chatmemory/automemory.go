package chatmemory

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/internal/memory"
	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/switches"
)

// Claude Code keeps its own memory as files: <claude>/projects/<project>/memory/*.md,
// one fact per file, with MEMORY.md as their index. AutoMemory keeps each
// file as one memory, found by its tag: changed text replaces it, a deleted
// file is forgotten, and a renamed file (same name in its front matter, or
// same text) is the same memory.

// AutoMemoryChannel is the Source.Channel of a Claude auto-memory file.
const AutoMemoryChannel = "claude-memory"

// AutoFile is what AutoMemory knows of one file it has kept.
type AutoFile struct {
	Path string `json:"path"`
	Tag  string `json:"tag"`
	Hash string `json:"hash"`
	// Handle is the file's own memory; "" when another memory already said
	// the same, which is not this file's to change or forget.
	Handle string `json:"handle"`
}

// AutoState holds AutoMemory's files between runs, keyed by tag.
type AutoState interface {
	Load() (map[string]AutoFile, error)
	Store(map[string]AutoFile) error
}

// AutoMemoryStore is the part of the memory manager AutoMemory writes through.
type AutoMemoryStore interface {
	Save(ctx context.Context, e memory.MemoryEntry) (memory.Saved, error)
	Update(ctx context.Context, handle, content string) error
	ForgetFact(ctx context.Context, handle string) (bool, error)
}

// AutoMemory syncs Claude Code's memory files into memory.
type AutoMemory struct {
	ClaudeDir string
	// Exclude are KARMAX's own directories, never read.
	Exclude  []string
	Boundary func(ctx context.Context, dir string) (string, error)
	Mem      AutoMemoryStore
	State    AutoState
	// MaxNew is the most files one sync may add (50). A sync that would add
	// more writes nothing and returns a TooManyError: that many need a person's
	// yes, which is a higher number here.
	MaxNew int
}

// maxNewFiles is MaxNew's default.
const maxNewFiles = 50

// AutoFilesMaxEnv is the setting a person says yes with.
const AutoFilesMaxEnv = "KARMAX_MEMORY_AUTOFILES_MAX"

// TooManyError is a sync that waits for a person.
type TooManyError struct{ Files, Chars, Max int }

func (e *TooManyError) Error() string {
	return fmt.Sprintf("%d new files with %d characters are more than the %d one sync may add; nothing was written. If you want them, set %s=%d",
		e.Files, e.Chars, e.Max, AutoFilesMaxEnv, e.Files)
}

// AutoFilesFromEnv is KARMAX_MEMORY_AUTOFILES, and the most files one sync may
// add.
func AutoFilesFromEnv() (on bool, most int) {
	return switches.On("KARMAX_MEMORY_AUTOFILES"), switches.Number(AutoFilesMaxEnv)
}

// KVState is an AutoState with one row for each file, so that storing after
// every file writes that file's row alone.
type KVState struct {
	KV  KV
	was map[string]AutoFile
}

const autoGroup = "memory-autofiles"

func (k *KVState) Load() (map[string]AutoFile, error) {
	rows, err := k.KV.KVList(autoGroup)
	if err != nil {
		return nil, err
	}
	out := map[string]AutoFile{}
	for _, r := range rows {
		var f AutoFile
		if err := json.Unmarshal([]byte(r.Value), &f); err != nil {
			return nil, fmt.Errorf("the state of a memory file: %w", err)
		}
		out[f.Tag] = f
	}
	k.was = maps.Clone(out)
	return out, nil
}

func (k *KVState) Store(files map[string]AutoFile) error {
	key := func(tag string) string { sum := sha256.Sum256([]byte(tag)); return hex.EncodeToString(sum[:16]) }
	if k.was == nil {
		k.was = map[string]AutoFile{}
	}
	for tag, f := range files {
		if was, ok := k.was[tag]; ok && was == f {
			continue
		}
		raw, err := json.Marshal(f)
		if err != nil {
			return err
		}
		if err := k.KV.KVSet(autoGroup, key(tag), string(raw), 0); err != nil {
			return err
		}
		k.was[tag] = f
	}
	for tag := range k.was {
		if _, ok := files[tag]; !ok {
			if err := k.KV.KVDelete(autoGroup, key(tag)); err != nil {
				return err
			}
			delete(k.was, tag)
		}
	}
	return nil
}

// AutoResult is one sync.
type AutoResult struct {
	Added, Changed, Same, Forgotten, Refused int
}

type autoSeen struct {
	path, tag, name, hash, text, dir string
}

// Sync reads every project's memory files and brings memory in step.
func (a *AutoMemory) Sync(ctx context.Context) (AutoResult, error) {
	var res AutoResult
	known, err := a.State.Load()
	if err != nil {
		return res, err
	}
	if known == nil {
		known = map[string]AutoFile{}
	}
	files, _ := filepath.Glob(filepath.Join(a.ClaudeDir, "projects", "*", "memory", "*.md"))
	sort.Strings(files)
	dirs := map[string]string{}
	var seen []autoSeen
	unread := map[string]bool{} // there, but not to be read now
	for _, f := range files {
		if strings.EqualFold(filepath.Base(f), "MEMORY.md") {
			continue
		}
		proj := filepath.Dir(filepath.Dir(f))
		dir, ok := dirs[proj]
		if !ok {
			dir = projectDir(proj)
			dirs[proj] = dir
		}
		unread[f] = true
		if dir == "" || excludedDir(dir, a.Exclude) {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			continue
		}
		name, text := frontMatter(string(b))
		if text == "" {
			continue
		}
		if safety.Mask(text) != text || looksSecret(text) {
			res.Refused++
			continue
		}
		if name == "" {
			name = strings.TrimSuffix(filepath.Base(f), ".md")
		}
		delete(unread, f)
		sum := sha256.Sum256([]byte(text))
		seen = append(seen, autoSeen{path: f, tag: "claude-memory:" + filepath.Base(proj) + "/" + name,
			name: name, hash: hex.EncodeToString(sum[:]), text: text, dir: dir})
	}

	next := map[string]AutoFile{}
	byPath, byHash := map[string]string{}, map[string]string{}
	for tag, k := range known {
		byPath[k.Path], byHash[k.Hash] = tag, tag
	}
	// The same memory: by tag (its name), else by path, else by text.
	same := func(s autoSeen) (AutoFile, bool) {
		for _, tag := range []string{s.tag, byPath[s.path], byHash[s.hash]} {
			if was, ok := known[tag]; ok {
				return was, true
			}
		}
		return AutoFile{}, false
	}
	many := TooManyError{Max: a.MaxNew}
	if many.Max <= 0 {
		many.Max = maxNewFiles
	}
	for _, s := range seen {
		if was, ok := same(s); !ok || was.Handle == "" && was.Hash != s.hash {
			many.Files, many.Chars = many.Files+1, many.Chars+len([]rune(s.text))
		}
	}
	if many.Files > many.Max {
		return res, &many
	}
	// After every write, or a crash would leave memories no file is known to
	// have, and the next sync would write them again.
	store := func() error {
		all := maps.Clone(known)
		maps.Copy(all, next)
		return a.State.Store(all)
	}
	var errs []error
	for _, s := range seen {
		if ctx.Err() != nil {
			return res, errors.Join(append(errs, ctx.Err())...)
		}
		if _, dup := next[s.tag]; dup {
			continue
		}
		was, ok := same(s)
		if ok {
			delete(known, was.Tag)
			if was.Hash != s.hash && was.Handle == "" {
				ok = false // what it shared no longer says this: a memory of its own
			}
		}
		if ok {
			if was.Hash != s.hash {
				if err := a.Mem.Update(memory.WithEveryMemory(ctx), was.Handle, s.text); err != nil {
					errs = append(errs, fmt.Errorf("%s: %w", s.path, err))
					next[was.Tag] = was
					continue
				}
				res.Changed++
			}
			next[s.tag] = AutoFile{Path: s.path, Tag: s.tag, Hash: s.hash, Handle: was.Handle}
			if err := store(); err != nil {
				return res, errors.Join(append(errs, err)...)
			}
			continue
		}
		e, err := a.entry(ctx, s)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		saved, err := a.Mem.Save(ctx, e)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", s.path, err))
			continue
		}
		h := saved.ID
		if saved.State == memory.SaveSame {
			res.Same++
			h = ""
		} else {
			res.Added++
		}
		next[s.tag] = AutoFile{Path: s.path, Tag: s.tag, Hash: s.hash, Handle: h}
		if err := store(); err != nil {
			return res, errors.Join(append(errs, err)...)
		}
	}
	// What is left of known has no file any more.
	for tag, k := range known {
		if unread[k.Path] || !gone(k.Path) {
			next[tag] = k
			continue
		}
		if k.Handle == "" {
			continue // another memory says it, and goes on saying it
		}
		if ok, err := a.Mem.ForgetFact(memory.WithEveryMemory(ctx), k.Handle); err != nil || !ok {
			if err == nil {
				err = errors.New("its memory holds other facts too")
			}
			errs = append(errs, fmt.Errorf("forget %s: %w", tag, err))
			next[tag] = k
			continue
		}
		res.Forgotten++
	}
	if err := a.State.Store(next); err != nil {
		errs = append(errs, err)
	}
	return res, errors.Join(errs...)
}

// gone reports a file that was deleted: its folder is there and it is not. A
// folder that is missing too may only be unmounted or moved.
func gone(path string) bool {
	if _, err := os.Stat(filepath.Dir(path)); err != nil {
		return false
	}
	_, err := os.Stat(path)
	return errors.Is(err, os.ErrNotExist)
}

func (a *AutoMemory) entry(ctx context.Context, s autoSeen) (memory.MemoryEntry, error) {
	var b string
	if a.Boundary != nil {
		got, err := a.Boundary(ctx, s.dir)
		if err == nil {
			b = got
		}
	}
	now := time.Now()
	return memory.MemoryEntry{Role: AutoMemoryChannel, Content: s.text, Tags: []string{s.tag, AutoMemoryChannel},
		Category: "context", Importance: 2, OccurredAt: now,
		Source: memory.Source{Channel: AutoMemoryChannel, Chat: s.tag, Person: "operator", Operator: true, Boundary: b, MessageID: s.hash[:12], At: now}}, nil
}

// frontMatter splits a memory file into its name and its text: the
// description, then the body.
func frontMatter(s string) (name, text string) {
	s = strings.TrimSpace(s)
	var desc string
	if rest, ok := strings.CutPrefix(s, "---"); ok {
		if fm, body, ok := strings.Cut(rest, "\n---"); ok {
			for _, l := range strings.Split(fm, "\n") {
				k, v, _ := strings.Cut(strings.TrimSpace(l), ":")
				switch k {
				case "name":
					name = strings.TrimSpace(v)
				case "description":
					desc = strings.TrimSpace(v)
				}
			}
			s = strings.TrimSpace(body)
		}
	}
	if desc != "" && s != "" {
		return name, desc + ": " + s
	}
	return name, desc + s
}

// projectDir is the working directory a project folder holds transcripts
// of, from the first record that names one.
func projectDir(proj string) string {
	files, _ := filepath.Glob(filepath.Join(proj, "*.jsonl"))
	for _, f := range files {
		fh, err := os.Open(f)
		if err != nil {
			continue
		}
		sc := bufio.NewScanner(fh)
		sc.Buffer(make([]byte, 0, 64<<10), 4<<20)
		for i := 0; i < 50 && sc.Scan(); i++ {
			var r struct {
				Cwd string `json:"cwd"`
			}
			if json.Unmarshal(sc.Bytes(), &r) == nil && r.Cwd != "" {
				fh.Close()
				return r.Cwd
			}
		}
		fh.Close()
	}
	return ""
}

func excludedDir(cwd string, dirs []string) bool {
	for _, d := range dirs {
		d = strings.TrimRight(d, "/")
		if d != "" && (cwd == d || strings.HasPrefix(cwd, d+"/")) {
			return true
		}
	}
	return false
}
