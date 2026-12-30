package lan

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"io"
	"math/big"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// host is a Listener with ServerTLS and an http.Server behind it.
type host struct {
	key    *ecdsa.PrivateKey
	id     string
	addr   string
	served atomic.Int32
	mu     sync.Mutex
	peers  []string
	known  sync.Map
}

func newHost(t *testing.T, lim Limits) *host {
	t.Helper()
	h := &host{}
	h.key, _ = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	h.id, _ = KeyID(&h.key.PublicKey)
	cert, err := Certificate(h.key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := NewListener(inner, ServerTLS(cert, func(id string) bool { _, ok := h.known.Load(id); return ok }), lim)
	h.addr = l.Addr().String()
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.served.Add(1)
		id, ok := PeerKeyID(r.TLS)
		if !ok || r.TLS.Version != tls.VersionTLS13 || r.TLS.NegotiatedProtocol != "http/1.1" {
			http.Error(w, "no peer key", http.StatusInternalServerError)
			return
		}
		h.mu.Lock()
		h.peers = append(h.peers, id)
		h.mu.Unlock()
		_, _ = io.WriteString(w, "ok")
	})}
	go func() { _ = srv.Serve(l) }()
	t.Cleanup(func() { _ = srv.Close() })
	return h
}

// get asks h with conf, and gives the body or the error.
func (h *host) get(conf *tls.Config) (string, error) {
	c := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{TLSClientConfig: conf, Proxy: nil}}
	defer c.CloseIdleConnections()
	resp, err := c.Get("https://" + h.addr + "/")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), err
}

func genKey(t *testing.T) (*ecdsa.PrivateKey, string) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	id, _ := KeyID(&k.PublicKey)
	return k, id
}

func TestTLSRightKeys(t *testing.T) {
	h := newHost(t, Limits{})
	dk, did := genKey(t)
	h.known.Store(did, true)
	conf, err := ClientTLS(dk, h.id)
	if err != nil {
		t.Fatal(err)
	}
	body, err := h.get(conf)
	if err != nil || body != "ok" {
		t.Fatalf("%q, %v", body, err)
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.peers) != 1 || h.peers[0] != did {
		t.Fatalf("peer %v, want %s", h.peers, did)
	}
}

func TestTLSWrongHostKey(t *testing.T) {
	h := newHost(t, Limits{})
	dk, did := genKey(t)
	h.known.Store(did, true)
	_, other := genKey(t)
	conf, _ := ClientTLS(dk, other)
	_, err := h.get(conf)
	if err == nil || !strings.Contains(err.Error(), "not the host's key") {
		t.Fatalf("err %v", err)
	}
	time.Sleep(50 * time.Millisecond)
	if n := h.served.Load(); n != 0 {
		t.Fatalf("the handler got %d requests", n)
	}
}

func TestTLSRefusedClients(t *testing.T) {
	h := newHost(t, Limits{})
	_, did := genKey(t)
	h.known.Store(did, true)
	unknown, _ := genKey(t)
	unknownConf, _ := ClientTLS(unknown, h.id)
	noCert := &tls.Config{MinVersion: tls.VersionTLS13, InsecureSkipVerify: true}
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	for name, conf := range map[string]*tls.Config{
		"no certificate": noCert,
		"unknown key":    unknownConf,
		"RSA key":        withCert(t, noCert, rk, &rk.PublicKey, h),
		"P-384 key":      withCert(t, noCert, p384, &p384.PublicKey, h),
		"TLS 1.2":        {MaxVersion: tls.VersionTLS12, InsecureSkipVerify: true},
	} {
		if body, err := h.get(conf); err == nil {
			t.Errorf("%s: let in: %q", name, body)
		}
	}
	if n := h.served.Load(); n != 0 {
		t.Fatalf("the handler got %d requests", n)
	}
}

// withCert is base with a self-signed certificate of pub, its key known to h.
func withCert(t *testing.T, base *tls.Config, priv any, pub any, h *host) *tls.Config {
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour)}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := KeyID(pub)
	h.known.Store(id, true) // known, yet not P-256.
	c := base.Clone()
	c.Certificates = []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: priv}}
	return c
}

func TestServerTLSSettings(t *testing.T) {
	k, _ := genKey(t)
	cert, _ := Certificate(k, time.Now())
	c := ServerTLS(cert, func(string) bool { return true })
	if c.MinVersion != tls.VersionTLS13 || c.MaxVersion != tls.VersionTLS13 || c.ClientAuth != tls.RequireAnyClientCert ||
		!c.SessionTicketsDisabled || len(c.NextProtos) != 1 || c.NextProtos[0] != "http/1.1" || len(c.Certificates) != 1 {
		t.Fatalf("%+v", c)
	}
	if err := c.VerifyPeerCertificate(nil, nil); err == nil {
		t.Fatal("no certificate passed")
	}
	if err := c.VerifyPeerCertificate([][]byte{[]byte("junk")}, nil); err == nil {
		t.Fatal("a junk certificate passed")
	}
	if err := c.VerifyPeerCertificate(cert.Certificate, nil); err != nil {
		t.Fatal(err)
	}
	if _, ok := PeerKeyID(nil); ok {
		t.Fatal("PeerKeyID(nil)")
	}
	if _, ok := PeerKeyID(&tls.ConnectionState{HandshakeComplete: true}); ok {
		t.Fatal("PeerKeyID with no certificate")
	}
}
