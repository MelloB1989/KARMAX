package server

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// A client that keeps what it has read asks for the end of a conversation, for
// what is older than it has, or for what came after it; and is told when the
// place it goes on from is no longer one.

const (
	pageFirst  = 256 << 10 // bytes read for a page from the end; four times as many as long as that is too little
	pagePieces = 8         // chatPieces that one page may read
)

// chatPage is what part of a conversation a client asks for: the last ones, or those before a cursor. Zero: what comes after one.
type chatPage struct {
	last   int
	before string
}

func (p chatPage) back() bool { return p.last > 0 }

// pageOf is the page a request to /messages asks for. With after, last means nothing: what came since is given whole.
func pageOf(r *http.Request) (p chatPage, err error) {
	q := r.URL.Query()
	n, err := intParam(r, "last")
	if err != nil {
		return p, err
	}
	p.before = q.Get("before")
	switch {
	case p.before != "" && q.Get("after") != "":
		return p, badRequest{errors.New("before and after: only one of them")}
	case q.Get("after") != "":
		return p, nil
	case p.before != "" && n == 0:
		n = chatMany
	}
	p.last = int(min(n, chatMany))
	return p, nil
}

// transcript reads at most limit bytes of a transcript that end at byte to, its
// end when that is below 0, and says where they begin.
type transcript func(to int64, limit int) (b []byte, from int64, err error)

// chatBack is about the last messages before a place, whole lines of the
// transcript, each with the cursor after it; the place behind them, and the one
// before them, "" when there is nothing.
func chatBack(read transcript, claude string, to int64, last int, seen chatReader) (ms []fleetapi.ChatMessage, end int64, older string, err error) {
	end = to
	limit := min(pageFirst, chatPiece)
	var back [][]fleetapi.ChatMessage // by line, the last first
	n, at := 0, to
	for spent := 0; n < last && at != 0 && spent < pagePieces*chatPiece; {
		b, from, err := read(at, limit+1) // and the end of the line before, which tells a line that is just as long
		if err != nil {
			return nil, 0, "", err
		}
		spent += len(b)
		b = b[:bytes.LastIndexByte(b, '\n')+1] // one that is being written is for the next time
		if end < 0 && len(b) > 0 {
			end = from + int64(len(b))
			at = end // it may grow meanwhile
		}
		was, stop := at, len(b)
		for stop > 0 && n < last {
			line := bytes.LastIndexByte(b[:stop-1], '\n') + 1
			if line == 0 && from > 0 { // maybe a part of one
				break
			}
			if stop-line <= chatPiece { // a longer one is passed over, as by who reads on
				if got := linePage(claude, b[line:stop], from+int64(line), seen); len(got) > 0 {
					back, n = append(back, got), n+len(got)
				}
			}
			stop = line
			at = from + int64(line)
		}
		switch {
		case n >= last:
		case from == 0:
			at = 0
		case at != was:
		case limit < chatPiece:
			limit = min(limit*4, chatPiece)
		default: // one line longer than a piece (an image): passed over
			at = from
		}
	}
	ms = []fleetapi.ChatMessage{}
	for i := len(back) - 1; i >= 0; i-- {
		ms = append(ms, back[i]...)
	}
	if at > 0 {
		older = deskPos{claude: claude, at: at}.String()
	}
	return ms, max(end, 0), older, nil
}

// linePage is one line's messages, each with the cursor after it.
func linePage(claude string, line []byte, at int64, seen chatReader) []fleetapi.ChatMessage {
	ms, _ := chatMessagesAs(line, at, seen)
	for i := range ms {
		p := deskPos{claude: claude, at: at, had: i + 1}
		if i == len(ms)-1 {
			p = deskPos{claude: claude, at: at + int64(len(line))}
		}
		ms[i].Cursor = p.String()
	}
	return ms
}

// pageBefore is chatBack for what a client asks: before a cursor, which may be
// in the middle of a line, or the end. begins: the place is no longer one.
func pageBefore(read transcript, line func(at int64) ([]byte, error), claude string, p chatPage, seen chatReader) (out fleetapi.ChatMessages, begins bool, err error) {
	to := deskPos{claude: claude, at: -1}
	if p.before != "" {
		if to, err = parseDeskPos(p.before); err != nil {
			return out, false, err
		}
		if to.claude != claude {
			return out, true, nil
		}
		if good, err := isPlace(read, to.at); err != nil || !good {
			return out, true, err
		}
	}
	var some []fleetapi.ChatMessage
	if to.had > 0 {
		b, err := line(to.at)
		if err != nil {
			return out, false, err
		}
		if end := bytes.IndexByte(b, '\n') + 1; end > 0 {
			some = linePage(claude, b[:end], to.at, seen)
			some = some[:min(to.had, len(some))]
		}
	}
	ms, end, older, err := chatBack(read, claude, to.at, max(p.last-len(some), 1), seen)
	if err != nil {
		return out, false, err
	}
	out.Messages, out.Older = append(ms, some...), &older
	if out.Cursor = p.before; out.Cursor == "" {
		out.Cursor = deskPos{claude: claude, at: end}.String()
	}
	return out, false, nil
}

// isPlace says that a transcript has a line's beginning at a byte: not one that
// was cut, or written anew, since a client was told of it. In the middle of a
// line only one longer than a piece has a place (chatAfter).
func isPlace(read transcript, at int64) (bool, error) {
	if at == 0 {
		return true, nil
	}
	b, from, err := read(at, 1)
	if err != nil || from+int64(len(b)) != at || len(b) == 0 {
		return false, err
	}
	if b[0] == '\n' {
		return true, nil
	}
	b, from, err = read(at, chatPiece)
	return err == nil && from+int64(len(b)) == at && len(b) == chatPiece && bytes.IndexByte(b, '\n') < 0, err
}

// wrongOnce are in a transcript whose reader was once given a message as a person's that Claude Code wrote.
var wrongOnce = [][]byte{[]byte(`"isCompactSummary":true`), []byte("<local-command-std"), []byte("<bash-std"), []byte("<command-name>"), []byte("[Request interrupted by user")}

// gaveWrong says that a client has such a message, maybe: its place is from
// before they were left out, and there is one before it. It begins anew then,
// once, as it goes on from a marked place after that.
func gaveWrong(ctx context.Context, d ChatDesk, s fleetapi.DeskSession, pos deskPos) (bool, error) {
	if pos.marked || pos.at == 0 {
		return false, nil
	}
	const over = 64 // what is looked for may lie across two pieces
	for at := int64(0); at < pos.at; at += chatPiece - over {
		b, err := d.TranscriptFrom(ctx, s.User, s.Claude, at, int(min(chatPiece, pos.at-at)))
		if errors.Is(err, os.ErrNotExist) || err == nil && len(b) == 0 {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		for _, w := range wrongOnce {
			if bytes.Contains(b, w) {
				return true, nil
			}
		}
	}
	return false, nil
}

// transcriptOf is a desk session's.
func transcriptOf(ctx context.Context, d ChatDesk, s fleetapi.DeskSession) transcript {
	return func(to int64, limit int) ([]byte, int64, error) {
		return d.TranscriptBefore(ctx, s.User, s.Claude, to, limit)
	}
}

// chatPageOf is a page from the end of a desk session.
func chatPageOf(ctx context.Context, d ChatDesk, s fleetapi.DeskSession, p chatPage) (fleetapi.ChatMessages, error) {
	none := ""
	empty := fleetapi.ChatMessages{Messages: []fleetapi.ChatMessage{}, Older: &none, Status: chatStatus(s)}
	if s.Claude == "" {
		if p.before != "" {
			_, err := parseDeskPos(p.before)
			empty.Anew = true
			return empty, err
		}
		return empty, nil
	}
	line := func(at int64) ([]byte, error) { return d.TranscriptFrom(ctx, s.User, s.Claude, at, chatPiece) }
	seen := deskSeen(ctx, d, s)
	seen.ends = map[string]callEnd{}
	out, begins, err := pageBefore(transcriptOf(ctx, d, s), line, s.Claude, p, seen)
	switch {
	case errors.Is(err, os.ErrNotExist): // nothing was said yet
		if p.before == "" {
			empty.Cursor = deskPos{claude: s.Claude}.String()
		}
		return empty, nil
	case err != nil:
		return out, err
	case begins:
		empty.Anew = true
		return empty, nil
	}
	out.Status = chatStatus(s)
	from := int64(0)
	if older, err := parseDeskPos(*out.Older); err == nil {
		from = older.at
	}
	out.Ended = endedCalls(ctx, d, s, from, out.Messages, seen)
	return out, nil
}

// streamLast is how many messages a client of a stream wants to be sent at
// most of what came since its cursor, 0 for all. When there are more it is
// told to begin anew, and reads the last ones.
func streamLast(r *http.Request) (int, error) {
	n, err := intParam(r, "last")
	if err != nil {
		return 0, err
	}
	if n > 0 && streamFrom(r) == "" {
		return 0, nil
	}
	return int(min(n, chatMany)), nil
}

func badPage(what, s string) error {
	return badRequest{fmt.Errorf("%s %q: want a cursor of an earlier answer", what, clip(s))}
}
