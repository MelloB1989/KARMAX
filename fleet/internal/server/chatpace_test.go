package server

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/agentchat"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/target"
)

// The files of testdata/turns are what Claude Code itself wrote in a turn, each
// line after the seconds since the one before. The API it asked was a stand-in
// on this machine, which sent its words at an even pace.

// here runs a container's scripts on this machine.
type here struct{ env []string }

func (h here) argv(argv []string) []string {
	i := 0
	for argv[i] != "box" {
		i++
	}
	return append(append([]string{"env", "-i"}, h.env...), argv[i+1:]...)
}

func (h here) Run(ctx context.Context, argv []string, in io.Reader) ([]byte, error) {
	return target.Exec{}.Run(ctx, h.argv(argv), in)
}

func (h here) Stream(ctx context.Context, argv []string, in io.Reader, out io.Writer) (target.Result, error) {
	return target.Exec{}.Stream(ctx, h.argv(argv), in, out)
}

// played is a container whose claude says a file of testdata/turns at its pace.
// Its turns are slow to begin: they have the lock well before they write.
func played(t *testing.T, file string) agentchat.Container {
	t.Helper()
	file, err := filepath.Abs(filepath.Join("testdata", "turns", file))
	if err != nil {
		t.Fatal(err)
	}
	top := t.TempDir()
	stubs, bin := filepath.Join(top, "stubs"), filepath.Join(top, "claude", "bin")
	for path, text := range map[string]string{
		filepath.Join(stubs, "chown"):    "exit 0\n",
		filepath.Join(stubs, "pkill"):    "exit 0\n",
		filepath.Join(stubs, "setpriv"):  `while [ "$1" != env ]; do shift; done; exec "$@"` + "\n",
		filepath.Join(stubs, "setsid"):   "sleep 1; exec \"$@\"\n",
		filepath.Join(bin, "claude.exe"): `cat > /dev/null; while IFS="	" read -r s line; do [ "$s" = 0.000 ] || sleep "$s"; printf "%s\n" "$line"; done < "` + file + "\"\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("#!/bin/sh\n"+text), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	key := "made-up-" + strings.Repeat("0123456789", 10) // as long as a login: so much is held back
	return agentchat.Container{Base: filepath.Join(top, "chats"), Work: filepath.Join(top, "work"), Claude: filepath.Join(bin, "claude.exe"), Sum: filepath.Join(top, "none"),
		Path: stubs + ":/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
		C:    target.Container{Exec: []string{"docker"}, Name: "box", Runner: here{[]string{"PATH=/nowhere", "CLAUDE_CODE_OAUTH_TOKEN=" + key}}}}
}

// An answer comes in pieces while it is written, after rounds of tools too: from the turn's file to the client.
func TestARecordedTurnFlows(t *testing.T) {
	t.Parallel()
	for file, tools := range map[string]int{"tools-2.1.356.tsv": 3, "tools-2.1.358.tsv": 3, "plain-2.1.356.tsv": 0, "plain-2.1.358.tsv": 0} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			m, man := newAgentChatRig(t)
			box := played(t, file)
			man.Host = func(string) agentchat.Host { return box }
			ctx, stop := context.WithCancel(context.Background())
			ran := make(chan struct{})
			go func() { man.Run(ctx); close(ran) }()
			t.Cleanup(func() { stop(); <-ran })
			s := streamOf(t, m.h, adaIP, chats+"/"+m.chat(adaIP, `{"profile":"helpdesk","text":"question"}`).ID+"/stream", "")

			var said strings.Builder // of the last message
			var first, last time.Time
			pieces, done := 0, 0
			for over := time.After(time.Minute); ; {
				select {
				case e, ok := <-s.got:
					if !ok {
						t.Fatal("the stream ended")
					}
					switch e.name {
					case fleetapi.EventTool:
						if strings.Contains(e.data, `"done"`) {
							done++
						}
						continue
					case fleetapi.EventDelta:
						var d fleetapi.ChatDelta
						if err := json.Unmarshal([]byte(e.data), &d); err != nil {
							t.Fatal(err)
						}
						if d.New || first.IsZero() { // of a new message
							said.Reset()
							pieces, first = 0, time.Now()
						}
						said.WriteString(d.Text)
						pieces, last = pieces+1, time.Now()
						continue
					case fleetapi.EventMessage:
					default:
						continue
					}
					var x fleetapi.ChatMessage
					if json.Unmarshal([]byte(e.data), &x); x.Role != fleetapi.TurnAssistant {
						continue
					}
					if pieces == 0 {
						t.Fatalf("no pieces and %d tools: all came at the end", done)
					}
					flowed := last.Sub(first)
					t.Logf("%d pieces in %s, the first %s before the whole", pieces, flowed, time.Since(first))
					if !strings.HasPrefix(x.Text, said.String()) || len(x.Text)-said.Len() > 200 {
						t.Errorf("%d of %d bytes came in pieces", said.Len(), len(x.Text))
					}
					// It is written in 56 pieces over 5 s.
					if pieces < 20 || flowed < 3*time.Second {
						t.Errorf("%d pieces in %s", pieces, flowed)
					}
					if done != tools {
						t.Errorf("%d tools were done, want %d", done, tools)
					}
					return
				case <-over:
					t.Fatal("no answer in a minute")
				}
			}
		})
	}
}

// A session of the desk tells whole messages: each as it is written, not at the turn's end.
func TestARecordedTurnOfASessionFlows(t *testing.T) {
	t.Parallel()
	for _, file := range []string{"tools-2.1.356.tsv", "tools-2.1.358.tsv"} {
		t.Run(file, func(t *testing.T) {
			t.Parallel()
			f, err := os.Open(filepath.Join("testdata", "turns", file))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
			c := newChatRig(t)
			c.f.write("claude-out", userLine("u1", "question"))
			s := streamOf(t, c.h, outIP, chats+"/chat-out/stream", "")
			s.until("the question", named("message", "question"))
			lines, n := bufio.NewScanner(f), 0
			for lines.Scan() {
				after, line, _ := strings.Cut(lines.Text(), "\t")
				secs, err := strconv.ParseFloat(after, 64)
				if err != nil {
					t.Fatal(err)
				}
				time.Sleep(time.Duration(secs * float64(time.Second)))
				var x struct {
					Type    string
					Message struct {
						Content []struct {
							Type, Text string
							Input      struct {
								File string `json:"file_path"`
							}
						}
					}
				}
				if json.Unmarshal([]byte(line), &x); x.Type != "assistant" { // a transcript has no partial messages
					continue
				}
				n++
				at := time.Now()
				c.f.write("claude-out", strings.Replace(line, `{"type":"assistant"`, `{"type":"assistant","uuid":"a`+strconv.Itoa(n)+`"`, 1)+"\n")
				for _, b := range x.Message.Content {
					switch b.Type {
					case "text":
						s.until("its words", named("message", strings.SplitN(b.Text, "\n", 2)[0]))
					case "tool_use":
						s.until("its tool", named("tool", b.Input.File))
					default:
						continue
					}
					if took := time.Since(at); took > 2*time.Second {
						t.Errorf("a %s came after %s", b.Type, took)
					}
				}
			}
			if n < 5 {
				t.Errorf("%d messages", n)
			}
		})
	}
}

// The seconds in which the model thinks are told, and end with its words.
func TestTheStreamTellsThatItThinks(t *testing.T) {
	t.Parallel()
	m, _, h, path := newSayingRig(t)
	s := streamOf(t, m.h, adaIP, path, "")
	s.until("the status", named("status", "working"))
	h.begin()
	h.blocks("assistant", obj{"type": "tool_use", "id": "t1", "name": "Read", "input": obj{"file_path": "x"}})
	s.until("the tool", named("tool", "running"))
	h.blocks("user", obj{"type": "tool_result", "tool_use_id": "t1"})
	s.until("that it thinks", named("thinking", `{"on":true}`))
	h.begin()
	h.line(obj{"type": "stream_event", "event": obj{"type": "content_block_start", "content_block": obj{"type": "text"}}})
	h.say("It is in the file that you named, at the top.")
	s.until("that it writes", named("thinking", `{"on":false}`))
}

// An ended chat is removed by whoever may end it, and by asking for just that.
func TestAnEndedChatIsRemoved(t *testing.T) {
	t.Parallel()
	m, _ := newAgentChatRig(t)
	one := chats + "/" + m.chat(adaIP, `{"profile":"helpdesk","text":"question"}`).ID
	for _, x := range []struct {
		ip, path string
		code     int
	}{
		{adaIP, one + "?remove=1", 409}, {bobIP, one + "?remove=1", 404}, {adaIP, one, 200}, {adaIP, one, 200}, // ending it twice removes nothing
		{bobIP, one + "?remove=1", 404}, {adaIP, one + "?remove=1", 200}, {adaIP, one + "?remove=1", 404},
	} {
		if x.path != one && x.code == 200 {
			var l fleetapi.ChatList
			json.Unmarshal(m.do(adaIP, "GET", chats, "").Body.Bytes(), &l)
			if len(l.Sessions) != 1 || strings.Join(l.Sessions[0].Can, " ") != fleetapi.CanRemove {
				t.Errorf("before: %+v", l.Sessions)
			}
		}
		if rec := m.do(x.ip, "DELETE", x.path, ""); rec.Code != x.code {
			t.Errorf("%s %s: %d %s, want %d", x.ip, x.path, rec.Code, rec.Body, x.code)
		}
	}
	for _, path := range []string{one, one + "/messages", one + "/stream"} {
		if rec := m.do(adaIP, "GET", path, ""); rec.Code != 404 {
			t.Errorf("%s: %d", path, rec.Code)
		}
	}
	// A session of the desk is not ended by it.
	c := newChatRig(t)
	if rec := c.do(outIP, "DELETE", chats+"/chat-out?remove=1", ""); rec.Code != 400 {
		t.Errorf("a session: %d %s", rec.Code, rec.Body)
	}
}
