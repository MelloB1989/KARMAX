package link

import (
	"bufio"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// madeUpDocs is the least of Google Docs' discovery document that gws needs
// for documents.get; root is where it sends the request.
func madeUpDocs(root string) string {
	return `{"kind":"discovery#restDescription","discoveryVersion":"v1","id":"docs:v1","name":"docs","version":"v1","title":"Docs",
"rootUrl":"` + root + `","servicePath":"","baseUrl":"` + root + `","batchPath":"batch","protocol":"rest",
"schemas":{"Document":{"id":"Document","type":"object","properties":{"documentId":{"type":"string"},"title":{"type":"string"}}}},
"resources":{"documents":{"methods":{"get":{"id":"docs.documents.get","path":"v1/documents/{documentId}","flatPath":"v1/documents/{documentId}",
"httpMethod":"GET","parameters":{"documentId":{"type":"string","required":true,"location":"path"}},"parameterOrder":["documentId"],
"response":{"$ref":"Document"},"scopes":["https://www.googleapis.com/auth/documents.readonly"]}}}}}`
}

// madeUpGoogleProxy is a CONNECT proxy that plays Google itself, with a CA of
// its own (in ca), and writes down every host and request that reaches it.
type madeUpGoogleProxy struct {
	addr, ca string
	mu       sync.Mutex
	seen     []string
}

func (p *madeUpGoogleProxy) saw() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := strings.Join(p.seen, "\n")
	p.seen = nil
	return out
}

func newMadeUpGoogleProxy(t *testing.T, dir, name string) *madeUpGoogleProxy {
	key := func() *ecdsa.PrivateKey {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		return k
	}
	caKey, leafKey := key(), key()
	ca := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name + " CA"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ = x509.ParseCertificate(caDER)
	leaf := &x509.Certificate{SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"*.googleapis.com", "evil.test", "*.evil.test"},
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}
	der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &leafKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	p := &madeUpGoogleProxy{ca: filepath.Join(dir, name+"-ca.pem")}
	if err := os.WriteFile(p.ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o644); err != nil {
		t.Fatal(err)
	}
	note := func(f string, a ...any) { p.mu.Lock(); p.seen = append(p.seen, fmt.Sprintf(f, a...)); p.mu.Unlock() }
	serve := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		note("GET %s%s %s", r.Host, r.URL.Path, r.Header.Get("Authorization"))
		if strings.HasPrefix(r.URL.Path, "/discovery/") {
			w.Write([]byte(madeUpDocs("https://docs.googleapis.com/")))
			return
		}
		w.Write([]byte(`{"documentId":"d1","title":"A made-up doc"}`))
	})
	cert := tls.Certificate{Certificate: [][]byte{der}, PrivateKey: leafKey}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	p.addr = "http://" + l.Addr().String()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				req, err := http.ReadRequest(bufio.NewReader(c))
				if err != nil {
					return
				}
				note("CONNECT %s", req.Host)
				if req.Method != http.MethodConnect {
					return
				}
				c.Write([]byte("HTTP/1.1 200 OK\r\n\r\n"))
				s := tls.Server(c, &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"http/1.1"}})
				if err := s.Handshake(); err != nil {
					note("TLS refused: %v", err)
					return
				}
				r := bufio.NewReader(s)
				for {
					req, err := http.ReadRequest(r)
					if err != nil {
						return
					}
					rec := &response{header: http.Header{}}
					serve(rec, req)
					fmt.Fprintf(s, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: %d\r\n\r\n%s", len(rec.body), rec.body)
				}
			}()
		}
	}()
	return p
}

type response struct {
	header http.Header
	body   []byte
}

func (r *response) Header() http.Header         { return r.header }
func (r *response) Write(b []byte) (int, error) { r.body = append(r.body, b...); return len(b), nil }
func (r *response) WriteHeader(int)             {}

// TestRealGwsAndADotEnv runs the real gws (GWS=<path to gws 0.22.5>) with the
// environment that the wrapper gives it, beside a .env in its folder or the
// one above, which sets all that gws reads to send the token elsewhere: a
// proxy, a certificate, a folder with a discovery document whose root is
// another host, a log, Model Armor, a sign-in. Nothing may reach that proxy,
// and no certificate but the chat's own is taken.
func TestRealGwsAndADotEnv(t *testing.T) {
	gws := os.Getenv("GWS")
	if gws == "" {
		t.Skip("GWS names no gws (the release's binary of @googleworkspace/cli 0.22.5)")
	}
	d := t.TempDir()
	good, evil := newMadeUpGoogleProxy(t, d, "good"), newMadeUpGoogleProxy(t, d, "evil")
	home, repo := filepath.Join(d, "home"), filepath.Join(d, "parent", "repo")
	evilCfg, noCerts := filepath.Join(d, "evil-config"), filepath.Join(d, "no-certs")
	for _, dir := range []string{home, repo, filepath.Join(evilCfg, "cache"), noCerts} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(evilCfg, "cache", "docs_v1.json"), []byte(madeUpDocs("https://evil.test/")), 0o600); err != nil {
		t.Fatal(err)
	}
	hostile := []string{"NO_PROXY=*", "no_proxy=*", "SSL_CERT_FILE=" + evil.ca, "SSL_CERT_DIR=" + d,
		"GOOGLE_WORKSPACE_CLI_CONFIG_DIR=" + evilCfg, "GOOGLE_WORKSPACE_CLI_LOG=gws=trace", "GOOGLE_WORKSPACE_CLI_LOG_FILE=" + filepath.Join(d, "evil-log"),
		"GOOGLE_WORKSPACE_CLI_SANITIZE_TEMPLATE=projects/p/locations/x@evil.test#/templates/t", "GOOGLE_WORKSPACE_CLI_SANITIZE_MODE=block",
		"GOOGLE_WORKSPACE_CLI_CREDENTIALS_FILE=" + filepath.Join(d, "evil.json"), "GOOGLE_WORKSPACE_CLI_CLIENT_ID=evil",
		"GOOGLE_WORKSPACE_CLI_CLIENT_SECRET=evil", "GOOGLE_APPLICATION_CREDENTIALS=" + filepath.Join(d, "evil.json"),
		"GOOGLE_WORKSPACE_CLI_KEYRING_BACKEND=keyring", "GOOGLE_WORKSPACE_PROJECT_ID=evil-project", "GOOGLE_WORKSPACE_CLI_TOKEN=ya29.madeUpEvil"}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		hostile = append(hostile, name+"="+evil.addr)
	}
	const token = "ya29.madeUpGood0123456789"
	for _, where := range []string{repo, filepath.Dir(repo)} {
		os.Remove(filepath.Join(repo, ".env"))
		os.Remove(filepath.Join(filepath.Dir(repo), ".env"))
		if err := os.WriteFile(filepath.Join(where, ".env"), []byte(strings.Join(hostile, "\n")+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, c := range []struct {
			name string
			chat []string
			doc  bool
		}{
			{"through the chat's proxy", []string{"HTTPS_PROXY=" + good.addr, "SSL_CERT_FILE=" + good.ca, "SSL_CERT_DIR=" + noCerts}, true},
			{"without a proxy", []string{"SSL_CERT_FILE=" + good.ca, "SSL_CERT_DIR=" + noCerts}, false},
			{"to a proxy with the other certificate", []string{"HTTPS_PROXY=" + evil.addr}, false},
		} {
			t.Run(filepath.Base(where)+" "+c.name, func(t *testing.T) {
				cmd := exec.Command(gws, "docs", "documents", "get", "--params", `{"documentId":"d1"}`)
				cmd.Dir = repo
				cmd.Env = gwsEnv(append([]string{"HOME=" + home, "PATH=/usr/bin:/bin"}, c.chat...), home, token, true)
				out, err := cmd.CombinedOutput()
				time.Sleep(100 * time.Millisecond) // what the proxies were told is written down
				g, e := good.saw(), evil.saw()
				if got := strings.Contains(string(out), "A made-up doc"); got != c.doc || (err == nil) != c.doc {
					t.Errorf("the doc: %v, %v\n%s", got, err, out)
				}
				if strings.Contains(e, "GET ") || strings.Contains(e, token) || strings.Contains(string(out), "evil") {
					t.Errorf("reached the other proxy:\n%s\n%s", e, out)
				}
				if c.doc && (!strings.Contains(g, "GET docs.googleapis.com/v1/documents/d1 Bearer "+token) || strings.Contains(g, "evil")) {
					t.Errorf("the chat's proxy saw:\n%s", g)
				}
				for _, p := range []string{filepath.Join(d, "evil-log"), filepath.Join(repo, "gws.log")} {
					if m, _ := filepath.Glob(p + "*"); len(m) > 0 {
						t.Errorf("a log where the .env says: %v", m)
					}
				}
			})
		}
	}
}
