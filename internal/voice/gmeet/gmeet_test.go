package gmeet

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MelloB1989/karmax/internal/voice"
)

func TestMeetURLAcceptsOnlyMeetLinks(t *testing.T) {
	ok := map[string]string{
		"abc-defg-hij":                            "https://meet.google.com/abc-defg-hij",
		"https://meet.google.com/abc-defg-hij":    "https://meet.google.com/abc-defg-hij",
		"meet.google.com/abc-defg-hij?authuser=0": "https://meet.google.com/abc-defg-hij",
		" https://meet.google.com/abc-defg-hij/ ": "https://meet.google.com/abc-defg-hij",
	}
	for in, want := range ok {
		got, err := MeetURL(in)
		if err != nil || got != want {
			t.Errorf("MeetURL(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{"", "https://evil.example/abc-defg-hij", "http://meet.google.com/abc-defg-hij",
		"https://meet.google.com/", "https://meet.google.com.evil.example/abc-defg-hij", "javascript:alert(1)"} {
		if got, err := MeetURL(bad); err == nil {
			t.Errorf("MeetURL(%q) = %q, want an error", bad, got)
		}
	}
}

func TestPlaceAsksTheServerToJoin(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/meet/join" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	p, err := voice.Build(Kind, voice.Setup{Name: "meet", Settings: map[string]string{"api_url": srv.URL, "max_call_minutes": "90"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Place(context.Background(), "abc-defg-hij", voice.CallOptions{Brief: "standup"}); err != nil {
		t.Fatal(err)
	}
	if got["url"] != "https://meet.google.com/abc-defg-hij" || got["brief"] != "standup" {
		t.Fatalf("join request = %v", got)
	}
	if d := voice.MaxCallFor("gmeet"); d != 90*time.Minute {
		t.Fatalf("max call for gmeet = %s", d)
	}
	if d := voice.MaxCallFor("meet"); d != 90*time.Minute {
		t.Fatalf("max call for the configured name = %s", d)
	}
	if err := p.Place(context.Background(), "https://example.com/x", voice.CallOptions{}); err == nil {
		t.Fatal("placed a call to a page that is not a meeting")
	}
}

func TestTheServerMustBeLocal(t *testing.T) {
	if _, err := voice.Build(Kind, voice.Setup{Name: "meet", Settings: map[string]string{"api_url": "http://10.0.0.5:8791"}}); err == nil {
		t.Fatal("accepted a meet server on another machine")
	}
}
