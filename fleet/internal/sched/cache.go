package sched

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"path"
	"slices"
	"sort"
	"time"
)

// CacheMount is one dependency cache a job uses: Entry is the shared copy on
// the host, Work the job's own copy of it, mounted at Target.
type CacheMount struct {
	Tool      string
	Key       string
	Lockfiles []string
	Entry     string
	Work      string
	Target    string
	Env       []string
}

// Mount is the bind RunArgs needs for the job's copy.
func (m CacheMount) Mount() Mount { return Mount{Source: m.Work, Target: m.Target, Env: m.Env} }

type cacheTool struct {
	tool   string
	locks  []string // the first one present wins, unless glob
	glob   bool     // every match counts
	target string
	env    []string
}

// Node has one node_modules, so its lockfiles are alternatives in this order.
var cacheTools = [][]cacheTool{
	{
		{tool: "pnpm", locks: []string{"pnpm-lock.yaml"}, target: JobWorkdir + "/node_modules"},
		{tool: "bun", locks: []string{"bun.lockb", "bun.lock"}, target: JobWorkdir + "/node_modules"},
		{tool: "yarn", locks: []string{"yarn.lock"}, target: JobWorkdir + "/node_modules"},
		{tool: "npm", locks: []string{"package-lock.json"}, target: JobWorkdir + "/node_modules"},
	},
	{{tool: "go", locks: []string{"go.sum"}, target: "/cache/gomod", env: []string{"GOMODCACHE=/cache/gomod", "GOFLAGS=-modcacherw"}}},
	{
		{tool: "uv", locks: []string{"uv.lock"}, target: JobWorkdir + "/.venv", env: []string{"VIRTUAL_ENV=" + JobWorkdir + "/.venv", "UV_PROJECT_ENVIRONMENT=" + JobWorkdir + "/.venv"}},
		{tool: "poetry", locks: []string{"poetry.lock"}, target: JobWorkdir + "/.venv", env: []string{"VIRTUAL_ENV=" + JobWorkdir + "/.venv"}},
		{tool: "pip", locks: []string{"requirements*.txt"}, glob: true, target: JobWorkdir + "/.venv", env: []string{"VIRTUAL_ENV=" + JobWorkdir + "/.venv"}},
	},
}

// CacheKey finds the lockfiles at the root of a worktree and returns a cache
// mount for each tool, keyed by sha256 of the tool, the image digest and the
// lockfiles' contents.
func (c Config) CacheKey(worktree fs.FS, imageDigest, jobID string) ([]CacheMount, error) {
	if !ValidID(jobID) {
		return nil, errors.New("sched: bad job id " + jobID)
	}
	var out []CacheMount
	for _, group := range cacheTools {
		for _, t := range group {
			files, err := findLocks(worktree, t)
			if err != nil {
				return nil, err
			}
			if len(files) == 0 {
				continue
			}
			h := sha256.New()
			h.Write([]byte(t.tool + "\x00" + imageDigest + "\x00"))
			for _, f := range files {
				b, err := fs.ReadFile(worktree, f)
				if err != nil {
					return nil, err
				}
				h.Write([]byte(f + "\x00"))
				h.Write(b)
				h.Write([]byte{0})
			}
			key := hex.EncodeToString(h.Sum(nil))
			out = append(out, CacheMount{
				Tool: t.tool, Key: key, Lockfiles: files,
				Entry:  path.Join(c.cacheRoot(), t.tool, key),
				Work:   path.Join(c.JobDir(jobID), "cache", t.tool),
				Target: t.target, Env: slices.Clone(t.env),
			})
			break
		}
	}
	return out, nil
}

func findLocks(fsys fs.FS, t cacheTool) ([]string, error) {
	if t.glob {
		var files []string
		for _, p := range t.locks {
			m, err := fs.Glob(fsys, p)
			if err != nil {
				return nil, err
			}
			files = append(files, m...)
		}
		sort.Strings(files)
		return files, nil
	}
	for _, l := range t.locks {
		st, err := fs.Stat(fsys, l)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		if st.Mode().IsRegular() {
			return []string{l}, nil
		}
	}
	return nil, nil
}

// CacheInArgs is the argv that gives the job its own copy of a cache entry,
// or an empty dir on a miss. The copy is a reflink or a real copy, never a
// hardlink, so nothing the job writes reaches the entry.
func (c Config) CacheInArgs(h Host, jobID string, m CacheMount) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	a := c.helper(h, false, bind(c.cacheRoot(), c.cacheRoot(), true), bind(c.jobRoot(), c.jobRoot(), false))
	return append(a, "sh", "-c", `mkdir -p "$2" && if [ -d "$1" ]; then cp -a --reflink=auto "$1/." "$2/"; fi`, "sh", m.Entry, m.Work), nil
}

// CacheOutArgs is the argv that saves the job's copy as the cache entry after
// a miss, atomically, and prints its size in MB for CacheIndex.Touch. Run it
// once the container has exited: it saves only if the job succeeded or
// touched JobCacheOK, and otherwise exits 3 and saves nothing.
func (c Config) CacheOutArgs(h Host, jobID string, m CacheMount) ([]string, error) {
	if err := c.checkHelper(h, jobID); err != nil {
		return nil, err
	}
	a := c.helper(h, false, bind(c.cacheRoot(), c.cacheRoot(), false), bind(c.jobRoot(), c.jobRoot(), true))
	return append(a, "sh", "-c",
		`set -e; if [ ! -f "$4/exit" ] || { [ "$(cat "$4/exit")" != 0 ] && [ ! -e "$4/cache-ok" ]; }; then echo "install did not succeed: cache not saved" >&2; exit 3; fi; `+
			`if [ ! -d "$2" ]; then rm -rf -- "$2.tmp.$3"; mkdir -p "$2.tmp.$3"; cp -a `+c.copyFlag()+` "$1/." "$2.tmp.$3/"; mv -T "$2.tmp.$3" "$2" || rm -rf -- "$2.tmp.$3"; fi; du -sm "$2" | cut -f1`,
		"sh", m.Work, m.Entry, jobID, c.JobDir(jobID)), nil
}

// EvictArgs is the argv that removes evicted cache entries from the host.
func (c Config) EvictArgs(h Host, evicted []CacheEntry) ([]string, error) {
	if len(h.Exec) == 0 || c.Image == "" {
		return nil, errors.New("sched: evict needs a host exec prefix and a helper image")
	}
	a := c.helper(h, false, bind(c.cacheRoot(), c.cacheRoot(), false))
	a = append(a, "rm", "-rf", "--")
	for _, e := range evicted {
		if !ValidID(e.Tool) || !ValidID(e.Key) {
			return nil, errors.New("sched: bad cache entry " + e.Tool + "/" + e.Key)
		}
		a = append(a, path.Join(c.cacheRoot(), e.Tool, e.Key))
	}
	return a, nil
}

func (c Config) copyFlag() string {
	if c.CacheHardlink {
		return "-l"
	}
	return "--reflink=auto"
}

// CacheEntry is one cached dependency tree on a host.
type CacheEntry struct {
	Tool     string    `json:"tool"`
	Key      string    `json:"key"`
	SizeMB   int64     `json:"size_mb"`
	LastUsed time.Time `json:"last_used"`
}

// CacheIndex is a host's cache bookkeeping, kept as JSON by the caller.
type CacheIndex struct {
	Entries map[string]CacheEntry `json:"entries"` // by Tool/Key
}

// Touch records a use of an entry; sizeMB < 0 keeps the known size.
func (x *CacheIndex) Touch(tool, key string, sizeMB int64, now time.Time) {
	if x.Entries == nil {
		x.Entries = map[string]CacheEntry{}
	}
	id := tool + "/" + key
	e, ok := x.Entries[id]
	if !ok {
		e = CacheEntry{Tool: tool, Key: key}
	}
	if sizeMB >= 0 {
		e.SizeMB = sizeMB
	}
	if now.After(e.LastUsed) {
		e.LastUsed = now
	}
	x.Entries[id] = e
}

// TotalMB is the size of every entry.
func (x CacheIndex) TotalMB() int64 {
	var n int64
	for _, e := range x.Entries {
		n += e.SizeMB
	}
	return n
}

// Evict drops least recently used entries, never one in keep (keys in use),
// until the total fits budgetMB, and returns what it dropped.
func (x *CacheIndex) Evict(budgetMB int64, keep ...string) []CacheEntry {
	total := x.TotalMB()
	if total <= budgetMB {
		return nil
	}
	es := make([]CacheEntry, 0, len(x.Entries))
	for _, e := range x.Entries {
		if !slices.Contains(keep, e.Key) {
			es = append(es, e)
		}
	}
	sort.Slice(es, func(i, j int) bool {
		if !es[i].LastUsed.Equal(es[j].LastUsed) {
			return es[i].LastUsed.Before(es[j].LastUsed)
		}
		return es[i].Tool+"/"+es[i].Key < es[j].Tool+"/"+es[j].Key
	})
	var out []CacheEntry
	for _, e := range es {
		if total <= budgetMB {
			break
		}
		delete(x.Entries, e.Tool+"/"+e.Key)
		total -= e.SizeMB
		out = append(out, e)
	}
	return out
}
