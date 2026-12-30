package lan

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// KeyFile is the name of fleetd's local network key in its folder.
const KeyFile = "lan-key.pem"

// maxDeviceKey is the longest device key taken, in bytes of DER.
const maxDeviceKey = 512

// LoadKey reads the P-256 key kept in dir, making it on the first call.
// The file is PKCS#8 PEM, mode 0600; one others may read or write, or that
// another user owns, is refused.
func LoadKey(dir string) (*ecdsa.PrivateKey, error) {
	path := filepath.Join(dir, KeyFile)
	err := checkFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return newKey(path)
	}
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	blk, _ := pem.Decode(b)
	if blk == nil || blk.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("%s: not a PKCS#8 PEM key", path)
	}
	k, err := x509.ParsePKCS8PrivateKey(blk.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	ek, ok := k.(*ecdsa.PrivateKey)
	if !ok || ek.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%s: not a P-256 key", path)
	}
	return ek, nil
}

// newKey makes a key and keeps it at path.
func newKey(path string) (*ecdsa.PrivateKey, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, err
	}
	if err := writeAtomic(path, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: der})); err != nil {
		return nil, err
	}
	return k, nil
}

// KeyID is a public key's identity: the hex SHA-256 of its SPKI DER.
func KeyID(pub crypto.PublicKey) (string, error) {
	der, err := x509.MarshalPKIXPublicKey(pub)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:]), nil
}

// ParseDeviceKey reads a device's key, the standard base64 of a P-256 SPKI
// DER, and gives the DER and its KeyID. Any other key is an error.
func ParseDeviceKey(b64 string) (spkiDER []byte, id string, err error) {
	if base64.StdEncoding.DecodedLen(len(b64)) > maxDeviceKey {
		return nil, "", errors.New("the key is too long for a P-256 key")
	}
	der, err := base64.StdEncoding.Strict().DecodeString(b64)
	if err != nil {
		return nil, "", errors.New("the key is not standard base64")
	}
	if len(der) > maxDeviceKey {
		return nil, "", errors.New("the key is too long for a P-256 key")
	}
	pub, err := x509.ParsePKIXPublicKey(der)
	if err != nil {
		return nil, "", errors.New("the key is not an SPKI public key")
	}
	if !isP256(pub) {
		return nil, "", errors.New("the key is not a P-256 key")
	}
	id, err = KeyID(pub)
	if err != nil {
		return nil, "", err
	}
	if again, _ := x509.MarshalPKIXPublicKey(pub); string(again) != string(der) {
		return nil, "", errors.New("the key is not in its plain DER form")
	}
	return der, id, nil
}

// isP256 tells whether pub is an ECDSA P-256 public key.
func isP256(pub crypto.PublicKey) bool {
	k, ok := pub.(*ecdsa.PublicKey)
	return ok && k.Curve == elliptic.P256()
}
