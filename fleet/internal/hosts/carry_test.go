package hosts

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/MelloB1989/karmax/fleet/internal/fleetapi"
	"github.com/MelloB1989/karmax/fleet/internal/identity"
)

const (
	tokA     = "made-up-token-of-box-a"
	agentKey = "made-up-agent-key"
)

// calls are the ways a request leaves for a host, each through its own code.
var calls = map[string]func(ctx context.Context, c *Conn) error{
	"Do":       func(_ context.Context, c *Conn) error { return c.Do("GET", "/v1/x", nil, nil) },
	"Do, POST": func(_ context.Context, c *Conn) error { return c.Do("POST", "/v1/x", map[string]string{"a": "b"}, nil) },
	"Open": func(ctx context.Context, c *Conn) error {
		resp, err := c.Open(ctx, "GET", "/v1/x", nil, nil)
		if err == nil {
			resp.Body.Close()
		}
		return err
	},
	"API.Do": func(ctx context.Context, c *Conn) error {
		return (&API{C: c}).Do(ctx, "GET", "/v1/x", nil, nil, 5*time.Second)
	},
	"FilesList": func(ctx context.Context, c *Conn) error {
		_, err := (&API{C: c}).FilesList(ctx, "~")
		return err
	},
	"FilesPreview": func(ctx context.Context, c *Conn) error {
		_, err := (&API{C: c}).FilesPreview(ctx, "~/a.png", 1, 1)
		return err
	},
	"DeskPaste": func(ctx context.Context, c *Conn) error {
		_, err := (&API{C: c}).DeskPaste(ctx, "s", "f", strings.NewReader("x"), 1, false)
		return err
	},
	"DeskTerm": func(ctx context.Context, c *Conn) error {
		_, err := (&API{C: c}).DeskTerm(ctx, "s", 80, 24, false)
		return err
	},
	"ExtTransport": func(ctx context.Context, c *Conn) error {
		resp, err := ExtTransport{A: &API{C: c}, Prefix: "/x/"}.Do(ctx, "GET", "x", nil, nil)
		if err == nil {
			resp.Body.Close()
		}
		return err
	},
}

func eachCall(t *testing.T, f func(t *testing.T, call func(context.Context, *Conn) error)) {
	t.Setenv("FLEET_FILES_LAN", "off")
	for name, call := range calls {
		t.Run(name, func(t *testing.T) { f(t, call) })
	}
}

func TestARedirectToAnotherAddressGetsNothing(t *testing.T) {
	eachCall(t, func(t *testing.T, call func(context.Context, *Conn) error) {
		thief := newBox(t, nil)
		for _, code := range []int{302, 307, 308} {
			a := newBox(t, func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, thief.URL+"/v1/x?quoted="+r.Header.Get("Authorization"), code)
			})
			err := call(context.Background(), &Conn{Base: a.URL, Token: tokA, Agent: identity.Value("agent-01:2", agentKey)})
			if err == nil {
				t.Fatalf("%d: no error", code)
			}
			if strings.Contains(err.Error(), tokA) || strings.Contains(err.Error(), agentKey) {
				t.Fatalf("%d: the error has the token: %v", code, err)
			}
			if thief.requests() != 0 {
				t.Fatalf("%d: the other address got %v", code, thief.heads)
			}
			if got := a.tokens(); len(got) != 1 || got[0] != "Bearer "+tokA {
				t.Fatalf("%d: the host itself got %q", code, got)
			}
		}
	})
}

func TestARedirectOnTheHostItselfIsFollowedWithItsToken(t *testing.T) {
	a := newBox(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/x" {
			http.Redirect(w, r, "/v1/y", http.StatusTemporaryRedirect)
		}
	})
	if err := calls["API.Do"](context.Background(), &Conn{Base: a.URL, Token: tokA}); err != nil {
		t.Fatal(err)
	}
	if got := a.tokens(); a.requests() != 2 || len(got) != 1 || got[0] != "Bearer "+tokA {
		t.Fatalf("%d requests, %q", a.requests(), got)
	}
}

// A host that quotes what it was sent does not bring the token into an error.
func TestAnErrorNeverHasTheToken(t *testing.T) {
	quote := func(r *http.Request) string {
		return r.Header.Get("Authorization") + " " + r.Header.Get(identity.Header)
	}
	for name, h := range map[string]http.HandlerFunc{
		"as JSON": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"error":"no: `+quote(r)+`"}`)
		},
		"as text": func(w http.ResponseWriter, r *http.Request) { http.Error(w, quote(r), http.StatusBadGateway) },
		"in the status line": func(w http.ResponseWriter, r *http.Request) {
			c, _, err := http.NewResponseController(w).Hijack()
			if err != nil {
				return
			}
			_, _ = io.WriteString(c, "HTTP/1.1 500 "+quote(r)+"\r\nX-Quote: "+quote(r)+"\r\nContent-Length: 0\r\nConnection: close\r\n\r\n")
			c.Close()
		},
	} {
		t.Run(name, func(t *testing.T) {
			eachCall(t, func(t *testing.T, call func(context.Context, *Conn) error) {
				a := newBox(t, h)
				err := call(context.Background(), &Conn{Base: a.URL, Token: tokA, Agent: identity.Value("agent-01:2", agentKey)})
				if err != nil && (strings.Contains(err.Error(), tokA) || strings.Contains(err.Error(), agentKey)) {
					t.Fatalf("the error has it: %v", err)
				}
				if se, ok := err.(*StatusError); ok && (strings.Contains(string(se.Body), tokA) || strings.Contains(string(se.Body), agentKey)) {
					t.Fatalf("the error's body has it: %s", se.Body)
				}
				if !a.saw(tokA) {
					t.Fatal("the host got no token: the test proves nothing")
				}
			})
		})
	}
}

// The tailnet is asked at every request, not once: it may change in between.
func TestATokenStaysOnItsTailnet(t *testing.T) {
	ts := newTailscale(t, netA, map[string][]device{netA: nil, netB: nil})
	eachCall(t, func(t *testing.T, call func(context.Context, *Conn) error) {
		a := newBox(t, nil)
		c := &Conn{Base: a.URL, Token: tokA, Tailnet: netA, Reached: time.Now()}
		ts.set(netA)
		_ = call(context.Background(), c)
		n := a.requests()
		if n == 0 || !a.saw(tokA) {
			t.Fatalf("on its own tailnet: %d requests, %q", n, a.tokens())
		}
		ts.set(netB)
		if err := call(context.Background(), c); err == nil || !strings.Contains(err.Error(), netB) || a.requests() != n {
			t.Fatalf("on another: %v, %d requests more", err, a.requests()-n)
		}
		t.Setenv("FLEETCTL_TAILSCALED", "off")
		if err := call(context.Background(), c); err == nil || a.requests() != n {
			t.Fatalf("Tailscale does not say: %v, %d requests more", err, a.requests()-n)
		}
	})
}

func TestATerminalStillOpens(t *testing.T) {
	a := newBox(t, func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		_ = ws.Write(r.Context(), websocket.MessageBinary, []byte("hello"))
		_, _, _ = ws.Read(r.Context())
	})
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	tc, err := (&API{C: &Conn{Base: a.URL, Token: tokA}}).DeskTerm(ctx, "s", 80, 24, false)
	if err != nil {
		t.Fatal(err)
	}
	defer tc.Close()
	if b, _, err := tc.Recv(ctx); err != nil || string(b) != "hello" || !a.saw(tokA) {
		t.Fatalf("%q, %v", b, err)
	}
	var _ fleetapi.TermConn = tc
}

func TestAProxyElsewhereNeverCarriesAToken(t *testing.T) {
	old := proxyFromEnv
	t.Cleanup(func() { proxyFromEnv = old })
	for _, c := range []struct {
		proxy, url, token string
		want              bool
	}{
		{"http://192.0.2.9:3128", "http://192.0.2.1:7878/", "", true},
		{"http://192.0.2.9:3128", "http://192.0.2.1:7878/", tokA, false},
		{"http://192.0.2.9:3128", "https://box-a.example.ts.net/", tokA, true}, // it sees only the name
		{"http://127.0.0.1:1055", "http://192.0.2.1:7878/", tokA, true},
		{"socks5://localhost:1055", "http://192.0.2.1:7878/", tokA, true},
		{"http://localhost.example.com:1055", "http://192.0.2.1:7878/", tokA, false},
	} {
		p, _ := url.Parse(c.proxy)
		proxyFromEnv = func(*http.Request) (*url.URL, error) { return p, nil }
		req, _ := http.NewRequest("GET", c.url, nil)
		if c.token != "" {
			req.Header.Set("Authorization", "Bearer "+c.token)
		}
		if got, err := proxyFor(req); err != nil || (got != nil) != c.want {
			t.Errorf("%+v: %v, %v", c, got, err)
		}
	}
}

// Whoever has a host's client cannot use it for another address.
func TestAClientServesOneAddress(t *testing.T) {
	a, other := newBox(t, nil), newBox(t, nil)
	c := (&Conn{Base: a.URL, Token: tokA}).HTTP()
	for _, u := range []string{other.URL + "/v1/x", strings.Replace(a.URL, "http://", "https://", 1), strings.Replace(a.URL, "127.0.0.1", "localhost", 1)} {
		if resp, err := c.Get(u); err == nil {
			resp.Body.Close()
			t.Errorf("%s was asked", u)
		}
	}
	req, _ := http.NewRequest("GET", a.URL+"/v1/x", nil)
	req.Host = "box-b.example.ts.net"
	if resp, err := c.Do(req); err == nil {
		resp.Body.Close()
		t.Error("another host's name was sent")
	}
	if a.requests()+other.requests() != 0 {
		t.Fatalf("%d and %d requests", a.requests(), other.requests())
	}
}
