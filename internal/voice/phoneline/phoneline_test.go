package phoneline

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/voice"
)

// lineAPI is a line daemon that records what it is asked to ring.
type lineAPI struct {
	asked  []map[string]any
	refuse string
	srv    *httptest.Server
}

func newLineAPI(t *testing.T) *lineAPI {
	a := &lineAPI{}
	a.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/calls" {
			http.NotFound(w, r)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		a.asked = append(a.asked, body)
		if a.refuse != "" {
			w.WriteHeader(http.StatusConflict)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": a.refuse})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"call_id": "c1", "status": "ringing"})
	}))
	t.Cleanup(a.srv.Close)
	return a
}

// contacts answers name lookups the way the instance's contact store does.
func contacts(t *testing.T) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reply := func(code int, v any) {
			w.WriteHeader(code)
			_ = json.NewEncoder(w).Encode(v)
		}
		switch r.URL.Query().Get("ref") {
		case "Asha":
			reply(200, map[string]any{"match": map[string]any{"jid": "15550100123@s.whatsapp.net", "name": "Asha Rao"}})
		case "Ravi":
			reply(200, map[string]any{"match": map[string]any{"jid": "9999000011112222@lid", "name": "Ravi", "phone": "+15550100456"}})
		case "Hidden":
			reply(200, map[string]any{"match": map[string]any{"jid": "9999000011113333@lid", "name": "Hidden"}})
		case "Team":
			reply(200, map[string]any{"match": map[string]any{"jid": "120363000000000001@g.us", "name": "Team", "is_group": true}})
		case "Dev":
			reply(409, map[string]any{"candidates": []map[string]any{
				{"jid": "15550100001@s.whatsapp.net", "name": "Dev A", "phone": "+15550100001"},
				{"jid": "15550100002@s.whatsapp.net", "name": "Dev B", "phone": "+15550100002"},
			}})
		default:
			reply(404, map[string]any{"error": "no match"})
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

func newLine(t *testing.T, api *lineAPI, settings map[string]string) voice.Provider {
	t.Helper()
	if settings == nil {
		settings = map[string]string{}
	}
	settings["api_url"] = api.srv.URL
	if _, ok := settings["contacts_url"]; !ok {
		settings["contacts_url"] = contacts(t).URL
	}
	p, err := voice.Build(Kind, voice.Setup{Name: "phone", Settings: settings})
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// Whoever is called, the line is given a number to dial and the brain's name for the person.
func TestPlaceTurnsWhoIntoANumber(t *testing.T) {
	cases := []struct {
		to, dial, peer, name string
	}{
		{"+1 555 010 0123", "+15550100123", "15550100123@s.whatsapp.net", ""},
		{"15550100123@s.whatsapp.net", "+15550100123", "15550100123@s.whatsapp.net", ""},
		{"0015550100123", "+15550100123", "15550100123@s.whatsapp.net", ""},
		{"Asha", "+15550100123", "15550100123@s.whatsapp.net", "Asha Rao"},
		{"Ravi", "+15550100456", "15550100456@s.whatsapp.net", "Ravi"},
	}
	for _, c := range cases {
		api := newLineAPI(t)
		p := newLine(t, api, nil)
		if err := p.Place(context.Background(), c.to, voice.CallOptions{Brief: "Say the review is done.", RingFor: 25}); err != nil {
			t.Errorf("Place(%q): %v", c.to, err)
			continue
		}
		got := api.asked[0]
		if got["to"] != c.dial || got["peer"] != c.peer || (c.name != "" && got["peer_name"] != c.name) {
			t.Errorf("Place(%q) asked the line for %v; want to=%s peer=%s name=%s", c.to, got, c.dial, c.peer, c.name)
		}
		if got["brief"] != "Say the review is done." || got["ring_for_seconds"] != float64(25) {
			t.Errorf("Place(%q) lost the call's options: %v", c.to, got)
		}
	}
}

// A number written without its country code is dialled as written, and named in full to the brain.
func TestANationalNumberTakesTheConfiguredCountryCode(t *testing.T) {
	for to, want := range map[string][2]string{
		"5550100123":    {"5550100123", "15550100123@s.whatsapp.net"},
		"05550100123":   {"05550100123", "15550100123@s.whatsapp.net"},
		"15550100123":   {"+15550100123", "15550100123@s.whatsapp.net"},
		"+445550100123": {"+445550100123", "445550100123@s.whatsapp.net"},
	} {
		api := newLineAPI(t)
		p := newLine(t, api, map[string]string{"country_code": "+1"})
		if err := p.Place(context.Background(), to, voice.CallOptions{}); err != nil {
			t.Fatalf("Place(%q): %v", to, err)
		}
		if got := api.asked[0]; got["to"] != want[0] || got["peer"] != want[1] {
			t.Errorf("Place(%q) asked for to=%v peer=%v; want %v", to, got["to"], got["peer"], want)
		}
	}
}

// Somebody with no number is refused with a reason, and the line is never asked to dial a guess.
func TestPlaceRefusesWhoHasNoNumber(t *testing.T) {
	for to, want := range map[string]string{
		"9999000011112222@lid":    "no telephone number",
		"120363000000000001@g.us": "no telephone number",
		"Hidden":                  "no telephone number",
		"Team":                    "group",
		"Dev":                     "several people",
		"Nobody":                  "was found",
		"":                        "say who",
		"112":                     "was found",
	} {
		api := newLineAPI(t)
		p := newLine(t, api, nil)
		err := p.Place(context.Background(), to, voice.CallOptions{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Place(%q) = %v; want an error saying %q", to, err, want)
		}
		if len(api.asked) != 0 {
			t.Errorf("Place(%q) asked the line to dial %v", to, api.asked)
		}
	}
}

func TestANameIsNotLookedUpWithoutContacts(t *testing.T) {
	api := newLineAPI(t)
	p := newLine(t, api, map[string]string{"contacts_url": ""})
	if err := p.Place(context.Background(), "Asha", voice.CallOptions{}); err == nil || !strings.Contains(err.Error(), "give the number") {
		t.Errorf("Place = %v", err)
	}
	if len(api.asked) != 0 {
		t.Errorf("the line was asked to dial %v", api.asked)
	}
}

// What the line says when it will not place a call reaches whoever asked.
func TestPlaceReportsTheLinesRefusal(t *testing.T) {
	api := newLineAPI(t)
	api.refuse = "call already in progress"
	p := newLine(t, api, nil)
	err := p.Place(context.Background(), "+15550100123", voice.CallOptions{})
	if err == nil || !strings.Contains(err.Error(), "call already in progress") {
		t.Errorf("Place = %v", err)
	}
}

func TestALineDaemonThatIsDownSaysSo(t *testing.T) {
	api := newLineAPI(t)
	p := newLine(t, api, nil)
	api.srv.Close()
	err := p.Place(context.Background(), "+15550100123", voice.CallOptions{})
	if err == nil || !strings.Contains(err.Error(), "not reachable") {
		t.Errorf("Place = %v", err)
	}
}

func TestTheKindNeedsToKnowWhereItsLineIs(t *testing.T) {
	if _, err := voice.Build(Kind, voice.Setup{Name: "phone", Settings: map[string]string{}}); err == nil {
		t.Error("a line with no api_url was built")
	}
	if _, err := voice.Build(Kind, voice.Setup{Name: "phone", Settings: map[string]string{"api_url": "http://127.0.0.1:1", "country_code": "x1"}}); err == nil {
		t.Error("a country code that is not one was accepted")
	}
}
