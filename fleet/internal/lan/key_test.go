package lan

import (
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestLoadKeyMakesAndKeeps(t *testing.T) {
	dir := t.TempDir()
	k1, err := LoadKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(dir, KeyFile))
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v, want 0600", fi.Mode().Perm())
	}
	if k1.Curve != elliptic.P256() {
		t.Fatal("not P-256")
	}
	k2, err := LoadKey(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !k1.Equal(k2) {
		t.Fatal("a second load made another key")
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".*tmp"))
	if len(left) != 0 {
		t.Fatalf("temporary files left: %v", left)
	}
}

func TestLoadKeyRefuses(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("file modes are not checked on Windows")
	}
	writeKey := func(t *testing.T, dir string, b []byte, mode os.FileMode) {
		t.Helper()
		p := filepath.Join(dir, KeyFile)
		if err := os.WriteFile(p, b, mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
	}
	pemOf := func(k any) []byte {
		der, err := x509.MarshalPKCS8PrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})
	}
	good, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	for _, c := range []struct {
		name string
		set  func(t *testing.T, dir string)
		want string
	}{
		{"group readable", func(t *testing.T, dir string) { writeKey(t, dir, pemOf(good), 0o640) }, "read or written by others"},
		{"world writable", func(t *testing.T, dir string) { writeKey(t, dir, pemOf(good), 0o602) }, "read or written by others"},
		{"a folder", func(t *testing.T, dir string) { _ = os.Mkdir(filepath.Join(dir, KeyFile), 0o700) }, "not a regular file"},
		{"a symlink", func(t *testing.T, dir string) {
			writeKey(t, dir, pemOf(good), 0o600)
			_ = os.Rename(filepath.Join(dir, KeyFile), filepath.Join(dir, "real"))
			_ = os.Symlink(filepath.Join(dir, "real"), filepath.Join(dir, KeyFile))
		}, "not a regular file"},
		{"P-384", func(t *testing.T, dir string) { writeKey(t, dir, pemOf(p384), 0o600) }, "not a P-256 key"},
		{"junk", func(t *testing.T, dir string) { writeKey(t, dir, []byte("junk"), 0o600) }, "not a PKCS#8 PEM key"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			c.set(t, dir)
			_, err := LoadKey(dir)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err %v, want %q", err, c.want)
			}
		})
	}
}

func TestParseDeviceKey(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	got, id, err := ParseDeviceKey(base64.StdEncoding.EncodeToString(der))
	if err != nil {
		t.Fatal(err)
	}
	want, _ := KeyID(&k.PublicKey)
	if id != want || string(got) != string(der) || len(id) != 64 {
		t.Fatalf("id %q, want %q", id, want)
	}
	rk, _ := rsa.GenerateKey(rand.Reader, 2048)
	p384, _ := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	epub, _, _ := ed25519.GenerateKey(rand.Reader)
	b64 := func(pub any) string {
		d, err := x509.MarshalPKIXPublicKey(pub)
		if err != nil {
			t.Fatal(err)
		}
		return base64.StdEncoding.EncodeToString(d)
	}
	for name, in := range map[string]string{
		"RSA":       b64(&rk.PublicKey),
		"P-384":     b64(&p384.PublicKey),
		"ed25519":   b64(epub),
		"junk":      "not base64 at all!",
		"empty":     "",
		"not SPKI":  base64.StdEncoding.EncodeToString([]byte("hello")),
		"too long":  base64.StdEncoding.EncodeToString(make([]byte, 600)),
		"url":       base64.RawURLEncoding.EncodeToString(der),
		"trailing":  base64.StdEncoding.EncodeToString(append(append([]byte{}, der...), 0)),
		"private":   base64.StdEncoding.EncodeToString(mustPKCS8(t, k)),
		"certified": base64.StdEncoding.EncodeToString(mustCert(t, k)),
	} {
		if _, _, err := ParseDeviceKey(in); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func mustPKCS8(t *testing.T, k any) []byte {
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func mustCert(t *testing.T, k *ecdsa.PrivateKey) []byte {
	c, err := Certificate(k, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return c.Certificate[0]
}

func TestCertificateNamesNothing(t *testing.T) {
	k, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	now := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC)
	c, err := Certificate(k, now)
	if err != nil {
		t.Fatal(err)
	}
	c2, _ := Certificate(k, now)
	leaf, err := x509.ParseCertificate(c.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if len(leaf.Subject.Names) != 0 || len(leaf.Issuer.Names) != 0 || leaf.Subject.String() != "" {
		t.Errorf("subject %q issuer %q", leaf.Subject, leaf.Issuer)
	}
	if len(leaf.DNSNames)+len(leaf.IPAddresses)+len(leaf.EmailAddresses)+len(leaf.URIs) != 0 {
		t.Error("the certificate has names")
	}
	if !leaf.NotBefore.Equal(now.Add(-time.Hour)) || !leaf.NotAfter.Equal(now.Add(30*24*time.Hour)) {
		t.Errorf("valid %v to %v", leaf.NotBefore, leaf.NotAfter)
	}
	if leaf.KeyUsage != x509.KeyUsageDigitalSignature || len(leaf.ExtKeyUsage) != 2 ||
		leaf.ExtKeyUsage[0] != x509.ExtKeyUsageServerAuth || leaf.ExtKeyUsage[1] != x509.ExtKeyUsageClientAuth {
		t.Errorf("usage %v %v", leaf.KeyUsage, leaf.ExtKeyUsage)
	}
	leaf2, _ := x509.ParseCertificate(c2.Certificate[0])
	if leaf.SerialNumber.Cmp(leaf2.SerialNumber) == 0 {
		t.Error("the serial is not random")
	}
	id1, _ := KeyID(leaf.PublicKey)
	id2, _ := KeyID(&k.PublicKey)
	if id1 != id2 {
		t.Error("the certificate's key is not the key")
	}
	if err := leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature); err != nil {
		t.Errorf("not self-signed: %v", err)
	}
}
