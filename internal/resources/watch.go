package resources

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/MelloB1989/karmax/internal/safety"
	"github.com/MelloB1989/karmax/internal/sources"
)

// Watch defaults: the disk is low below 10% free or 20 GB free, whichever is
// the larger amount.
const (
	DefaultMinFreePercent = 10
	DefaultMinFreeGB      = 20
)

// pageEvery is how far apart two disk warnings are, at least.
const pageEvery = 24 * time.Hour

// ErrPartial is returned by a Sizes walk that was cut short, beside what it
// did list.
var ErrPartial = errors.New("the walk was cut short")

// DirSize is one directory and how much it holds.
type DirSize struct {
	Path string
	MB   int64
}

// Watch looks after the disk KARMAX runs on, and says so — at most once in
// 24 hours — before it fills.
type Watch struct {
	// StateDir is KARMAX's data directory; its disk is the one watched, and
	// its largest directories are named in the warning. Home's top level is
	// named too, without walking the state directory a second time.
	StateDir string
	Home     string
	// MinFreePercent and MinFreeGB set the threshold; zero takes the default.
	MinFreePercent float64
	MinFreeGB      float64
	// Account names this host in the event (sources.Event.Account).
	Account string

	// Disk reports a path's filesystem size and free space in MB. Nil uses
	// statfs.
	Disk func(path string) (totalMB, freeMB int64, err error)
	// Sizes lists a directory's immediate children by size, or the named
	// entries when there are any. ErrPartial beside a list says the walk
	// was cut short. Nil uses du.
	Sizes func(ctx context.Context, dir string) ([]DirSize, error)
	// Get and Set keep when the warning last went out, as a second record
	// beside the marker file (see Start). Nil keeps only the marker.
	Get func(group, key string) (string, bool, error)
	Set func(group, key, value string, ttl time.Duration) error
	// Publish sends the event (through the sources path).
	Publish func(sources.Event) error
	Now     func() time.Time

	mu      sync.Mutex
	last    time.Time      // when the warning last went out, as far as known
	pending *sources.Event // a warning whose publish failed, sent as it was
}

const watchGroup, watchKey = "host-watch", "disk-low"

// markerName is the file in the state directory whose modification time is
// when the warning last went out. Made while the disk has room (Start) so
// that recording a warning on a full disk needs no new block: updating a
// file's times works when writing one does not.
const markerName = ".host-watch-paged"

// Start makes the marker file, while the disk still has room. Safe to call
// more than once.
func (w *Watch) Start() {
	p := w.marker()
	if p == "" {
		return
	}
	if _, err := os.Stat(p); err == nil {
		return
	}
	if f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		f.Close()
		// A new marker records nothing yet.
		_ = os.Chtimes(p, time.Unix(0, 0), time.Unix(0, 0))
	}
}

func (w *Watch) marker() string {
	if w.StateDir == "" {
		return ""
	}
	return filepath.Join(w.StateDir, markerName)
}

// Threshold is the free space, in MB, below which the disk counts as low.
func (w *Watch) Threshold(totalMB int64) int64 {
	pct, gbMin := w.MinFreePercent, w.MinFreeGB
	if pct <= 0 {
		pct = DefaultMinFreePercent
	}
	if gbMin <= 0 {
		gbMin = DefaultMinFreeGB
	}
	byPct := int64(float64(totalMB) * pct / 100)
	byGB := int64(gbMin * 1024)
	if byPct > byGB {
		return byPct
	}
	return byGB
}

// Check reads the disk and, when it is low and no warning went out in the
// last 24 hours, publishes one. It reports whether it did, and an error when
// the disk could not be read or the warning not sent; the caller logs that
// and carries on — the next check tries again, without walking the disk
// again for a warning already composed.
func (w *Watch) Check(ctx context.Context) (bool, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := time.Now()
	if w.Now != nil {
		now = w.Now()
	}
	if w.pending == nil {
		disk := w.Disk
		if disk == nil {
			disk = statfs
		}
		total, free, err := disk(w.StateDir)
		if err != nil {
			return false, fmt.Errorf("host-watch: %w", err)
		}
		limit := w.Threshold(total)
		if free >= limit {
			return false, nil
		}
		if last := w.lastPaged(now); !last.IsZero() && now.Sub(last) < pageEvery {
			return false, nil
		}
		ev := w.compose(ctx, now, total, free, limit)
		w.pending = &ev
	}
	if w.Publish != nil {
		if err := w.Publish(*w.pending); err != nil {
			return false, fmt.Errorf("host-watch: publish: %w", err)
		}
	}
	w.pending = nil
	w.markPaged(now)
	return true, nil
}

// compose walks the disk, once, for what to name.
func (w *Watch) compose(ctx context.Context, now time.Time, total, free, limit int64) sources.Event {
	pct := float64(free) * 100 / float64(max64(total, 1))
	title := fmt.Sprintf("KARMAX host disk is low: %s free (%.0f%%), under the %s line", gb(free), pct, gb(limit))
	var sb strings.Builder
	fmt.Fprintf(&sb, "The disk holding %s has %s free of %s. When it fills, writes and logins break. Clean up:\n", w.StateDir, gb(free), gb(total))
	sizes := w.Sizes
	if sizes == nil {
		sizes = duSizes
	}
	data := map[string]any{"free_mb": free, "total_mb": total, "threshold_mb": limit}
	for _, dir := range []string{w.StateDir, w.Home} {
		if dir == "" || (dir == w.Home && filepath.Clean(w.Home) == filepath.Clean(w.StateDir)) {
			continue
		}
		var ds []DirSize
		var err error
		if dir == w.Home && w.Sizes == nil {
			// Home's top level, less the state directory just walked.
			ds, err = duEntries(ctx, w.Home, filepath.Clean(w.StateDir))
		} else {
			ds, err = sizes(ctx, dir)
		}
		if len(ds) == 0 {
			continue
		}
		partial := ""
		if errors.Is(err, ErrPartial) {
			partial = " (partial: the walk was cut short, so these are what it reached)"
		}
		fmt.Fprintf(&sb, "\nLargest under %s%s:\n", dir, partial)
		var names []string
		for _, d := range top(ds, 6) {
			fmt.Fprintf(&sb, "- %s  %s\n", d.Path, gb(d.MB))
			names = append(names, d.Path)
		}
		data["largest:"+dir] = names
	}
	return sources.Event{
		Source: "host", Account: w.account(), Type: "disk.low",
		Key: "disk-low:" + now.Format("2006-01-02T15"), Title: title, Summary: strings.TrimSpace(sb.String()),
		At: now, Urgent: true, Data: data,
	}
}

func (w *Watch) account() string {
	if w.Account != "" {
		return w.Account
	}
	return "self"
}

// lastPaged is the latest record of a warning: this process's, the marker's
// or the store's. A record later than now counts as none: a clock that was
// briefly ahead must not mute the watch until that date.
func (w *Watch) lastPaged(now time.Time) time.Time {
	var last time.Time
	consider := func(t time.Time) {
		if t.After(now.Add(time.Minute)) {
			return
		}
		if t.After(last) {
			last = t
		}
	}
	consider(w.last)
	if p := w.marker(); p != "" {
		if st, err := os.Stat(p); err == nil {
			consider(st.ModTime())
		}
	}
	if w.Get != nil {
		if v, ok, err := w.Get(watchGroup, watchKey); err == nil && ok {
			if t, perr := time.Parse(time.RFC3339, v); perr == nil {
				consider(t)
			}
		}
	}
	return last
}

// markPaged records a warning wherever it can: in this process always, on
// the marker by its times (which needs no free block), and in the store.
func (w *Watch) markPaged(now time.Time) {
	w.last = now
	if p := w.marker(); p != "" {
		if err := os.Chtimes(p, now, now); err != nil {
			if f, cerr := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o600); cerr == nil {
				f.Close()
				_ = os.Chtimes(p, now, now)
			}
		}
	}
	if w.Set != nil {
		_ = w.Set(watchGroup, watchKey, now.Format(time.RFC3339), 2*pageEvery)
	}
}

func top(ds []DirSize, n int) []DirSize {
	out := append([]DirSize(nil), ds...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].MB > out[j].MB })
	if len(out) > n {
		out = out[:n]
	}
	return out
}

func max64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}

// walkTimeout bounds one du.
var walkTimeout = 2 * time.Minute

// duSizes lists dir's immediate children by size, on dir's own filesystem.
func duSizes(ctx context.Context, dir string) ([]DirSize, error) {
	return runDu(ctx, []string{"-x", "-k", "-d", "1", dir}, filepath.Clean(dir))
}

// duEntries sizes dir's top-level entries except skip, each as a whole.
func duEntries(ctx context.Context, dir, skip string) ([]DirSize, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	args := []string{"-x", "-k", "-s"}
	n := 0
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if filepath.Clean(p) == skip || e.Type()&os.ModeSymlink != 0 {
			continue
		}
		args = append(args, p)
		n++
	}
	if n == 0 {
		return nil, nil
	}
	return runDu(ctx, args, "")
}

// runDu runs du under nice (and ionice's idle class where there is one),
// bounded by walkTimeout, and parses what it
// printed. Unreadable entries are skipped rather than failing the list; a
// walk that ran out of time returns what it reached with ErrPartial.
func runDu(ctx context.Context, args []string, self string) ([]DirSize, error) {
	ctx, cancel := context.WithTimeout(ctx, walkTimeout)
	defer cancel()
	var out bytes.Buffer
	argv := append([]string{"nice", "du"}, args...)
	if p, err := exec.LookPath("ionice"); err == nil {
		argv = append([]string{p, "-c", "3"}, argv...)
	}
	cmd := safety.Command(ctx, argv[0], argv[1:]...)
	ownGroup(cmd)
	cmd.WaitDelay = time.Second
	cmd.Stdout = &out
	_ = cmd.Run() // du exits non-zero on any unreadable entry; what it printed still counts
	var ds []DirSize
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		f := strings.SplitN(sc.Text(), "\t", 2)
		if len(f) != 2 || (self != "" && filepath.Clean(f[1]) == self) {
			continue
		}
		kb, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			continue
		}
		ds = append(ds, DirSize{Path: f[1], MB: kb / 1024})
	}
	if ctx.Err() != nil {
		return ds, ErrPartial
	}
	return ds, nil
}
