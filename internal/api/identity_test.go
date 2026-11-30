package api

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
)

// The phone computes the same proofs in TypeScript (app/src/lib/identity.ts);
// app/src/lib/__tests__/identity.test.ts asserts these exact values, so the
// two sides cannot drift apart.
const (
	vecNonce     = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	vecDevice    = "d3c0ffee-0000-4000-8000-000000000001"
	vecServerKey = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	vecCode      = "ABC-def-GHJ"
	vecHello     = "6fcd6d7a48e36f781b14a65c76eb7cedb71d52e27f719057c2b5331157881dc4"
	vecPair      = "c99eafe0d3cc9544f89308df6ad7d156c071556d01a16a3a128da2766f16e6ac"
)

func TestProofVectors(t *testing.T) {
	key, _ := hex.DecodeString(vecServerKey)
	if got := helloProof(key, vecDevice, vecNonce); got != vecHello {
		t.Errorf("hello proof = %s, want %s", got, vecHello)
	}
	if got := pairProof(store.PairCodeHash(vecCode), vecNonce); got != vecPair {
		t.Errorf("pair proof = %s, want %s", got, vecPair)
	}
}

func TestIdentitySecretPersists(t *testing.T) {
	dir := t.TempDir()
	a := &Server{cfg: &config.KarmaxConfig{}}
	a.cfg.Karmax.DataDir = dir
	ka, err := a.deviceServerKey("dev")
	if err != nil {
		t.Fatal(err)
	}
	b := &Server{cfg: a.cfg}
	kb, _ := b.deviceServerKey("dev")
	if hex.EncodeToString(ka) != hex.EncodeToString(kb) {
		t.Fatal("the server key changed across restarts: every phone would have to pair again")
	}
	fi, err := os.Stat(filepath.Join(dir, identityFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("identity file: %v %v", fi, err)
	}
	other, _ := b.deviceServerKey("other")
	if hex.EncodeToString(other) == hex.EncodeToString(ka) {
		t.Fatal("two devices share a server key")
	}
}
