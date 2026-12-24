package github

import (
	"errors"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// With KARMAX_COMMS_SEND_ONCE=1 a comment goes through the one send guard: a
// re-run turn or a retried step posting the same words is refused, and
// GitHub sees one comment. Off, both are posted as before.
func TestACommentIsPostedOnceWithTheSwitchOn(t *testing.T) {
	st, err := store.New(filepath.Join(t.TempDir(), "karmax.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	comms.NewManager(bus.NewLog(st, store.DefaultWorkspace, zap.NewNop()), st, zap.NewNop())

	post := func() error {
		h := newActHub(t)
		h.grant("octo-work", "contoso/app", "push")
		a, _ := newActor(h, "octo-work")
		in := map[string]any{"repo": "contoso/app", "number": 12, "body": "Fixed in the next release."}
		_, err1 := run(t, a, "github.reply", in)
		_, err2 := run(t, a, "github.reply", in)
		if n := len(h.writes()); err1 != nil || n != map[bool]int{true: 1, false: 2}[err2 != nil] {
			t.Fatalf("first: %v, second: %v, comments posted: %d", err1, err2, n)
		}
		return err2
	}
	if err := post(); err != nil {
		t.Fatalf("switch off: the second comment was refused: %v", err)
	}
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	if err := post(); !errors.Is(err, comms.ErrDuplicateSend) {
		t.Fatalf("switch on: the second comment gave %v, want ErrDuplicateSend", err)
	}
}
