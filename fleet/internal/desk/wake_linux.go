//go:build linux

package desk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// rewatchEvery is how often a watched directory not there yet is looked for.
var rewatchEvery = 5 * time.Second

// wakeGap is the least time between two touches: the first is at once, a burst's rest one more.
const wakeGap = 50 * time.Millisecond

const wakeMask = unix.IN_CLOSE_WRITE | unix.IN_MOVED_TO | unix.IN_DELETE | unix.IN_ONLYDIR | unix.IN_EXCL_UNLINK

// wake touches the list when a session file or a hook's note is written, until ctx ends.
func (m *Manager) wake(ctx context.Context) {
	fd, err := unix.InotifyInit1(unix.IN_NONBLOCK | unix.IN_CLOEXEC)
	if err != nil {
		m.logf("watch: %v; the list is looked at every %s", err, SnapEvery)
		return
	}
	f := os.NewFile(uintptr(fd), "inotify") // pollable, so Close ends a Read
	stop := context.AfterFunc(ctx, func() { f.Close() })
	defer func() {
		if stop() {
			f.Close()
		}
	}()
	rc, err := f.SyscallConn()
	if err != nil {
		return
	}
	var sessions string
	if m.ClaudeDir != "" {
		sessions = filepath.Join(m.ClaudeDir, "sessions")
	}
	watched := map[int32]string{}
	add := func() bool {
		all := true
		for _, dir := range []string{sessions, m.notesDir()} {
			if dir == "" || watching(watched, dir) {
				continue
			}
			var wd int
			var aerr error
			if cerr := rc.Control(func(fd uintptr) { wd, aerr = unix.InotifyAddWatch(int(fd), dir, wakeMask) }); cerr != nil || aerr != nil {
				all = false
				continue
			}
			watched[int32(wd)] = dir
		}
		return all
	}
	buf := make([]byte, 64*(unix.SizeofInotifyEvent+unix.NAME_MAX+1))
	for first := true; ctx.Err() == nil; first = false {
		had := len(watched)
		deadline := time.Time{}
		if !add() {
			deadline = time.Now().Add(rewatchEvery)
		}
		if len(watched) > had && !first {
			m.touch() // a directory watched late: what was written before is looked at
		}
		f.SetReadDeadline(deadline)
		n, err := f.Read(buf)
		if errors.Is(err, os.ErrDeadlineExceeded) {
			continue
		}
		if err != nil {
			if ctx.Err() == nil {
				m.logf("watch: %v; the list is looked at every %s", err, SnapEvery)
			}
			return
		}
		if !woken(buf[:n], watched, sessions) {
			continue
		}
		m.touch()
		time.Sleep(wakeGap) // the rest of a burst is read, and looked at, together
	}
}

// woken says whether events may change the list; .key files and dot-named temp files do not.
func woken(b []byte, watched map[int32]string, sessions string) bool {
	hit := false
	for len(b) >= unix.SizeofInotifyEvent {
		ev := (*unix.InotifyEvent)(unsafe.Pointer(&b[0]))
		end := unix.SizeofInotifyEvent + int(ev.Len)
		if end > len(b) {
			break
		}
		name := strings.TrimRight(string(b[unix.SizeofInotifyEvent:end]), "\x00")
		b = b[end:]
		switch {
		case ev.Mask&unix.IN_Q_OVERFLOW != 0:
			hit = true
		case ev.Mask&unix.IN_IGNORED != 0: // its directory went: watched again once back
			delete(watched, ev.Wd)
			hit = true
		case name == "" || strings.HasPrefix(name, "."):
		case watched[ev.Wd] == sessions:
			hit = hit || strings.HasSuffix(name, ".json")
		default:
			hit = true
		}
	}
	return hit
}

func watching(watched map[int32]string, dir string) bool {
	for _, d := range watched {
		if d == dir {
			return true
		}
	}
	return false
}
