package google

import (
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/pkg/connectorkit"
)

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// The space comes from a model: it names a space, never another part of the API.
func TestChatPostKeepsTheSpaceInItsPlace(t *testing.T) {
	was := httpClient
	defer func() { httpClient = was }()
	var asked []string
	httpClient = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, r.URL.RequestURI())
		return &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(`{"name":"m"}`)), Request: r}, nil
	})}
	for space, want := range map[string]string{
		"spaces/AAA":            "/v1/spaces/AAA/messages",
		"AAA":                   "/v1/spaces/AAA/messages",
		"AAA/members?x=1#":      "/v1/spaces/AAA%2Fmembers%3Fx=1%23/messages",
		"spaces/../../v2/other": "/v1/spaces/..%2F..%2Fv2%2Fother/messages",
		"spaces/..":             "",
		"spaces/":               "",
	} {
		asked = nil
		_, err := chatPost(t.Context(), connectorkit.Credentials{AccessToken: "t"}, map[string]any{"space": space, "text": "hi"})
		if got := strings.Join(asked, " "); got != want || (err == nil) != (want != "") {
			t.Errorf("%q: asked %q (%v), want %q", space, got, err, want)
		}
	}
}
