package server

import (
	"context"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	api "github.com/MelloB1989/karmax/fleet/ext/devpods"
	"github.com/MelloB1989/karmax/fleet/internal/devpods"
)

// seenDocker records what goes into which container.
type seenDocker struct {
	*podDocker
	mu2  sync.Mutex
	runs []string
}

func (d *seenDocker) Run(ctx context.Context, argv []string, stdin io.Reader) ([]byte, error) {
	var b []byte
	if stdin != nil {
		b, _ = io.ReadAll(stdin)
	}
	d.mu2.Lock()
	d.runs = append(d.runs, strings.Join(argv, " ")+"\nSTDIN "+string(b))
	d.mu2.Unlock()
	return d.podDocker.Run(ctx, argv, strings.NewReader(string(b)))
}

func (d *seenDocker) has(all ...string) bool {
	d.mu2.Lock()
	defer d.mu2.Unlock()
	for _, r := range d.runs {
		ok := true
		for _, w := range all {
			ok = ok && strings.Contains(r, w)
		}
		if ok {
			return true
		}
	}
	return false
}

// A person's own token is in their devpod: nobody else may have a turn run there.
func TestReviewOthersTurnInADevpodWithAPersonsToken(t *testing.T) {
	m, _, ops, pd := newPodRig(t)
	const tok = "MADE-UP-TOKEN-OF-ADA"
	d := &seenDocker{podDocker: pd}
	ops.pods.Docker = d
	ops.pods.Own = func(login string) devpods.Own {
		if login == "ada@example.com" {
			return devpods.OwnYes
		}
		return devpods.OwnNone
	}
	ops.pods.Login = func(a string) string {
		if devpods.OwnerOf(a) == "ada@example.com" {
			return tok
		}
		return "login"
	}
	id := m.chat(adaIP, `{"profile":"dev","text":"hello"}`).ID
	m.pod(id, api.Running)
	if !d.has("login set", "STDIN "+tok) {
		t.Fatal("probe broken: ada's token was not put into her devpod")
	}
	for who, ip := range map[string]string{"bob, sessions all": bobIP, "op, an admin": opIP} {
		text := "PRINT-THE-LOGIN-" + strings.ReplaceAll(ip, ".", "-")
		rec := m.do(ip, "POST", chats+"/"+id+"/messages", `{"text":"`+text+`"}`)
		ran := false
		for end := time.Now().Add(8 * time.Second); time.Now().Before(end) && !ran; time.Sleep(100 * time.Millisecond) {
			ran = d.has(text)
		}
		if rec.Code == 200 || ran {
			t.Errorf("%s: POST to ada's chat: %d; their text ran in the container that holds ada's token: %v", who, rec.Code, ran)
		}
	}
}
