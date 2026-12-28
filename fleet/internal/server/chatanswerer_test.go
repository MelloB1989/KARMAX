package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/attach/fakes3"
	"github.com/MelloB1989/karmax/fleet/internal/desk"
	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/ledger"
)

// Answer takes the first answer, one at a time, and returns a moment after the transcript has it, as the real one does.
func (d *queueDesk) Answer(ctx context.Context, name, id string, _ []fleetapi.ChatAnswerPart, may func() error) error {
	d.answering.Lock()
	defer d.answering.Unlock()
	claude := "claude-" + strings.TrimPrefix(name, "chat-")
	if q, _ := d.Question(ctx, "", claude); q == nil || q.ID != id {
		return desk.ErrNotAsked
	}
	if err := may(); err != nil {
		return err
	}
	d.asks(claude, nil)
	d.write(claude, fmt.Sprintf(`{"type":"user","uuid":"r-%s","message":{"content":[{"type":"tool_result","tool_use_id":%q}]},"toolUseResult":{"answers":{"Which?":"A"}}}`+"\n", id, id))
	time.Sleep(200 * time.Millisecond)
	return nil
}

func (c *queueRig) stream(ip string) (w *queueStream, stop func()) {
	ctx, cancel := context.WithCancel(context.Background())
	req := httptest.NewRequest("GET", queueChat+"/stream", nil).WithContext(ctx)
	req.RemoteAddr, req.Host = ip+":40001", "kali.tailnet-example.ts.net:7878"
	w = &queueStream{ResponseRecorder: httptest.NewRecorder()}
	done := make(chan struct{})
	go func() { defer close(done); c.h.ServeHTTP(w, req) }()
	return w, func() { cancel(); <-done }
}

// Five answer at the same moment: one counts, and everybody hears whose.
func TestTheFirstAnswerCounts(t *testing.T) {
	t.Parallel()
	c := newQueueRig(t)
	c.f.write("claude-mate", `{"type":"assistant","uuid":"a1","message":{"content":[{"type":"tool_use","id":"t1","name":"AskUserQuestion","input":{}}]}}`+"\n")
	c.f.questions = map[string]*fleetapi.ChatQuestion{}
	c.f.asks("claude-mate", &fleetapi.ChatQuestion{ID: "t1", Questions: []fleetapi.ChatQuestionPart{{Text: "Which?", Options: []fleetapi.ChatOption{{Label: "A"}}}}})
	c.f.set("chat-mate", func(s *fleetapi.DeskSession) { s.Status = fleetapi.StatusWaiting })
	w, stop := c.stream(writerIP(2))
	defer stop()
	c.until("the question is told", func() bool { return strings.Contains(w.text(), `"text":"Which?"`) })

	const answer = `{"question":"t1","answers":[{"choices":["A"]}]}`
	recs := make([]*httptest.ResponseRecorder, 5)
	var wg sync.WaitGroup
	for i := range recs {
		wg.Go(func() { recs[i] = c.do(writerIP(i+1), "POST", queueChat+"/answer", answer) })
	}
	wg.Wait()
	first := slices.IndexFunc(recs, func(r *httptest.ResponseRecorder) bool { return r.Code == 200 })
	if first < 0 {
		t.Fatalf("nobody's counts: %s", recs[0].Body)
	}
	name := fmt.Sprintf("Writer %d", first+1)
	for i, r := range recs {
		if i != first && (r.Code != 409 || !strings.Contains(r.Body.String(), name+" answered it")) {
			t.Errorf("writer %d: %d %s, want that %s did", i+1, r.Code, r.Body, name)
		}
	}
	c.until("the stream says who, and what", func() bool {
		_, over, _ := strings.Cut(w.text(), `{"id":"t1","answered":true,"by":{"name":"`+name+`"`)
		over, _, _ = strings.Cut(over, "\n")
		return strings.HasSuffix(over, `,"answer":"A"}`)
	})

	// It is known after a restart too.
	stop()
	c.stop()
	c.start()
	if r := c.do(writerIP(3), "POST", queueChat+"/answer", answer); r.Code != 409 || !strings.Contains(r.Body.String(), name) {
		t.Errorf("later: %d %s", r.Code, r.Body)
	}
	// One that nobody answered here has no name.
	if r := c.do(writerIP(3), "POST", queueChat+"/answer", strings.Replace(answer, "t1", "t0", 1)); r.Code != 409 || strings.Contains(r.Body.String(), "Writer") {
		t.Errorf("another: %d %s", r.Code, r.Body)
	}
}

// A message with a file that waits: its file is there when it goes in, or it does not go in, and its writer is told.
func TestQueueWithFiles(t *testing.T) {
	t.Parallel()
	for _, k := range []struct {
		name string
		lose func(c *queueRig, path string) // while the message waits
		back func(c *queueRig)              // once it is seen to wait for its file
		goes bool
	}{
		{"nothing happens", func(*queueRig, string) {}, nil, true},
		{"fleetd starts anew", func(c *queueRig, _ string) { c.stop(); c.start() }, nil, true},
		{"the session's folder is gone", func(c *queueRig, path string) {
			if err := os.RemoveAll(path[:strings.Index(path, "/f-")]); err != nil {
				c.t.Error(err)
			}
		}, nil, true},
		{"the store is away for a moment", func(c *queueRig, _ string) { c.att.s3.Set(func(s *fakes3.Server) { s.Down = true }) },
			func(c *queueRig) { c.att.s3.Set(func(s *fakes3.Server) { s.Down = false }) }, true},
		{"the store lost it", func(c *queueRig, _ string) { c.att.s3.Set(func(s *fakes3.Server) { s.Refuse = "AccessDenied" }) }, nil, false},
		{"it was given up", func(c *queueRig, _ string) {
			if _, err := c.att.DB.DropUnsentFiles(time.Now().Add(time.Hour)); err != nil {
				c.t.Error(err)
			}
		}, nil, false},
	} {
		t.Run(k.name, func(t *testing.T) {
			t.Parallel()
			c := newQueueRig(t)
			c.stop()
			c.att = newAttachRig(t, c.do)
			c.start()
			before := c.att.attach(writerIP(1), "chat-mate", "the first notes")
			c.att.code(200, writerIP(1), "POST", queueChat+"/messages", send("before", before))
			path := laidAt.FindString(c.desk.got()[0])
			if path == "" {
				t.Fatalf("no file in %q", c.desk.got())
			}

			c.desk.blocks(fleetapi.WhyBox)
			id := c.att.attach(writerIP(1), "chat-mate", "the notes")
			b, _ := json.Marshal(fleetapi.ChatSend{Text: "look", Files: []string{id}, ID: "message-look", Queue: true})
			var sent fleetapi.ChatSent
			if err := json.Unmarshal([]byte(c.att.code(200, writerIP(1), "POST", queueChat+"/messages", string(b))), &sent); err != nil || !sent.Queued {
				t.Fatalf("%+v %v", sent, err)
			}
			c.send(writerIP(2), "message-next", "the next", true)
			k.lose(c, path)
			c.desk.blocks("")
			if k.back != nil {
				c.until("it waits for its file", func() bool {
					x, _ := c.db.QueuedByID(sent.Message)
					return x.State == ledger.QueueWaiting && x.Why == fleetapi.WhyFiles
				})
				if got := c.desk.got(); len(got) != 1 {
					t.Errorf("in meanwhile: %q", got)
				}
				k.back(c)
			}
			c.until("the next is in", func() bool { return slices.Contains(words(c.desk.got()), "the next") })
			in := c.desk.got()
			x, _ := c.db.QueuedByID(sent.Message)
			if !k.goes {
				if len(in) != 2 || x.State != ledger.QueueRefused || x.Why != fleetapi.WhyFiles {
					t.Errorf("%s, %s; in: %q", x.State, x.Why, in)
				}
				if q := c.read(writerIP(1)).Queue; len(q) != 1 || q[0].State != fleetapi.QueueRefused {
					t.Errorf("its writer sees %+v", q)
				}
				return
			}
			if len(in) != 3 {
				t.Fatalf("in: %q", in)
			}
			path = laidAt.FindString(in[1])
			if b, err := os.ReadFile(path); err != nil || string(b) != "the notes" || !strings.Contains(path, id) {
				t.Errorf("%q has %q, %v", in[1], b, err)
			}
		})
	}
}

func TestAnswerWords(t *testing.T) {
	t.Parallel()
	for want, in := range map[string][]fleetapi.ChatAnswerPart{
		"":                      nil,
		"A, B, my own words; C": {{Choices: []string{"A", "B"}, Text: "my own\n\x1b  words"}, {Choices: []string{"C"}}},
		strings.Repeat("ü", answerShort) + "…": {{Text: strings.Repeat("ü", answerShort+1)}},
	} {
		if got := answerWords(in); got != want {
			t.Errorf("%q, want %q", got, want)
		}
	}
}
