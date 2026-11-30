package resources

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/MelloB1989/karmax/internal/sources"
)

// Watch defaults: the disk is low below 10% free or 20 GB free, whichever is
// the larger amount.
const (
	DefaultMinFreePercent = 10
	DefaultMinFreeGB      = 20
)

// DirSize is one directory and how much it holds.
type DirSize struct {
	Path string
	MB   int64
}

// Watch looks after the disk KARMAX runs on, and says so — once a day at
// most — before it fills.
type Watch struct {
	// StateDir is KARMAX's data directory; its disk is the one watched, and
	// its largest directories are named in the warning. Home's top level is
	// named too.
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
	// Sizes lists a directory's immediate children by size. Nil uses du.
	Sizes func(ctx context.Context, dir string) ([]DirSize, error)
	// Get and Set remember the day the warning last went out, so a restart
	// does not send it again. Nil keeps it in this process only.
	Get func(group, key string) (string, bool, error)
	Set func(group, key, value string, ttl time.Duration) error
	// Publish sends the event (through the sources path).
	Publish func(sources.Event) error
	Now     func() time.Time

	lastDay string
}

const watchGroup, watchKey = "host-watch", "disk-low"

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

// Check reads the disk and, when it is low and today's warning has not gone
// out, publishes it. It reports whether it did.
func (w *Watch) Check(ctx context.Context) (bool, error) {
	now := time.Now()
	if w.Now != nil {
		now = w.Now()
	}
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
	day := now.Format("2006-01-02")
	if w.sentOn(day) {
		return false, nil
	}

	pct := float64(free) * 100 / float64(max64(total, 1))
	title := fmt.Sprintf("KARMAX host disk is low: %s free (%.0f%%), under the %s line", gb(free), pct, gb(limit))
	var sb strings.Builder
	fmt.Fprintf(&sb, "The disk holding %s has %s free of %s. When it fills, writes and logins break. Clean up:\n", w.StateDir, gb(free), gb(total))
	sizes := w.Sizes
	if sizes == nil {
		sizes = duSizes
	}
	largest := map[string][]DirSize{}
	for _, dir := range []string{w.StateDir, w.Home} {
		if dir == "" || largest[dir] != nil {
			continue
		}
		ds, err := sizes(ctx, dir)
		if err != nil || len(ds) == 0 {
			continue
		}
		largest[dir] = ds
		fmt.Fprintf(&sb, "\nLargest under %s:\n", dir)
		for _, d := range top(ds, 6) {
			fmt.Fprintf(&sb, "- %s  %s\n", d.Path, gb(d.MB))
		}
	}

	data := map[string]any{"free_mb": free, "total_mb": total, "threshold_mb": limit}
	for dir, ds := range largest {
		var names []string
		for _, d := range top(ds, 6) {
			names = append(names, d.Path)
		}
		data["largest:"+dir] = names
	}
	ev := sources.Event{
		Source: "host", Account: w.account(), Type: "disk.low",
		Key: "disk-low:" + day, Title: title, Summary: strings.TrimSpace(sb.String()),
		At: now, Urgent: true, Data: data,
	}
	if w.Publish != nil {
		if err := w.Publish(ev); err != nil {
			return false, fmt.Errorf("host-watch: publish: %w", err)
		}
	}
	w.markSent(day)
	return true, nil
}

func (w *Watch) account() string {
	if w.Account != "" {
		return w.Account
	}
	return "self"
}

func (w *Watch) sentOn(day string) bool {
	if w.lastDay == day {
		return true
	}
	if w.Get != nil {
		if v, ok, err := w.Get(watchGroup, watchKey); err == nil && ok && v == day {
			w.lastDay = day
			return true
		}
	}
	return false
}

func (w *Watch) markSent(day string) {
	w.lastDay = day
	if w.Set != nil {
		_ = w.Set(watchGroup, watchKey, day, 72*time.Hour)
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

func statfs(path string) (int64, int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, err
	}
	bs := int64(st.Bsize)
	return int64(st.Blocks) * bs / (1 << 20), int64(st.Bavail) * bs / (1 << 20), nil
}

// duSizes lists dir's immediate children by size, on dir's own filesystem.
// Unreadable entries are skipped rather than failing the list.
func duSizes(ctx context.Context, dir string) ([]DirSize, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	var out bytes.Buffer
	cmd := exec.CommandContext(ctx, "nice", "du", "-x", "-k", "-d", "1", dir)
	cmd.Stdout = &out
	_ = cmd.Run() // du exits non-zero on any unreadable entry; what it printed still counts
	clean := filepath.Clean(dir)
	var ds []DirSize
	sc := bufio.NewScanner(&out)
	for sc.Scan() {
		f := strings.SplitN(sc.Text(), "\t", 2)
		if len(f) != 2 || filepath.Clean(f[1]) == clean {
			continue
		}
		kb, err := strconv.ParseInt(f[0], 10, 64)
		if err != nil {
			continue
		}
		ds = append(ds, DirSize{Path: f[1], MB: kb / 1024})
	}
	if len(ds) == 0 && ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return ds, nil
}
