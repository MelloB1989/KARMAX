package webhookchat

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/comms"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

const secret = "t0ken-that-nobody-may-see"

func send(ch *Channel, target string) error { return ch.Send(context.Background(), target, "hi") }

func leaks(t *testing.T, err error, logs *observer.ObservedLogs) {
	t.Helper()
	if err != nil && strings.Contains(err.Error(), secret) {
		t.Errorf("the error holds the token: %v", err)
	}
	if logs != nil {
		for _, e := range logs.All() {
			for _, v := range e.ContextMap() {
				if s, _ := v.(string); strings.Contains(s, secret) || strings.Contains(e.Message, secret) {
					t.Errorf("the log holds the token: %s %v", e.Message, v)
				}
			}
		}
	}
}

func TestATargetNeverChoosesTheAddress(t *testing.T) {
	var ours, theirs capture
	mine, other := ours.server(t), theirs.server(t)
	ch := New("bridge", map[string]string{"url": mine.URL + "/default", "url.ops": mine.URL + "/ops?token=" + secret}, zap.NewNop())
	for _, target := range []string{other.URL, other.URL + "/x?token=" + secret, strings.ToUpper(other.URL),
		"//" + strings.TrimPrefix(other.URL, "http://"), "ftp://" + secret, " " + other.URL, mine.URL + "/elsewhere"} {
		err := send(ch, target)
		var unresolved *comms.UnresolvedTargetError
		if !errors.As(err, &unresolved) || !strings.Contains(err.Error(), "ops") {
			t.Errorf("%q: %v, want a refusal naming the configured ids", target, err)
		}
		leaks(t, err, nil)
	}
	if len(theirs.urls)+len(ours.urls) != 0 {
		t.Fatalf("posted to %v %v", theirs.urls, ours.urls)
	}
	for target, want := range map[string]string{"": "/default", "ops": "/ops", "#ops": "/ops",
		mine.URL + "/ops?token=" + secret: "/ops", "unknown": "/default"} {
		ours.urls = nil
		if err := send(ch, target); err != nil || len(ours.urls) != 1 || !strings.HasPrefix(ours.urls[0], want) {
			t.Errorf("%q: %v posted to %v, want %s", target, err, ours.urls, want)
		}
	}
	if err := send(New("bridge", map[string]string{"url.ops": mine.URL}, zap.NewNop()), "nowhere"); err == nil || !strings.Contains(err.Error(), "ops") {
		t.Errorf("no default: %v", err)
	}
}

func TestAnotherSpaceIsNotTheDefaultOne(t *testing.T) {
	var c capture
	ch := New("gchat", map[string]string{"preset": "googlechat", "url": c.server(t).URL + "/v1/spaces/AAA/messages"}, zap.NewNop())
	if err := send(ch, "spaces/BBB"); err == nil {
		t.Error("a message for one space went to another")
	}
	if err := send(ch, "spaces/BBB/threads/T"); err == nil {
		t.Error("a thread of another space")
	}
	for _, target := range []string{"spaces/AAA", "spaces/AAA/threads/T"} {
		if err := send(ch, target); err != nil {
			t.Errorf("%s: %v", target, err)
		}
		if fallback, _ := ch.FallsBack(target); fallback {
			t.Errorf("%s is the default space itself", target)
		}
	}
}

func TestFallingBackToTheDefaultChat(t *testing.T) {
	var c capture
	ch := New("bridge", map[string]string{"url": c.server(t).URL, "url.ops": c.server(t).URL}, zap.NewNop())
	ch.HandleInbound(httptest.NewRecorder(), httptest.NewRequest("POST", "/comms/bridge", strings.NewReader(`{"text":"hi","user":"ram","channel":"general"}`)))
	for target, want := range map[string][2]bool{"": {false, false}, "ops": {false, false}, "general": {true, true}, "sales": {true, false}} {
		if fallback, reply := ch.FallsBack(target); fallback != want[0] || reply != want[1] {
			t.Errorf("%q: %v %v, want %v", target, fallback, reply, want)
		}
	}
}

func TestOnlyHTTPSOrLocalhostAddressesAreUsed(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://chat.example.com/x": true, "http://localhost:8080/x": true, "http://127.0.0.1/x": true, "http://[::1]/x": true,
		"http://chat.example.com/" + secret: false, "http://192.0.2.7/x": false, "http://localhost.example.com/": false,
		"ftp://chat.example.com/": false, "https://": false, "chat.example.com/" + secret: false, "https://%zz" + secret: false,
	} {
		core, logs := observer.New(zap.DebugLevel)
		ch := New("bridge", map[string]string{"url": raw, "inbound_token": "tok"}, zap.New(core))
		if _, err := ch.urlFor(""); (err == nil) != ok {
			t.Errorf("%s: %v, want usable %v", raw, err, ok)
		} else {
			leaks(t, err, nil)
		}
		_ = ch.Start(context.Background())
		if w := ch.Warnings(); (len(w) == 0) != ok || (logs.Len() == 0) != ok || strings.Contains(strings.Join(w, " "), secret) {
			t.Errorf("%s: warned %q, logged %d", raw, w, logs.Len())
		}
		leaks(t, nil, logs)
	}
}

func TestPrivateAddressesNeedTheSetting(t *testing.T) {
	for _, c := range []struct {
		ip                  string
		local, allow, wants bool
	}{
		{"198.51.100.7", false, false, true},
		{"10.0.0.1", false, false, false}, {"10.0.0.1", false, true, true},
		{"192.168.0.1", true, false, false}, {"fd00::1", false, false, false},
		{"100.64.0.1", false, false, false}, {"100.64.0.1", false, true, true},
		{"127.0.0.1", false, true, false}, {"127.0.0.1", true, false, true},
		{"::ffff:10.0.0.1", false, false, false}, {"::ffff:127.0.0.1", false, false, false},
		{"169.254.169.254", false, true, false}, {"0.0.0.0", true, true, false}, {"not an ip", true, true, false},
	} {
		if err := checkIP(net.ParseIP(c.ip), c.local, c.allow); (err == nil) != c.wants {
			t.Errorf("%+v: %v", c, err)
		}
	}
	// Dialled for real: refused before anything is sent, and the error says so.
	for _, allow := range []string{"", "true"} {
		ch := New("bridge", map[string]string{"url": "https://169.254.169.254/" + secret, "allow_private": allow}, zap.NewNop())
		err := send(ch, "")
		if !errors.Is(err, comms.ErrRejected) || errors.Is(err, comms.ErrUnknownOutcome) {
			t.Errorf("%v, want a refusal", err)
		}
		leaks(t, err, nil)
	}
	err := send(New("bridge", map[string]string{"url": "https://10.255.255.1/" + secret}, zap.NewNop()), "")
	if !errors.Is(err, comms.ErrRejected) || !strings.Contains(err.Error(), "allow_private") {
		t.Errorf("%v, want a refusal naming the setting", err)
	}
}

func TestARedirectStaysOnItsHostAndAPost(t *testing.T) {
	var other capture
	elsewhere := other.server(t)
	posts := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/other":
			http.Redirect(w, r, elsewhere.URL+"/"+secret, http.StatusTemporaryRedirect)
		case "/get":
			http.Redirect(w, r, "/done", http.StatusFound)
		case "/same":
			http.Redirect(w, r, "/done", http.StatusTemporaryRedirect)
		case "/done":
			if r.Method == http.MethodPost {
				posts++
			}
		}
	}))
	defer srv.Close()
	ch := New("bridge", map[string]string{"url.other": srv.URL + "/other", "url.get": srv.URL + "/get", "url.same": srv.URL + "/same"}, zap.NewNop())
	for _, target := range []string{"other", "get"} {
		err := send(ch, target)
		if !errors.Is(err, comms.ErrUnknownOutcome) || !strings.Contains(err.Error(), "redirect") {
			t.Errorf("%s: %v", target, err)
		}
		leaks(t, err, nil)
	}
	if len(other.urls) != 0 || posts != 0 {
		t.Errorf("followed: %v, %d", other.urls, posts)
	}
	if err := send(ch, "same"); err != nil || posts != 1 {
		t.Errorf("same host: %v, %d posts", err, posts)
	}
}

func TestNoErrorHoldsTheAddress(t *testing.T) {
	echo := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("no such page: " + r.URL.String() + " (" + r.URL.Query().Get("token") + ")"))
	}))
	defer echo.Close()
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	for _, base := range []string{echo.URL, gone.URL} {
		for _, u := range []string{base + "/" + secret, base + "/x?token=" + secret} {
			for _, preset := range []string{"generic", "googlechat"} {
				err := send(New("bridge", map[string]string{"preset": preset, "url": u}, zap.NewNop()), "")
				if err == nil {
					t.Fatal("no error")
				}
				leaks(t, err, nil)
			}
		}
	}
	if got := scrub("Cannot POST /v1/"+secret, &url.URL{Path: "/v1/" + secret}); strings.Contains(got, secret) {
		t.Error(got)
	}
}
