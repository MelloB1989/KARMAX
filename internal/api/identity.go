package api

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// The daemon's identity, as a paired phone knows it.
//
// A phone must not hand its token to whatever answers at an address: a
// hotspot can answer for karmax.local or a LAN IP, and a pairing link can name
// any host. So before a phone sends a secret it asks the host to prove it is
// the daemon it paired with:
//
//   - At pairing, the phone holds the one-time code; the host proves it knows
//     the code by returning HMAC(sha256(code), nonce) for the phone's nonce
//     (pairProof). An impostor does not know the code. Only then does the
//     phone send the code.
//   - The pairing response gives the phone a per-device server key,
//     HMAC(instance secret, device id), derived from a secret kept in the
//     data directory, never stored in the database and never sent again.
//   - Every later connection starts with GET /api/device/hello?device=&nonce=,
//     which answers HMAC(server key, nonce). The phone checks it before it
//     sends its token, a urls list is believed, or a 401 is taken to mean the
//     phone was unpaired.
//
// Symmetric keys rather than signatures because the phone has no signature
// library and this branch could not add one; HMAC-SHA256 is a few dozen
// lines of TypeScript (app/src/lib/hmac.ts) checked against Go's.
//
// What this does not do: over plain HTTP an attacker who sits on the path
// between the phone and the real daemon can relay the challenge and read the
// token that follows. Only the transport stops that — WireGuard on the
// tailnet addresses, TLS on https URLs. The proof stops a host that merely
// answers.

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

func hmacHex(key []byte, msg string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(msg))
	return hex.EncodeToString(m.Sum(nil))
}

// deviceServerKey is the key a paired device checks the daemon's proofs
// with. Derived, so nothing new is stored, and per device, so one revoked
// phone cannot answer as the daemon to another.
func (s *Server) deviceServerKey(deviceID string) ([]byte, error) {
	secret, err := s.identitySecret()
	if err != nil {
		return nil, err
	}
	b, _ := hex.DecodeString(hmacHex(secret, "karmax-device-server-key|v1|"+deviceID))
	return b, nil
}

// helloProof is the daemon's answer to a paired device's challenge.
func helloProof(serverKey []byte, deviceID, nonce string) string {
	return hmacHex(serverKey, "karmax-hello|v1|"+deviceID+"|"+nonce)
}

// pairProof shows knowledge of a pairing code without revealing it: keyed
// with the code's SHA-256 (hex), which is what the store keeps.
func pairProof(codeHash, nonce string) string {
	return hmacHex([]byte(codeHash), "karmax-pair|v1|"+nonce)
}

// validNonce: 32–128 hex characters, from the phone's random source.
func validNonce(n string) bool {
	if len(n) < 32 || len(n) > 128 {
		return false
	}
	_, err := hex.DecodeString(n)
	return err == nil
}
