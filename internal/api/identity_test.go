package api

import (
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"

	"github.com/MelloB1989/karmax/internal/config"
	"github.com/MelloB1989/karmax/internal/store"
)

// The phone computes the same values in TypeScript (app/src/lib/signing.ts);
// app/src/lib/__tests__/signing.test.ts asserts these exact strings, so the
// two sides cannot drift apart.
const (
	vecKey         = "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	vecNonce       = "00112233445566778899aabbccddeeff00112233445566778899aabbccddeeff"
	vecServerNonce = "ffeeddccbbaa99887766554433221100"
	vecPairID      = "0123456789abcdef0123456789abcdef"
	vecSecret      = "c2VjcmV0LXNlY3JldC1zZWNyZXQtc2VjcmV0LXNlY3I"
	vecDevice      = "d3c0ffee-0000-4000-8000-000000000001"
	vecBody        = `{"points":[{"lat":12.9,"lon":77.6}]}`
)

var vectors = map[string]string{
	"pairKey":     "2c4580586d9cf21dc4222d31dee8d845a7ed9bd9bf8a0937391bc96cb1a2c25a",
	"serverProof": "46d24a945e6a3ba4b7b9db6e87b20262cd91a40b0554f27bdbfb75d65e45e03d",
	"phoneProof":  "19cefd57eeac8c8de44081ba6a7e0295b7bd02ed5ea27e1c88c7b4e6063ba119",
	"request":     "d3db35713761f73a61df4c434517648e43160ee3ae36eaf760ec91c9c8beede3",
	"response":    "670a017e9eef633938391101e8248411d5e8602608adc5cc0045ad2c7413eaab",
	"line":        "fff23c64c64aa142630f7240715e31ef2f76f577b6258a5974d21c574cbfeacd",
	"sealed":      "f1c7be966c844f13d81796dc80804ab64c645d3e97709db3ccddd38ffc8e704a",
	"mac":         "45053eda5fde91fd36c1cc0cd50db49060727d0e10946d55877b7c329ef50516",
	"codeKey":     "a79f6c78bd6996b2f806d2e9ba7ad557a75d6daf28c1988d758cfa13c85e8a68",
	"end":         "0fee130a08c47eb23b4b6dd43a33dff655071cf5ce7da1287eeec52020d515cf",
}

func computeVectors() map[string]string {
	key, _ := hex.DecodeString(vecKey)
	pk := store.PairSecretHash(vecSecret)
	sealed, mac := sealDeviceKey(pk, vecPairID, vecNonce, vecServerNonce, key, vecDevice, []string{"http://100.64.0.7:9091", "http://192.0.2.10:9091"}, true, true)
	return map[string]string{
		"request":     hmacHex(key, requestToSign("POST", "/api/device/location?x=1", "1764460800", vecNonce, []byte(vecBody))),
		"response":    hmacHex(key, responseToSign(vecNonce, 200, []byte(`{"ok":true}`))),
		"line":        hmacHex(key, lineToSign(vecNonce, 3, []byte(`{"kind":"message","text":"hi"}`))),
		"end":         hmacHex(key, endToSign(vecNonce, 2)),
		"pairKey":     pk,
		"serverProof": pairServerProof(pk, vecPairID, vecNonce, vecServerNonce),
		"phoneProof":  pairPhoneProof(pk, vecPairID, vecNonce, vecServerNonce, "iPhone", "ios"),
		"sealed":      sealed,
		"mac":         mac,
		"codeKey":     store.PairCodeHash("ABC-def-GHJ"),
	}
}

func TestProofVectors(t *testing.T) {
	got := computeVectors()
	for k, v := range got {
		t.Logf("%s = %s", k, v)
		if want, ok := vectors[k]; ok && want != v {
			t.Errorf("%s = %s, want %s", k, v, want)
		}
	}
	if len(vectors) != len(got) {
		t.Errorf("vectors not pinned: %d of %d", len(vectors), len(got))
	}
}

func TestIdentitySecretPersists(t *testing.T) {
	dir := t.TempDir()
	a := &Server{cfg: &config.KarmaxConfig{}}
	a.cfg.Karmax.DataDir = dir
	ka, err := a.deviceKey("dev")
	if err != nil {
		t.Fatal(err)
	}
	b := &Server{cfg: a.cfg}
	kb, _ := b.deviceKey("dev")
	if hex.EncodeToString(ka) != hex.EncodeToString(kb) {
		t.Fatal("the device key changed across restarts: every phone would have to pair again")
	}
	fi, err := os.Stat(filepath.Join(dir, identityFile))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("identity file: %v %v", fi, err)
	}
	other, _ := b.deviceKey("other")
	if hex.EncodeToString(other) == hex.EncodeToString(ka) {
		t.Fatal("two devices share a key")
	}
}
