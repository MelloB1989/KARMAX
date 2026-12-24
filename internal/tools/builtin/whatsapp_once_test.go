package builtin

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/bus"
	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/tools"
	"go.uber.org/zap"
)

type namedSender struct {
	fakeSender
	id string
}

func (n *namedSender) ID() string { return n.id }

// The tool's sends are written down under the channel's id, as the manager's
// own sends on it are: one account's repeat is refused, the same words from
// another account are not.
func TestTheSendToolWritesItsSendsUnderTheChannel(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	st, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	comms.NewManager(bus.NewLog(st, store.DefaultWorkspace, zap.NewNop()), st, zap.NewNop())

	in := map[string]any{"to": "15550100002", "text": "your order shipped"}
	one, two := &namedSender{id: "wa-one"}, &namedSender{id: "wa-two"}
	for _, ch := range []*namedSender{one, one, two} {
		if _, err := RouteWhatsAppSend([]tools.Tool{&innerSend{}}, ch)[0].Execute(context.Background(), in); err != nil {
			t.Fatal(err)
		}
	}
	if len(one.sent) != 1 || len(two.sent) != 1 {
		t.Fatalf("sent %d on wa-one and %d on wa-two, want one each", len(one.sent), len(two.sent))
	}
	rows, _ := st.KVList("comms.sends")
	if len(rows) != 2 {
		t.Fatalf("%d ledger entries, want 2", len(rows))
	}
	for _, r := range rows {
		if !strings.Contains(r.Value, `"Account":"wa-one"`) && !strings.Contains(r.Value, `"Account":"wa-two"`) {
			t.Errorf("entry without the channel's id: %s", r.Value)
		}
	}
}

// With the guard off, a media file is not read to name it.
func TestMediaIsNotReadWithTheGuardOff(t *testing.T) {
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "")
	if k := fileKey("/nonexistent/but/would/be/read.png"); k != "" {
		t.Fatalf("key %q with the guard off, want none", k)
	}
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	if k := fileKey("/nonexistent/x.png"); k == "" {
		t.Fatal("no key with the guard on")
	}
}
