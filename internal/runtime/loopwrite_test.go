package runtime

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/harness"
	"github.com/MelloB1989/karmax/internal/store"
	"go.uber.org/zap"
)

// askingRig is a run whose questions go to real sessions of the script body,
// by the two ways a workflow has: Ask, and a session of its own.
func askingRig(t *testing.T, body string) (rt *KarmaxRuntime, k *loopKit, ways map[string]func(context.Context) error) {
	t.Helper()
	gateOn(t)
	r := newCircleRig(t, fakeLogin, false)
	bin := filepath.Join(t.TempDir(), "claude.sh")
	if err := os.WriteFile(bin, []byte("#!/bin/bash\n"+body), 0o755); err != nil {
		t.Fatal(err)
	}
	rt = loopRuntime(t)
	sup := harness.New(harness.Config{Binary: bin, WorkdirRoot: t.TempDir(), MaxLive: 8,
		Policies: map[string]harness.Policy{circleKind: {TurnTimeout: 20 * time.Second}},
		Env:      append(os.Environ(), "HOME="+t.TempDir()),
	}, harnessStore{rt.store}, harness.NewBreaker(0.95, nil), harnessLog{zap.NewNop()}, nil)
	t.Cleanup(sup.Shutdown)
	r.host.sup, r.sender.sup = sup, sup
	rt.harness, rt.circles = sup, r.host
	startAsker(t, t.Context(), rt, r.sender)
	trig := groupTrigger("ev")
	if err := rt.ownLoopTrigger("chat-monitor", trig); err != nil {
		t.Fatal(err)
	}
	rt.markTrigger("chat-monitor", trig, store.LoopTriggerRunning, true)
	k = &loopKit{rt: rt, loopName: "chat-monitor", agentID: "a", trigger: trig, run: &loopRunState{}}
	return rt, k, map[string]func(context.Context) error{
		"Ask": func(ctx context.Context) error { _, err := k.Ask(ctx, "answer the group"); return err },
		"Session.Send": func(ctx context.Context) error {
			_, _, err := k.Session("s", "chat").Send(ctx, "answer the group")
			return err
		},
	}
}

func waitForFile(t *testing.T, path string) {
	t.Helper()
	for until := time.Now().Add(15 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		if time.Now().After(until) {
			t.Fatalf("the session never got to %s", filepath.Base(path))
		}
	}
}

var bothWays = []string{"Ask", "Session.Send"}

// The question counts as acted once it is written to the session, and not while
// it waits for one.
func TestAQuestionCountsAsActedFromTheWriteOn(t *testing.T) {
	for _, way := range bothWays {
		t.Run(way, func(t *testing.T) {
			got := filepath.Join(t.TempDir(), "got")
			rt, _, ways := askingRig(t, "read -r line\ntouch "+got+"\ncat >/dev/null\n")
			rt.circles.pool.Max = 1
			free, err := rt.circles.pool.Take(t.Context(), "another chat's")
			if err != nil {
				t.Fatal(err)
			}
			ctx, stop := context.WithCancel(t.Context())
			ended := make(chan struct{})
			go func() { _ = ways[way](ctx); close(ended) }()
			defer func() { stop(); <-ended }()
			time.Sleep(300 * time.Millisecond)
			if row := triggerStatus(t, rt, "chat-monitor", "ev"); row.Acted {
				t.Errorf("marked while it waits: %+v", row)
			}
			free()
			waitForFile(t, got)
			if row := triggerStatus(t, rt, "chat-monitor", "ev"); !row.Acted || !row.Asked {
				t.Errorf("the session has it, unmarked: %+v", row)
			}
		})
	}
}

// A write that fails before a byte of the question is out leaves no mark, and
// nobody is told that it may have acted.
func TestAQuestionThatCouldNotBeWrittenLeavesNoMark(t *testing.T) {
	for _, way := range bothWays {
		t.Run(way, func(t *testing.T) {
			shut := filepath.Join(t.TempDir(), "shut")
			rt, k, ways := askingRig(t, "read -r line\n"+
				`echo '{"type":"result","subtype":"success","is_error":false,"result":"ok","num_turns":1,"usage":{}}'`+"\n"+
				"exec 0<&-\ntouch "+shut+"\nexec sleep 30\n")
			if err := ways[way](t.Context()); err != nil {
				t.Fatal(err)
			}
			if row := triggerStatus(t, rt, "chat-monitor", "ev"); row.Acted {
				t.Errorf("answered without acting, marked: %+v", row)
			}
			waitForFile(t, shut)
			err := ways[way](t.Context())
			row := triggerStatus(t, rt, "chat-monitor", "ev")
			if err == nil || row.Acted || abandoned(t, rt) != 0 || k.run.asking != 0 {
				t.Errorf("err %v, trigger %+v, told %d", err, row, abandoned(t, rt))
			}
		})
	}
}
