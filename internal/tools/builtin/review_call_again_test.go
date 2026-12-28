package builtin

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/store"
	"github.com/MelloB1989/karmax/internal/voice"
	"go.uber.org/zap"
)

type reviewLine struct {
	name string
	rang int
	err  error
}

func (l *reviewLine) Name() string { return l.name }
func (l *reviewLine) Place(context.Context, string, voice.CallOptions) error {
	l.rang++
	return l.err
}

func reviewLines(t *testing.T) (*VoiceCallTool, *reviewLine, *reviewLine) {
	t.Helper()
	t.Setenv("KARMAX_COMMS_SEND_ONCE", "1")
	db, err := store.New(filepath.Join(t.TempDir(), "k.db"), zap.NewNop())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	comms.NewManager(nil, db, zap.NewNop())
	a, b := &reviewLine{name: "one"}, &reviewLine{name: "two"}
	reg := voice.NewRegistry()
	reg.Register(a)
	reg.Register(b)
	return &VoiceCallTool{Voice: reg}, a, b
}

// The refusal of a second call says how to make it when it is wanted.
func TestReviewAWantedSecondCall(t *testing.T) {
	tool, a, _ := reviewLines(t)
	in := map[string]any{"to": "15550100001", "purpose": "ask about Friday", "provider": "one"}
	if r, _ := tool.Execute(context.Background(), in); r.IsError {
		t.Fatal(r.Error)
	}
	r, _ := tool.Execute(context.Background(), in)
	t.Logf("second: %s; surely not sent: %v", r.Error, comms.DidNotSend(r.Cause()))
	if !r.IsError || a.rang != 1 || !strings.Contains(r.Error, "repeat: true") {
		t.Errorf("rang %d: %+v", a.rang, r)
	}
	if !comms.DidNotSend(r.Cause()) {
		t.Error("a refused second call reads as one that may have rung")
	}
	in["repeat"] = true
	if r, _ := tool.Execute(context.Background(), in); r.IsError || a.rang != 2 {
		t.Errorf("a repeat asked for: rang %d, %s", a.rang, r.Error)
	}
}

// A call refused as a double, or one that may have rung, is not to be tried on
// the other line: that rings the person twice.
func TestReviewARefusedDoubleDoesNotNameTheOtherLine(t *testing.T) {
	for name, first := range map[string]error{"rang": nil, "may have rung": errors.New("bridge: 502")} {
		t.Run(name, func(t *testing.T) {
			tool, a, b := reviewLines(t)
			a.err = first
			in := map[string]any{"to": "15550100001", "purpose": "ask about Friday", "provider": "one"}
			tool.Execute(context.Background(), in)
			r, _ := tool.Execute(context.Background(), in)
			if strings.Contains(r.Error, "can also call through") {
				t.Errorf("the refusal sends the agent to the other line: %s", r.Error)
			}
			in["provider"] = "two"
			if r, _ := tool.Execute(context.Background(), in); !r.IsError || b.rang != 0 {
				t.Errorf("rang %d on the first line and %d on the second", a.rang, b.rang)
			}
		})
	}
}
