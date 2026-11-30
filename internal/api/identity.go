package api

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// How a paired phone and the daemon know each other.
//
// No bearer token. Each paired device has a 256-bit key the daemon derives
// from an instance secret (HMAC(secret, device id)); the phone receives it
// once, sealed, at pairing, and from then on:
//
//   - every request it makes is signed: HMAC(key, method, path and query,
//     timestamp, a fresh nonce, SHA-256 of the body). The daemon checks the
//     signature and refuses a timestamp more than two minutes off, one from
//     before this process started, a nonce it has seen in the window, or a
//     timestamp at or below the latest one an earlier run accepted from that
//     device (persisted per device as it is accepted). So a request read
//     off the wire cannot be altered or turned into another, and cannot be
//     replayed — within a run (the nonce cache) or after a restart (the
//     persisted mark, which holds even when the stamp leads the restart
//     because the phone's clock is ahead). The one gap: two daemon
//     processes serving the same store at once do not share a nonce cache.
//   - every response to a signed request is signed with the same key over the
//     request's nonce, the status and the body (a stream: each line, then
//     its end with the line count). The phone believes nothing —
//     a urls list, a 401 meaning "you were revoked" — that does not verify.
//
// The device key never crosses the wire after pairing. Only the phone (its
// keychain) and the daemon (the instance secret in the data directory) can
// make these signatures: whoever copies that file, or the phone's keychain,
// can speak as either side.
//
// Pairing: the QR link carries a pairing id and a 256-bit pairing secret.
// The phone sends a nonce, the daemon answers with a fresh server nonce and
// a proof keyed by the secret's hash; the phone checks it, proves the secret
// back (with the name and platform it pairs under), and receives its device
// key sealed and authenticated under the secret and both nonces. There is
// no oracle for the secret or for the typed code, which the daemon accepts
// only over https or on its own machine (typedCodeChannelOK). The secret's
// and code's hashes are erased when the pairing is spent or expires. Not
// forward-secret: whoever holds the QR secret and recorded the pairing
// exchange can recover the device key, which is why the QR is shown only to
// the phone and, by default, pairing happens only over the tailnet or https.
//
// Transport (api.device.require_private_transport, on by default): the
// daemon answers a paired phone, and pairs one, only over the tailnet, https
// or its own machine, so on the phone's network there is nothing to read.
// With it off, plain LAN http is allowed: then someone on that network can
// read what the phone and the daemon say (chat, approvals, location, contact
// names) and drop or delay it, but still not pair, forge, alter, replay or
// make the phone unpair.

// HMAC rather than signatures because the phone has no signature library
// and this branch could not add one; app/src/lib/hmac.ts implements it and is
// checked against the vectors in identity_test.go.

// identityFile holds the instance secret, 0600, in the data directory.
const identityFile = "device-identity.key"

type instanceIdentity struct {
	once   sync.Once
	secret []byte
	err    error
}

// identitySecret loads or mints the instance secret. With no data directory
// (tests) it lives in memory for the life of the process.
func (s *Server) identitySecret() ([]byte, error) {
	s.identity.once.Do(func() {
		dir := ""
		if s.cfg != nil {
			dir = s.cfg.Karmax.DataDir
		}
		if dir == "" {
			b := make([]byte, 32)
			_, s.identity.err = rand.Read(b)
			s.identity.secret = b
			return
		}
		s.identity.secret, s.identity.err = loadOrCreateSecret(filepath.Join(dir, identityFile))
	})
	return s.identity.secret, s.identity.err
}

func loadOrCreateSecret(path string) ([]byte, error) {
	if raw, err := os.ReadFile(path); err == nil {
		b, derr := hex.DecodeString(strings.TrimSpace(string(raw)))
		if derr == nil && len(b) == 32 {
			return b, nil
		}
		return nil, errors.New(path + " is not a 32-byte hex secret; move it aside to mint a new one (every phone then pairs again)")
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		if os.IsExist(err) { // another process won the race: use theirs
			return loadOrCreateSecret(path)
		}
		return nil, err
	}
	defer f.Close()
	if _, err := f.WriteString(hex.EncodeToString(b) + "\n"); err != nil {
		return nil, err
	}
	return b, nil
}

func hmacBytes(key []byte, msg string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return m.Sum(nil)
}

func hmacHex(key []byte, msg string) string { return hex.EncodeToString(hmacBytes(key, msg)) }

func bodyHash(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// deviceKey is the key a paired device signs with and checks the daemon's
// signatures with. Derived, so nothing new is stored, and per device, so one
// revoked phone cannot speak for another.
func (s *Server) deviceKey(deviceID string) ([]byte, error) {
	secret, err := s.identitySecret()
	if err != nil {
		return nil, err
	}
	return hmacBytes(secret, "karmax-device-key|v1|"+deviceID), nil
}

// validNonce: 32–128 hex characters, from the caller's random source.
func validNonce(n string) bool {
	if len(n) < 32 || len(n) > 128 {
		return false
	}
	_, err := hex.DecodeString(n)
	return err == nil
}

func newServerNonce() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ---- Signed requests ----

// Request signature headers.
const (
	hdrDevice    = "X-Karmax-Device"
	hdrTime      = "X-Karmax-Time"
	hdrNonce     = "X-Karmax-Nonce"
	hdrSignature = "X-Karmax-Signature"
)

// signatureWindow is how far a request's timestamp may be from the daemon's
// clock, and so how long a nonce must be remembered.
const signatureWindow = 2 * time.Minute

// requestToSign is the canonical form of a request, as both sides build it.
func requestToSign(method, requestURI, ts, nonce string, body []byte) string {
	return "karmax-req|v1\n" + method + "\n" + requestURI + "\n" + ts + "\n" + nonce + "\n" + bodyHash(body)
}

func responseToSign(nonce string, status int, body []byte) string {
	return "karmax-resp|v1\n" + nonce + "\n" + strconv.Itoa(status) + "\n" + bodyHash(body)
}

// endToSign closes a line-signed stream: how many lines it had, so a stream
// cut at a line boundary does not pass for a whole one.
func endToSign(nonce string, count int) string {
	return "karmax-end|v1\n" + nonce + "\n" + strconv.Itoa(count)
}

func lineToSign(nonce string, seq int, line []byte) string {
	return "karmax-line|v1\n" + nonce + "\n" + strconv.Itoa(seq) + "\n" + bodyHash(line)
}

// replayGuard remembers the nonces seen inside the signature window.
type replayGuard struct {
	mu   sync.Mutex
	seen map[string]time.Time
}

// fresh records a device's nonce and reports whether it was new.
func (g *replayGuard) fresh(deviceID, nonce string, now time.Time) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.seen == nil {
		g.seen = map[string]time.Time{}
	}
	for k, t := range g.seen {
		if now.Sub(t) > 2*signatureWindow {
			delete(g.seen, k)
		}
	}
	k := deviceID + "|" + nonce
	if _, dup := g.seen[k]; dup {
		return false
	}
	g.seen[k] = now
	return true
}

// signedWriter buffers a response to a signed request and signs it on
// finish; or, for a stream, signs it line by line as it goes.
type signedWriter struct {
	http.ResponseWriter
	key    []byte
	nonce  string
	status int
	buf    bytes.Buffer
	// streaming: each complete line is written at once, followed by a
	// {"kind":"sig","seq":n,"sig":…} line over it.
	streaming bool
	seq       int
	partial   []byte
	finished  bool
}

func (w *signedWriter) WriteHeader(status int) {
	if w.streaming {
		w.ResponseWriter.WriteHeader(status)
		return
	}
	if w.status == 0 {
		w.status = status
	}
}

func (w *signedWriter) Write(b []byte) (int, error) {
	if !w.streaming {
		if w.status == 0 {
			w.status = http.StatusOK
		}
		return w.buf.Write(b)
	}
	w.partial = append(w.partial, b...)
	for {
		i := bytes.IndexByte(w.partial, '\n')
		if i < 0 {
			break
		}
		line := w.partial[:i]
		if _, err := w.ResponseWriter.Write(append(append([]byte{}, line...), '\n')); err != nil {
			return 0, err
		}
		sig := hmacHex(w.key, lineToSign(w.nonce, w.seq, line))
		fmt.Fprintf(w.ResponseWriter, "{\"kind\":\"sig\",\"seq\":%d,\"sig\":%q}\n", w.seq, sig)
		w.seq++
		w.partial = w.partial[i+1:]
	}
	return len(b), nil
}

// Flush passes through while streaming; a buffered response is sent whole.
func (w *signedWriter) Flush() {
	if w.streaming {
		if f, ok := w.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
	}
}

// streamLines switches to line-by-line signing; call before the first write.
func (w *signedWriter) streamLines() {
	w.streaming = true
	w.Header().Set(hdrSignature, "lines")
	w.Header().Set(hdrNonce, w.nonce)
}

func (w *signedWriter) finish() {
	if w.finished {
		return
	}
	if w.streaming {
		// The end is signed too: {"kind":"end","count":n,"sig":…}.
		w.finished = true
		sig := hmacHex(w.key, endToSign(w.nonce, w.seq))
		fmt.Fprintf(w.ResponseWriter, "{\"kind\":\"end\",\"count\":%d,\"sig\":%q}\n", w.seq, sig)
		if f, ok := w.ResponseWriter.(http.Flusher); ok {
			f.Flush()
		}
		return
	}
	w.finished = true
	if w.status == 0 {
		w.status = http.StatusOK
	}
	body := w.buf.Bytes()
	w.Header().Set(hdrNonce, w.nonce)
	w.Header().Set(hdrSignature, hmacHex(w.key, responseToSign(w.nonce, w.status, body)))
	w.Header().Set("Content-Length", strconv.Itoa(len(body)))
	w.ResponseWriter.WriteHeader(w.status)
	_, _ = w.ResponseWriter.Write(body)
}

// writeSigned answers a signed request directly (before any handler runs),
// signed so the phone can trust it.
func writeSigned(w http.ResponseWriter, key []byte, nonce string, status int, body any) {
	sw := &signedWriter{ResponseWriter: w, key: key, nonce: nonce}
	writeJSON(sw, status, body)
	sw.finish()
}

// ---- Pairing proofs ----

// The pairing key is the SHA-256 (hex) of the pairing secret — what the
// store keeps — or, on a protected channel, of the typed code.
func pairServerProof(pairKey, pairID, clientNonce, serverNonce string) string {
	return hmacHex([]byte(pairKey), "karmax-pair|v2|S\n"+pairID+"\n"+clientNonce+"\n"+serverNonce)
}

// pairPhoneProof covers the name and platform the phone pairs under, so
// nobody relaying the pairing can rename the device.
func pairPhoneProof(pairKey, pairID, clientNonce, serverNonce, name, platform string) string {
	return hmacHex([]byte(pairKey), "karmax-pair|v2|P\n"+pairID+"\n"+clientNonce+"\n"+serverNonce+"\n"+name+"\n"+platform)
}

// sealDeviceKey encrypts the 32-byte device key under a pad derived from the
// pairing key and both nonces, and authenticates what the phone is told.
func sealDeviceKey(pairKey, pairID, clientNonce, serverNonce string, deviceKey []byte, deviceID string, urls []string, chat, private bool) (sealed, mac string) {
	pad := hmacBytes([]byte(pairKey), "karmax-pair|v2|K\n"+pairID+"\n"+clientNonce+"\n"+serverNonce)
	out := make([]byte, len(deviceKey))
	for i := range deviceKey {
		out[i] = deviceKey[i] ^ pad[i]
	}
	sealed = hex.EncodeToString(out)
	mac = hmacHex([]byte(pairKey), pairResultToSign(pairID, clientNonce, serverNonce, deviceID, sealed, urls, chat, private))
	return sealed, mac
}

func pairResultToSign(pairID, clientNonce, serverNonce, deviceID, sealed string, urls []string, chat, private bool) string {
	return "karmax-pair|v2|R\n" + pairID + "\n" + clientNonce + "\n" + serverNonce + "\n" + deviceID + "\n" + sealed +
		"\n" + strings.Join(urls, ",") + "\n" + strconv.FormatBool(chat) + "\n" + strconv.FormatBool(private)
}

// pairChallenges are server nonces handed out for a pairing, single use.
type pairChallenges struct {
	mu sync.Mutex
	m  map[string]pairChallenge
}

type pairChallenge struct {
	pairID, clientNonce string
	expires             time.Time
}

func (c *pairChallenges) issue(pairID, clientNonce string, now time.Time) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.m == nil {
		c.m = map[string]pairChallenge{}
	}
	for k, v := range c.m {
		if now.After(v.expires) {
			delete(c.m, k)
		}
	}
	sn := newServerNonce()
	c.m[sn] = pairChallenge{pairID: pairID, clientNonce: clientNonce, expires: now.Add(2 * time.Minute)}
	return sn
}

// take spends a server nonce issued for exactly this pairing and client nonce.
func (c *pairChallenges) take(serverNonce, pairID, clientNonce string, now time.Time) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	ch, ok := c.m[serverNonce]
	delete(c.m, serverNonce)
	return ok && now.Before(ch.expires) && ch.pairID == pairID && ch.clientNonce == clientNonce
}
