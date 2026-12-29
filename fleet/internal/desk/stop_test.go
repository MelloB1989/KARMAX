package desk

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// stopDesk's claude is in a turn from its start until it reads an Escape; it keeps every byte it reads in got.
func stopDesk(t *testing.T, status string) (d *testDesk, got string) {
	t.Helper()
	d, got = newTestDesk(t), filepath.Join(t.TempDir(), "typed")
	cdir := filepath.Join(d.home, ".claude")
	os.MkdirAll(filepath.Join(cdir, "sessions"), 0o755)
	testexec.WriteScript(t, d.Claude, `#!/bin/sh
f='`+cdir+`/sessions/'$$.json
says() { printf '{"pid":%d,"sessionId":"%s","status":"%s","kind":"interactive"%s}\n' $$ "$2" "$1" "$3" > "$f.new"; mv "$f.new" "$f"; }
stty raw -echo
rule=$(printf '─%.0s' $(seq 60))
printf '\033[H\033[2Jtalk\r\n%s\r\n❯ my own words\r\n%s\r\n' "$rule" "$rule"
id=
for a; do [ "$p" != --session-id ] || id=$a; p=$a; done
says `+status+`
echo x >> '`+d.claude+`'
while c=$(dd bs=1 count=1 2>/dev/null | od -An -tx1 | tr -d ' \n'); [ -n "$c" ]; do
	printf %s "$c" >> '`+got+`'
	[ "$c" != 1b ] || says idle "$id"
done
`)
	d.create(fleetapi.DeskCreate{Name: "chat-1", Dir: "~/code", Owner: "friend@example.com"})
	return d, got
}

func TestStopIsOneEscape(t *testing.T) {
	t.Parallel()
	d, got := stopDesk(t, `busy "$id"`)
	asked := 0
	may := func() (func(), error) { asked++; return func() { t.Error("it is taken back") }, nil }
	var did bool
	eventually(t, "it runs, and is stopped", func() bool {
		var err error
		if did, err = d.Stop(context.Background(), "chat-1", may); err != nil {
			t.Log(err)
		}
		return did
	})
	if s := typed(got); s != "1b" || asked != 1 {
		t.Errorf("typed %q, asked %d times", s, asked)
	}
	// Its answer is over: another stop presses nothing, and the session is there.
	if did, err := d.Stop(context.Background(), "chat-1", may); did || err != nil || typed(got) != "1b" || asked != 1 {
		t.Errorf("once more: %v %v, typed %q", did, err, typed(got))
	}
	if l, err := d.List(context.Background(), 0); err != nil || !strings.Contains(fmt.Sprint(l), "chat-1") {
		t.Errorf("the session is gone: %v", err)
	}
}

func TestStopAsksFirst(t *testing.T) {
	t.Parallel()
	d, got := stopDesk(t, `busy "$id"`)
	no := errors.New("no right any more")
	eventually(t, "it is refused", func() bool {
		_, err := d.Stop(context.Background(), "chat-1", func() (func(), error) { return nil, no })
		return errors.Is(err, no)
	})
	if s := typed(got); s != "" {
		t.Errorf("typed %q", s)
	}
}

func TestStopLeavesADialog(t *testing.T) {
	t.Parallel()
	d, got := stopDesk(t, `waiting "$id" ',"waitingFor":"input needed"'`)
	eventually(t, "it is told", func() bool {
		_, err := d.Stop(context.Background(), "chat-1", nil)
		return errors.Is(err, ErrNotTaking)
	})
	if s := typed(got); s != "" {
		t.Errorf("typed %q", s)
	}
}

func TestInterrupted(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	line := `{"type":"user","timestamp":"2026-01-02T03:04:05.500Z","message":{"content":[{"type":"text","text":"[Request interrupted by user]"}]}}` + "\n"
	if !interrupted([]byte("half a line\n"+line), at) || interrupted([]byte(line), at.Add(time.Second)) || interrupted([]byte(strings.Replace(line, "user", "assistant", 1)), at) {
		t.Error("the line of a stop is not known from others")
	}
}

// Two people stop at one moment, and the next turn begins at once: the second does not end that one.
func TestTwoStopsEndOneAnswer(t *testing.T) {
	t.Parallel()
	d, got := stopDesk(t, `busy "$id"`)
	eventually(t, "it is in a turn", func() bool { busy, _, _, err := d.inTurn(context.Background(), "chat-1"); return busy && err == nil })
	leave, err := d.saying.enter(context.Background(), "chat-1")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan bool, 1)
	go func() {
		did, err := d.Stop(context.Background(), "chat-1", nil)
		if err != nil {
			t.Error(err)
		}
		done <- did
	}()
	time.Sleep(200 * time.Millisecond) // it waits behind the first, whose stop is done now
	d.noteStop("chat-1")
	leave()
	if <-done || typed(got) != "" {
		t.Errorf("the second one stopped the next answer: typed %q", typed(got))
	}
	if did, err := d.Stop(context.Background(), "chat-1", nil); !did || err != nil {
		t.Errorf("a stop that comes later: %v %v", did, err)
	}
}
