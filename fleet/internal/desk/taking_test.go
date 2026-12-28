package desk

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/testexec"
)

// Taking says why without a key: an empty box takes a message, and somebody's words or a dialog do not.
func TestTaking(t *testing.T) {
	t.Parallel()
	for draft, want := range map[string]string{
		"":                                  "",
		"delete the old backups, but first": fleetapi.WhyBox,
		"[Pasted text #1 +20 lines]":        fleetapi.WhyBox,
		"/clear":                            fleetapi.WhyStarting, // no box to see, in a session this young
	} {
		t.Run(draft, func(t *testing.T) {
			t.Parallel()
			d, name, got := newTestDesk(t), "", filepath.Join(t.TempDir(), "typed")
			cdir := filepath.Join(d.home, ".claude")
			testexec.WriteScript(t, d.Claude, `#!/bin/sh
stty raw -echo
printf '\033[?2004h\033[H\033[2J`+rule+`\r\n❯ `+draft+`\r\n`+rule+`\r\n'
mkdir -p '`+cdir+`/sessions'
printf '{"pid":%d,"sessionId":"%s","status":"idle","name":"x"}\n' $$ "$2" > '`+cdir+`/sessions/'$$.json
cat > '`+got+`'
`)
			name = d.create(fleetapi.DeskCreate{Name: "lead-shop", Dir: "~/code"}).Name
			var why string
			eventually(t, "an answer", func() bool {
				var err error
				why, err = d.Taking(context.Background(), name)
				return err == nil && why == want
			})
			if why != want || typed(got) != "" {
				t.Errorf("%q, want %q; keys %q", why, want, typed(got))
			}
		})
	}
	if _, err := newTestDesk(t).Taking(context.Background(), "none"); !errors.Is(err, ErrNoSession) {
		t.Errorf("no session: %v", err)
	}
}

// What became of a text is read from the mark that Say leaves, and from the box.
func TestTyped(t *testing.T) {
	t.Parallel()
	const text = "From: Ada Example <ada@example.com> (operator, app)\nhello there"
	mark := func(s string) string { return fmt.Sprintf("%x", sha256.Sum256([]byte(plainMessage(s)))) }
	for name, k := range map[string]struct {
		box, mark string
		want      Typed
	}{
		"nothing was typed":         {"", "", TypedNot},
		"another text was typed":    {"", mark("another"), TypedNot},
		"it stands there":           {`From: Ada Example <ada@example.com> (operator, app)\r\n  hello there`, mark(text), TypedStands},
		"it stands there, as paste": {"[Pasted text #1 +2 lines]", mark(text), TypedStands},
		"another's paste":           {"[Pasted text #2 +2 lines]", mark(text), TypedGone},
		"words beside it":           {`From: Ada Example <ada@example.com> (operator, app)\r\n  hello there or not`, mark(text), TypedStands},
		"the box is empty":          {"", mark(text), TypedGone},
		"somebody else's words":     {"what I was about to say", mark(text), TypedGone},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, s, _ := draftDesk(t, k.box)
			if k.mark != "" {
				d.tmux("set-option", "-p", "-t", "="+s+":", "@fleet_typed", k.mark)
				d.tmux("set-option", "-p", "-t", "="+s+":", "@fleet_paste", "[Pastedtext#1+2lines]")
			}
			if got, err := d.Typed(context.Background(), s, text); err != nil || got != k.want {
				t.Errorf("%v %v, want %v", got, err, k.want)
			}
		})
	}
}
