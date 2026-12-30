package hosts

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// What a host says when it refuses goes to a terminal: only its text does.
func TestARefusalIsPlainText(t *testing.T) {
	body := `{"error":"not\u001b]0;title\u0007 \u001b[2Jallowed\nask \u009bthe owner"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		w.Write([]byte(body))
	}))
	defer srv.Close()
	c := &Conn{Base: srv.URL}
	_, open := c.Open(context.Background(), "GET", "/v1/x", nil, nil)
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	for way, err := range map[string]error{
		"Open":          open,
		"Do":            c.Do("GET", "/v1/x", nil, nil),
		"TermDialError": TermDialError(srv.URL, resp, nil),
	} {
		if err == nil || err.Error() != "not allowed\nask the owner" {
			t.Errorf("%s: %q", way, err)
		}
	}
	bare := refused(&http.Response{StatusCode: 502, Status: "502 \x1b[2Jbad"}, nil).Error()
	if strings.ContainsRune(bare, 0x1b) || bare != "fleetd: 502 bad" {
		t.Errorf("a status line: %q", bare)
	}
}
