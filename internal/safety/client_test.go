package safety

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"
)

const allowPrivate = "KARMAX_ALLOW_PRIVATE_HTTP"

func fetch(c *http.Client, u string) error {
	resp, err := c.Get(u)
	if err == nil {
		resp.Body.Close()
	}
	return err
}

func TestARedirectIsCheckedLikeTheFirstAddress(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/private": // from here on this machine is off limits again
			os.Setenv(allowPrivate, "false")
			http.Redirect(w, r, "/secret", http.StatusFound)
		case "/metadata":
			http.Redirect(w, r, "http://169.254.169.254/", http.StatusFound)
		case "/scheme":
			http.Redirect(w, r, "ftp://127.0.0.1/", http.StatusFound)
		case "/host":
			http.Redirect(w, r, strings.Replace("http://"+r.Host, "127.0.0.1", "localhost", 1)+"/secret", http.StatusFound)
		case "/ok":
			http.Redirect(w, r, "/secret", http.StatusFound)
		case "/loop":
			http.Redirect(w, r, "/loop", http.StatusFound)
		case "/secret":
			hits++
		}
	}))
	defer srv.Close()
	refused := errors.New("not granted")
	c := NewClient(5*time.Second, func(host string) error {
		if host != "127.0.0.1" {
			return refused
		}
		return nil
	})
	for _, path := range []string{"/private", "/metadata", "/scheme", "/host"} {
		t.Setenv(allowPrivate, "true")
		err := fetch(c, srv.URL+path)
		if err == nil || !strings.Contains(err.Error(), "redirect refused") || errors.Is(err, refused) != (path == "/host") {
			t.Errorf("%s: %v", path, err)
		}
	}
	if hits != 0 {
		t.Fatalf("reached what it may not %d times", hits)
	}
	t.Setenv(allowPrivate, "true")
	if err := fetch(c, srv.URL+"/ok"); err != nil || hits != 1 {
		t.Errorf("an allowed redirect: %v, %d", err, hits)
	}
	if err := fetch(c, srv.URL+"/loop"); err == nil || !strings.Contains(err.Error(), "redirects") {
		t.Errorf("redirects without end: %v", err)
	}
}

// A name may resolve to a public address when it is checked, and to this
// machine when it is dialled.
func TestANameThatResolvesElsewhereLaterIsRefused(t *testing.T) {
	hits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits++ }))
	defer srv.Close()
	was := lookupIP
	lookupIP = func(context.Context, string) ([]net.IP, error) { return []net.IP{net.ParseIP("198.51.100.7")}, nil }
	defer func() { lookupIP = was }()
	t.Setenv(allowPrivate, "false")
	u := strings.Replace(srv.URL, "127.0.0.1", "localhost", 1)
	if err := CheckURL(u); err != nil {
		t.Fatalf("the first check should pass: %v", err)
	}
	if err := fetch(NewClient(5*time.Second, nil), u); err == nil || !strings.Contains(err.Error(), "loopback") || hits != 0 {
		t.Errorf("%v, %d hits", err, hits)
	}
}

func TestAProxyIsStillUsed(t *testing.T) {
	asked := ""
	proxy := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { asked = r.URL.Host }))
	defer proxy.Close()
	p, _ := url.Parse(proxy.URL)
	was, transport := proxyFor, http.DefaultTransport
	proxyFor = func(*http.Request) (*url.URL, error) { return p, nil }
	http.DefaultTransport = &http.Transport{Proxy: http.ProxyURL(p)}
	defer func() { proxyFor, http.DefaultTransport = was, transport }()
	c := &http.Client{Transport: guarded{}}
	if err := fetch(c, "http://api.example.com/"); err != nil || asked != "api.example.com" {
		t.Errorf("%v, the proxy was asked for %q", err, asked)
	}
}
