package agentchat

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/attach"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// The files a person attaches to a message (internal/attach). They are laid in
// the chat's folder, below files/, before a turn begins, and go with the folder.

// FileHost is a Host whose chats can be given files.
type FileHost interface {
	// Lacks are those of paths, below the chat's folder, that are not there.
	Lacks(ctx context.Context, chat string, paths []string) ([]string, error)
	// LayFile unpacks a tar with one file of size bytes into the chat's folder,
	// when all its files are most at most together: attach.ErrFull, attach.ErrDisk.
	LayFile(ctx context.Context, chat string, size, most int64, tar io.Reader) error
}

func chatFilePath(f fleetapi.ChatFile) string {
	return "files/" + f.ID + "/" + attach.FileName(f.Name)
}

// said is a message's text with what the agent is told of its files.
func said(x ledger.ChatMessage) string {
	var laid []attach.Laid
	for _, f := range x.Files {
		laid = append(laid, attach.Laid{ChatFile: f, Path: "./" + chatFilePath(f)})
	}
	return attach.Note(x.Text, laid, attach.AgainChat)
}

// errFiles is a turn that waits for its message's files, or, never, one that
// waits in vain; the text is for the person.
type errFiles struct {
	error
	never bool
}

// oldFiles is how long a turn waits for files of messages that had their answer.
const oldFiles = 3 * time.Minute

// layFiles brings what the chat's messages came with to where its turn runs.
// A new message is not given to the agent without its files; one that has had
// its answer keeps nothing back. waited says that it took the time to fetch one, there now or not.
func (m *Manager) layFiles(ctx context.Context, h Host, c Chat) (waited bool, _ error) {
	var files []fleetapi.ChatFile
	need := map[string]bool{} // by path: of a message without an answer
	for after := int64(0); ; {
		ms, more, err := m.Messages(c.ID, after)
		if err != nil {
			return false, err
		}
		for _, x := range ms {
			if after = x.ID; x.ID > c.Turn.Upto || m.inPod(&c) && c.foreign(x) {
				continue
			}
			for _, f := range x.Files {
				p := chatFilePath(f)
				if _, there := need[p]; !there {
					files = append(files, f)
				}
				need[p] = need[p] || x.ID > c.Answered
			}
		}
		if !more {
			break
		}
	}
	if len(files) == 0 {
		return false, nil
	}
	fh, ok := h.(FileHost)
	if !ok || m.File == nil {
		return false, errFiles{errors.New("files cannot be brought to its agent"), true}
	}
	var paths []string
	for _, f := range files {
		paths = append(paths, chatFilePath(f))
	}
	lctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	lacks, err := fh.Lacks(lctx, c.ID, paths)
	if err != nil {
		return false, err
	}
	missing := map[string]bool{}
	for _, p := range lacks {
		missing[p] = true
	}
	// What the new message waits for comes first. Old files have a time together: they keep it from nothing.
	slices.SortStableFunc(files, func(a, b fleetapi.ChatFile) int {
		first := func(f fleetapi.ChatFile) int {
			if need[chatFilePath(f)] {
				return 0
			}
			return 1
		}
		return first(a) - first(b)
	})
	old, stop := context.WithCancel(ctx)
	defer stop()
	for i, f := range files {
		p := chatFilePath(f)
		if !missing[p] {
			continue
		}
		if !need[p] && (i == 0 || need[chatFilePath(files[i-1])]) {
			defer time.AfterFunc(oldFiles, stop).Stop()
		}
		waited = true
		err := func() error {
			ctx := ctx
			if !need[p] {
				ctx = old
			}
			ctx, cancel := context.WithTimeout(ctx, 2*attach.TimeFor(f.Size))
			defer cancel()
			t, err := m.File(ctx, f.ID)
			if err != nil {
				return err
			}
			defer t.Close()
			return fh.LayFile(ctx, c.ID, f.Size, m.FilesMost, t)
		}()
		switch {
		case err == nil:
		case errors.Is(err, ErrUnready):
			return waited, err
		case !need[p]:
			m.Log("chat %s: a file of an earlier message, %s, is not there for its turn: %v", c.ID, f.ID, err)
		default:
			m.Log("chat %s: %s: %v", c.ID, f.ID, err)
			why := attach.ErrNotLaid
			for _, known := range []error{attach.ErrStore, attach.ErrDiffers, attach.ErrBad, attach.ErrFull, attach.ErrDisk} {
				if errors.Is(err, known) {
					why = known
				}
			}
			return waited, errFiles{fmt.Errorf("%s: %w", f.Name, why), why == attach.ErrDiffers || why == attach.ErrBad || why == attach.ErrFull}
		}
	}
	return waited, nil
}

// waitsForFiles keeps why a chat's turn does not begin, "" when it does.
func (m *Manager) waitsForFiles(chat, why string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.noFiles == nil {
		m.noFiles = map[string]string{}
	}
	if m.noFiles[chat] == why {
		return
	}
	if m.noFiles[chat] = why; why == "" {
		delete(m.noFiles, chat)
	}
	m.wake()
}

// withoutFiles ends a turn whose files could not be brought: another agent would lack them too. m.mu is held.
func (m *Manager) withoutFiles(x *Chat, why string, now time.Time) []ledger.ChatMessage {
	delete(m.noFiles, x.ID)
	x.Tries = tries
	out := m.failed(x, now)
	if len(out) > 0 {
		out[0].Text = "(The agent has not been given your message, because a file that came with it could not be brought to it. " +
			strings.TrimSuffix(why, ".") + ". The file is kept: send the message again.)"
	}
	return out
}

const lacksScript = `d="$1/$2"; shift 2
[ -e "$d/turns/ready" ] || exit 43
for p; do [ -f "$d/cwd/$p" ] && [ ! -L "$d/cwd/$p" ] || printf '%s\n' "$p"; done
`

// layFilesScript unpacks beside the chat's folder, which root alone writes, and then moves what came.
var layFilesScript = `umask 077
c="$1/$2" size=$3 most=$4
[ -e "$c/turns/ready" ] || exit 43
d="$c/cwd/files"
mkdir -p "$d" && chmod 755 "$d" || exit 1
` + attach.Room + `d=$c
set -eu
n=$(mktemp -d "$d/turns/files.XXXXXX"); trap 'rm -rf "$n"' EXIT
tar -xi --no-same-owner --no-same-permissions -C "$n"
find "$n" ! -type f ! -type d -delete
chmod -R go+rX,go-w "$n/files"
for f in "$n"/files/*; do
  to="$d/cwd/files/$(basename "$f")"
  rm -rf "$to"; mv "$f" "$to"
done
`

func (h Container) Lacks(ctx context.Context, chat string, paths []string) ([]string, error) {
	out, err := h.ready(h.sh(ctx, nil, lacksScript, append([]string{chat}, paths...)...))
	return strings.Fields(string(out)), err
}

func (h Container) LayFile(ctx context.Context, chat string, size, most int64, tar io.Reader) error {
	out, err := h.ready(h.sh(ctx, tar, layFilesScript, chat, attach.KB(size), attach.KB(most)))
	if err != nil {
		return err
	}
	return attach.RoomErr(out)
}
