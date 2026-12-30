package gwsproof

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// startInner makes a made-up certificate authority, writes it where gws
// will read it (SSL_CERT_FILE), and a server for the tunnels the proxy
// takes over. The certificate covers *.googleapis.com, so gws sees the
// names it asked for.
func (f *fake) startInner(t *testing.T) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ca := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "gwsproof made-up authority"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	ca, _ = x509.ParseCertificate(caDER)
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "*.googleapis.com"},
		DNSNames:     []string{"*.googleapis.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	f.caFile = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(f.caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	f.conns = &connListener{c: make(chan net.Conn), done: make(chan struct{})}
	f.inner = &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			api, ok := f.apiOf(r.Host, r.URL.Path)
			if !ok {
				apiError(w, 404, "NOT_FOUND", "notFound", "The requested URL was not found on this server.")
				return
			}
			f.serve(api, w, r)
		}),
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{{Certificate: [][]byte{leafDER}, PrivateKey: key}},
			NextProtos:   []string{"http/1.1"},
		},
	}
	go f.inner.Serve(f.conns)
	t.Cleanup(func() { f.inner.Close() })
}

// apiOf finds the API whose place at Google (host and servicePath) is the
// longest beginning of host+path.
func (f *fake) apiOf(host, path string) (string, bool) {
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	best, n := "", 0
	for name, at := range f.real {
		if strings.HasPrefix(host+path, at) && len(at) > n {
			best, n = name, len(at)
		}
	}
	return best, n > 0
}

// intercept takes over a CONNECT to a host of one of our APIs.
func (f *fake) intercept(w http.ResponseWriter, r *http.Request) bool {
	host, _, _ := net.SplitHostPort(r.Host)
	ours := false
	for _, at := range f.real {
		if strings.HasPrefix(at, host+"/") {
			ours = true
		}
	}
	if !ours {
		return false
	}
	conn, _, err := w.(http.Hijacker).Hijack()
	if err != nil {
		return false
	}
	conn.Write([]byte("HTTP/1.1 200 Connection established\r\n\r\n"))
	select {
	case f.conns.c <- tls.Server(conn, f.inner.TLSConfig):
	case <-f.conns.done:
		conn.Close()
	}
	return true
}

// connListener hands the tunnels to f.inner as if they had come in on a port.
type connListener struct {
	c    chan net.Conn
	done chan struct{}
	once sync.Once
}

func (l *connListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.c:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *connListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *connListener) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)} }
