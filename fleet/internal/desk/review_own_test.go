package desk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// between has script run once, as somebody at the terminal, right after fleetd
// loaded its next paste: it has looked at the empty box, and not pasted yet.
// In script, t is tmux with the desk's socket.
func (d *testDesk) between(t *testing.T, script string) {
	t.Helper()
	dir := t.TempDir()
	once := filepath.Join(dir, "once")
	if err := os.WriteFile(once, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	next, wrap := d.Manager.Tmux, filepath.Join(dir, "tmux")
	testexec.WriteScript(t, wrap, `#!/bin/sh
case " $* " in *" load-buffer "*) ;; *) exec '`+next+`' "$@" ;; esac
'`+next+`' "$@" || exit
[ -e '`+once+`' ] || exit 0
rm '`+once+`'
s=$3
t() { tmux -u -L "$s" "$@"; }
`+script+`
sleep 0.5
`)
	d.Manager.Tmux = wrap
}

// Somebody pastes lines of their own just before fleetd does. fleetd sees that
// and pastes nothing, so what stands there is not fleetd's to take out.
func TestReviewAPersonsPasteIsNotTakenOut(t *testing.T) {
	t.Parallel()
	d, got, _ := leftDesk(t)
	d.between(t, `printf 'my\nown\nfive\nlines\nhere' | t load-buffer -b mine -
t paste-buffer -d -p -r -b mine -t =chat-1:`)
	if err := d.Say(context.Background(), "chat-1", "one\ntwo\nthree\nfour\nfive", nil); !errors.Is(err, errTyping) {
		t.Errorf("said over it: %v", err)
	}
	d.boxIs(t, "[Pasted text #1 +4 lines]")
	if typed(got) != "" {
		t.Errorf("sent %s", typed(got))
	}
}

// The placeholder of a long line is not that of a short message.
func TestReviewAShortMessageHasNoPlaceholder(t *testing.T) {
	if isWhole("[Pasted text #1]", "hello ") {
		t.Error("somebody's long paste counts as fleetd's \"hello\"")
	}
}

// Somebody begins to type just before fleetd pastes: the message is refused.
// Tried again, it must not press Enter on their words because they are a part of it.
func TestReviewAPersonsWordsAreNotSentByTheNextTry(t *testing.T) {
	t.Parallel()
	d, got, _ := leftDesk(t)
	d.between(t, `t send-keys -t =chat-1: -l he`)
	for range 2 {
		if err := d.Say(context.Background(), "chat-1", "hello", nil); !errors.Is(err, errTyping) {
			t.Errorf("said over it: %v", err)
		}
	}
	if typed(got) != "" {
		t.Errorf("sent %s", typed(got))
	}
}

// Taking a message out stops half way: a dialog came, or tmux did not answer.
// Tried again, the message goes whole or not at all, never its first line alone.
func TestReviewAHalfTakenOutMessageIsNotSentAsWhole(t *testing.T) {
	t.Parallel()
	d, got, refuse := leftDesk(t)
	dir := t.TempDir()
	next, wrap, cut := d.Manager.Tmux, filepath.Join(dir, "tmux"), filepath.Join(dir, "cut")
	testexec.WriteScript(t, wrap, `#!/bin/sh
for a; do :; done
if [ -e '`+refuse+`' ]; then
	[ ! -e '`+cut+`' ] || case " $* " in *" capture-pane "*) exit 1 ;; esac
	if [ "$a" = C-u ]; then '`+next+`' "$@"; : > '`+cut+`'; exit 0; fi
fi
exec '`+next+`' "$@"
`)
	d.Manager.Tmux = wrap
	if err := os.WriteFile(refuse, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	const text = "Delete the old shop\nonly after the backup"
	if err := d.Say(context.Background(), "chat-1", text, nil); err == nil {
		t.Fatal("a refused Enter is no error")
	}
	os.Remove(refuse)
	err := d.Say(context.Background(), "chat-1", text, nil)
	if s := typed(got); s != "" && s != "\"Delete the old shop\\nonly after the backup \"\n" {
		t.Errorf("sent %s, and Say says %v", s, err)
	}
}
