//go:build darwin

package desk

import (
	"context"
	"errors"
	"path/filepath"
	"time"

	"golang.org/x/sys/unix"
)

// rewatchEvery is how often a watched directory not there yet is looked for.
var rewatchEvery = 5 * time.Second

// wakeGap is the least time between two touches: the first is at once, a burst's rest one more.
const wakeGap = 50 * time.Millisecond

// waitEvery bounds a wait for events, so that the end of ctx is seen.
const waitEvery = time.Second

const wakeNotes = unix.NOTE_WRITE | unix.NOTE_DELETE | unix.NOTE_RENAME | unix.NOTE_REVOKE

// wake touches the list when an entry of the sessions or notes directory
// changes, until ctx ends. kqueue does not name the entry: any change wakes.
func (m *Manager) wake(ctx context.Context) {
	kq, err := unix.Kqueue()
	if err != nil {
		m.logf("watch: %v; the list is looked at every %s", err, SnapEvery)
		return
	}
	defer unix.Close(kq)
	var sessions string
	if m.ClaudeDir != "" {
		sessions = filepath.Join(m.ClaudeDir, "sessions")
	}
	watched := map[int]string{} // the directory's fd → the directory
	defer func() {
		for fd := range watched {
			unix.Close(fd)
		}
	}()
	add := func() bool {
		all := true
		for _, dir := range []string{sessions, m.notesDir()} {
			if dir == "" || watchingFD(watched, dir) {
				continue
			}
			fd, err := unix.Open(dir, unix.O_EVTONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			if err != nil {
				all = false
				continue
			}
			var ev unix.Kevent_t
			unix.SetKevent(&ev, fd, unix.EVFILT_VNODE, unix.EV_ADD|unix.EV_CLEAR)
			ev.Fflags = wakeNotes
			if _, err := unix.Kevent(kq, []unix.Kevent_t{ev}, nil, nil); err != nil {
				unix.Close(fd)
				all = false
				continue
			}
			watched[fd] = dir
		}
		return all
	}
	events := make([]unix.Kevent_t, 16)
	wait := unix.NsecToTimespec(int64(waitEvery))
	var looked time.Time
	complete := false
	for first := true; ctx.Err() == nil; first = false {
		if !complete && time.Since(looked) >= rewatchEvery {
			had := len(watched)
			complete, looked = add(), time.Now()
			if len(watched) > had && !first {
				m.touch() // a directory watched late: what was written before is looked at
			}
		}
		n, err := unix.Kevent(kq, nil, events, &wait)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			m.logf("watch: %v; the list is looked at every %s", err, SnapEvery)
			return
		}
		if n == 0 {
			continue
		}
		for _, ev := range events[:n] {
			if ev.Fflags&(unix.NOTE_DELETE|unix.NOTE_RENAME|unix.NOTE_REVOKE) != 0 { // its directory went: watched again once back
				fd := int(ev.Ident)
				delete(watched, fd)
				unix.Close(fd)
				complete = false
			}
		}
		m.touch()
		time.Sleep(wakeGap) // the rest of a burst is read, and looked at, together
	}
}

func watchingFD(watched map[int]string, dir string) bool {
	for _, d := range watched {
		if d == dir {
			return true
		}
	}
	return false
}
