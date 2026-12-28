package notify

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
)

// Findings of the review of d3d5df5f: each test fails until its fault is repaired.

func TestReviewWhatWasHeldBackDoesNotComeInTheQuietHours(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.now = time.Date(2030, 1, 2, 21, 30, 0, 0, time.UTC)
	for i := range hourly + 1 {
		r.note(ada, Note{Kind: fleetapi.NotifyMessage, Title: fmt.Sprint(i)})
		r.step(6 * time.Second)
	}
	r.now = time.Date(2030, 1, 2, 22, 45, 0, 0, time.UTC)
	if got := r.step(0); len(got) != 0 {
		t.Errorf("pushed at 22:45, quiet from 22:00: %+v", got)
	}
}

func TestReviewSettingsCountWhenThePushGoesOut(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.now = time.Date(2030, 1, 2, 23, 0, 0, 0, time.UTC)
	r.note(ada, Note{Kind: fleetapi.NotifyAnswer, Title: "x"})
	r.settings(ada, func(s *fleetapi.NotifySettings) { s.Off = []string{fleetapi.NotifyAnswer} })
	r.now = time.Date(2030, 1, 3, 7, 0, 1, 0, time.UTC)
	if got := r.step(0); len(got) != 0 {
		t.Errorf("a kind switched off at 23:00 was pushed at 07:00: %+v", got)
	}
}

func TestReviewMessagesDoNotHoldBackAnApproval(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	for i := range hourly {
		r.note(ada, Note{Kind: fleetapi.NotifyMessage, Title: fmt.Sprint(i), Sender: bob})
		r.step(6 * time.Second)
	}
	r.note(ada, Note{Kind: fleetapi.NotifyApproval, Title: "x waits", Key: "a"})
	if got := r.step(time.Minute); len(got) != 1 {
		t.Errorf("after %d messages of one sender an approval waits for the next hour: %+v", hourly, got)
	}
}

func TestReviewNoPushTokenInTheLog(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `{"data":[{"status":"error","message":"Could not send to \"%s\"","details":{"error":"MismatchSenderId"}}]}`, token("ada"))
	}))
	t.Cleanup(srv.Close)
	r.Push = &Expo{URL: srv.URL}
	var log strings.Builder
	r.Log = func(format string, args ...any) { fmt.Fprintf(&log, format+"\n", args...) }
	if _, err := r.Tell(context.Background(), []string{ada}, Note{Kind: fleetapi.NotifyMessage, Title: "x"}); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(log.String(), token("ada")) {
		t.Errorf("the log has a device's push token: %s", log.String())
	}
}
