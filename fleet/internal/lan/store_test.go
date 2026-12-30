package lan

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// device is a device with a new key.
func device(t *testing.T, id, login string) Device {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, _ := x509.MarshalPKIXPublicKey(&k.PublicKey)
	kid, _ := KeyID(&k.PublicKey)
	return Device{ID: id, Login: login, Node: id + ".example.ts.net", Key: kid, SPKI: der,
		Given: time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)}
}

func TestStoreGiveDropKeep(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lan-devices.json")
	s, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("the file was made before the first change")
	}
	a, b := device(t, "nA", "alice@example.com"), device(t, "nB", "bob@example.com")
	if err := s.Give(a); err != nil {
		t.Fatal(err)
	}
	if err := s.Give(b); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(path); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Fatalf("file %v, %v", fi, err)
	}
	taken := b
	taken.Key, taken.SPKI = a.Key, a.SPKI
	if err := s.Give(taken); !errors.Is(err, ErrKeyTaken) {
		t.Fatalf("another device's key: %v", err)
	}
	a2 := device(t, "nA", "alice@example.com")
	if err := s.Give(a2); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.ByKey(a.Key); ok {
		t.Fatal("the device's earlier key still counts")
	}
	if d, ok := s.ByKey(a2.Key); !ok || d.ID != "nA" {
		t.Fatal("the new key is not there")
	}
	// The earlier key is free again, for another device.
	free := device(t, "nC", "carol@example.com")
	free.Key, free.SPKI = a.Key, a.SPKI
	if err := s.Give(free); err != nil {
		t.Fatal(err)
	}
	bad := device(t, "nD", "dan@example.com")
	bad.Key = strings.Repeat("0", 64)
	if err := s.Give(bad); err == nil {
		t.Fatal("a key id that is not its key's was taken")
	}
	if err := s.Give(Device{ID: "nE", SPKI: []byte("junk")}); err == nil {
		t.Fatal("a junk key was taken")
	}

	if err := s.Drop("nC"); err != nil {
		t.Fatal(err)
	}
	if err := s.Drop("nobody"); err != nil {
		t.Fatal(err)
	}
	s2, err := OpenStore(path)
	if err != nil {
		t.Fatal(err)
	}
	all := s2.All()
	if len(all) != 2 || all[0].ID != "nA" || all[0].Key != a2.Key || all[1].ID != "nB" || all[1].Node != "nB.example.ts.net" {
		t.Fatalf("after reopening: %+v", all)
	}
	if _, ok := s2.Get("nC"); ok {
		t.Fatal("a dropped key came back")
	}
	if d, ok := s2.Get("nB"); !ok || d.Login != "bob@example.com" || !d.Given.Equal(b.Given) {
		t.Fatalf("Get: %+v", d)
	}
	// What Get gives is a copy.
	d, _ := s2.Get("nB")
	d.SPKI[0] ^= 1
	if d2, _ := s2.Get("nB"); d2.SPKI[0] == d.SPKI[0] {
		t.Fatal("Get gave the store's own SPKI")
	}
}

func TestStoreProvedWrittenOnceAMinute(t *testing.T) {
	path := filepath.Join(t.TempDir(), "lan-devices.json")
	s, _ := OpenStore(path)
	if err := s.Give(device(t, "nA", "alice@example.com")); err != nil {
		t.Fatal(err)
	}
	onDisk := func() time.Time {
		s2, err := OpenStore(path)
		if err != nil {
			t.Fatal(err)
		}
		d, _ := s2.Get("nA")
		return d.Proved
	}
	t0 := time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC)
	steps := []struct {
		at   time.Duration
		disk time.Duration
	}{
		{0, 0},                                 // the first: written
		{30 * time.Second, 0},                  // within the minute: kept in memory only
		{59 * time.Second, 0},                  //
		{61 * time.Second, 61 * time.Second},   // a minute on: written
		{90 * time.Second, 61 * time.Second},   //
		{125 * time.Second, 125 * time.Second}, //
	}
	for _, st := range steps {
		if err := s.Proved("nA", t0.Add(st.at)); err != nil {
			t.Fatal(err)
		}
		if d, _ := s.Get("nA"); !d.Proved.Equal(t0.Add(st.at)) {
			t.Fatalf("at %v: in memory %v", st.at, d.Proved)
		}
		if got := onDisk(); !got.Equal(t0.Add(st.disk)) {
			t.Fatalf("at %v: on disk %v, want %v", st.at, got, t0.Add(st.disk))
		}
	}
	if err := s.Proved("nA", t0.Add(90*time.Second)); err != nil { // within clockSlack: two proofs out of order
		t.Fatal(err)
	}
	if d, _ := s.Get("nA"); !d.Proved.Equal(t0.Add(125 * time.Second)) {
		t.Fatal("an older proof replaced a newer one")
	}
	if err := s.Proved("nA", t0); err != nil { // the newer one is more than clockSlack ahead: its clock was wrong
		t.Fatal(err)
	}
	if d, _ := s.Get("nA"); !d.Proved.Equal(t0) || !onDisk().Equal(t0) {
		t.Fatal("a proof from a clock that was ahead was not replaced, in memory and on disk")
	}
	if err := s.Proved("nobody", t0); err != nil {
		t.Fatal(err)
	}
}

func TestOpenStoreRefuses(t *testing.T) {
	dir := t.TempDir()
	s, _ := OpenStore(filepath.Join(dir, "d.json"))
	_ = s.Give(device(t, "nA", "alice@example.com"))
	b, _ := os.ReadFile(filepath.Join(dir, "d.json"))
	write := func(name string, data []byte, mode os.FileMode) string {
		p := filepath.Join(dir, name)
		_ = os.WriteFile(p, data, mode)
		_ = os.Chmod(p, mode)
		return p
	}
	cases := map[string]string{
		"junk":       write("junk.json", []byte("{"), 0o600),
		"folder":     filepath.Join(dir, "folder"),
		"wrong id":   write("id.json", []byte(strings.Replace(string(b), `"key": "`, `"key": "00`, 1)), 0o600),
		"twice":      write("twice.json", []byte(strings.Replace(string(b), `"devices": [`, `"devices": [`+devJSON(t, b)+`,`, 1)), 0o600),
		"no id":      write("noid.json", []byte(strings.Replace(string(b), `"device": "nA"`, `"device": ""`, 1)), 0o600),
		"unreadable": filepath.Join(dir, "x.json"),
	}
	_ = os.Mkdir(cases["folder"], 0o700)
	if runtime.GOOS != "windows" {
		cases["others"] = write("others.json", b, 0o644)
	} else {
		delete(cases, "unreadable")
	}
	_ = os.Symlink(filepath.Join(dir, "d.json"), cases["unreadable"])
	for name, p := range cases {
		if _, err := OpenStore(p); err == nil {
			t.Errorf("%s: opened", name)
		}
	}
	if _, err := OpenStore(filepath.Join(dir, "d.json")); err != nil {
		t.Fatal(err)
	}
}

// devJSON is the first device in a store's file, as JSON.
func devJSON(t *testing.T, file []byte) string {
	s := string(file)
	i := strings.Index(s, "{\n      \"device\"")
	j := strings.Index(s[i:], "}")
	if i < 0 || j < 0 {
		t.Fatal("no device in the file")
	}
	return s[i : i+j+1]
}

func TestStoreConcurrent(t *testing.T) {
	s, _ := OpenStore(filepath.Join(t.TempDir(), "d.json"))
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			d := device(t, "n"+string(rune('A'+i)), "alice@example.com")
			for range 5 {
				_ = s.Give(d)
				_ = s.Proved(d.ID, time.Now())
				s.ByKey(d.Key)
				s.All()
			}
			if i%2 == 0 {
				_ = s.Drop(d.ID)
			}
		}()
	}
	wg.Wait()
	if n := len(s.All()); n != 4 {
		t.Fatalf("%d devices, want 4", n)
	}
}
