package slack

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/comms"
	"github.com/MelloB1989/karmax/internal/comms/commstest"
	"github.com/slack-go/slack"
	"github.com/slack-go/slack/slackevents"
	"go.uber.org/zap"
)

// fakeWebAPI is a Slack Web API that answers every call as told and records
// where each post landed and how many files were uploaded.
type fakeWebAPI struct {
	mu      sync.Mutex
	result  commstest.SendResult
	threads []string
	files   int
}

func (f *fakeWebAPI) serve(t *testing.T) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		result := f.result
		f.mu.Unlock()
		switch result {
		case commstest.SendRateLimited:
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			return
		case commstest.SendRejected:
			_, _ = w.Write([]byte(`{"ok":false,"error":"channel_not_found"}`))
			return
		case commstest.SendTimeout:
			// Answers only once the client gave up. The body is read first,
			// or the server cannot see the client go.
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-r.Context().Done():
			case <-time.After(10 * time.Second):
			}
			return
		case commstest.SendServerError:
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.URL.Path {
		case "/chat.postMessage":
			// A post outside a thread starts one under its own ts.
			ts := fmt.Sprintf("9.%d", len(f.threads)+1)
			thread := r.Form.Get("thread_ts")
			if thread == "" {
				thread = ts
			}
			f.threads = append(f.threads, thread)
			_, _ = w.Write([]byte(`{"ok":true,"channel":"C1","ts":"` + ts + `"}`))
		case "/files.getUploadURLExternal":
			_, _ = w.Write([]byte(`{"ok":true,"upload_url":"` + srv.URL + `/upload","file_id":"F1"}`))
		case "/upload":
			_, _ = w.Write([]byte(`OK`))
		case "/files.completeUploadExternal":
			f.files++
			_, _ = w.Write([]byte(`{"ok":true,"files":[{"id":"F1"}]}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

// channelOver is a Slack app channel whose Web API is the fake.
func (f *fakeWebAPI) channelOver(t *testing.T) *Channel {
	return f.channelWaiting(t, 30*time.Second)
}

// channelWaiting is channelOver with a client that gives up after wait.
func (f *fakeWebAPI) channelWaiting(t *testing.T, wait time.Duration) *Channel {
	srv := f.serve(t)
	c := New("acct-a", "xapp-x", "xoxb-x", zap.NewNop())
	c.api = slack.New("xoxb-x", slack.OptionAPIURL(srv.URL+"/"),
		slack.OptionHTTPClient(&http.Client{Timeout: wait}))
	return c
}

func (*fakeSocket) Send(t *testing.T, result commstest.SendResult) error {
	f := &fakeWebAPI{result: result}
	// Only a timeout waits for the clock: under load an answer may be slow.
	c := f.channelOver(t)
	if result == commstest.SendTimeout {
		c = f.channelWaiting(t, 100*time.Millisecond)
	}
	return c.Send(t.Context(), "C1", "hello")
}

func (*fakeSocket) SendChannel(t *testing.T) (comms.Channel, func() int) {
	f := &fakeWebAPI{}
	c := f.channelOver(t)
	return c, func() int { f.mu.Lock(); defer f.mu.Unlock(); return f.files }
}

func (*fakeSocket) ThreadChannel(t *testing.T) (comms.Channel, func() []string) {
	f := &fakeWebAPI{}
	c := f.channelOver(t)
	return c, func() []string { f.mu.Lock(); defer f.mu.Unlock(); return append([]string(nil), f.threads...) }
}

func (*fakeSocket) ThreadOf(it commstest.Item) string { return it.Thread }

// A thread reply also sent to the channel is a person's words, not chatter to
// drop.
func TestAThreadReplySentToTheChannelReachesKarmax(t *testing.T) {
	c := newSuiteChannel("acct-a")
	c.names["U1"] = "U1"
	ev := &slackevents.MessageEvent{SubType: "thread_broadcast", User: "U1", Text: "see above", Channel: "C1",
		ChannelType: "channel", TimeStamp: "2.000001", ThreadTimeStamp: "1.000001"}
	c.handleEvent(context.Background(), slackevents.EventsAPIEvent{Type: slackevents.CallbackEvent,
		InnerEvent: slackevents.EventsAPIInnerEvent{Data: ev}})
	select {
	case m := <-c.IncomingMessages():
		if m.Content != "see above" || m.ReplyToID != "1.000001" || !m.SenderVerified {
			t.Fatalf("got %+v", m)
		}
	default:
		t.Fatal("a thread reply sent to the channel was dropped")
	}
}

// A link preview arrives as message_changed with the same words: no message.
func TestALinkPreviewIsNotAnEdit(t *testing.T) {
	ev := &slackevents.MessageEvent{SubType: "message_changed", TimeStamp: "2.000002",
		Message:         &slack.Msg{User: "U1", Text: "see <https://example.com>", Timestamp: "2.000001"},
		PreviousMessage: &slack.Msg{User: "U1", Text: "see <https://example.com>", Timestamp: "2.000001"}}
	if r, ok := revision(ev); !ok || r.msg != nil {
		t.Fatalf("a link preview became a revision: %+v", r)
	}
}
