package server

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/fleet/internal/config"
	"github.com/MelloB1989/karmax/fleet/internal/custom"
)

func TestInstallYAMLIsTheClientPartOnlyForAnyPerson(t *testing.T) {
	_, api := setup(t)
	file := filepath.Join(t.TempDir(), custom.File)
	h := Tailnet(api, tailnetWho, tagDevices(t), &config.Tailnet{Listen: "100.64.0.1:7878"}, WithClient(func() (custom.Client, error) {
		c, err := custom.Load(file)
		return c.Client, err
	}))
	get := func(ip string) string {
		t.Helper()
		rec := tdo(t, h, "GET", "/install.yaml", ip, "", "")
		if rec.Code != 200 {
			t.Fatalf("install.yaml from %s: %d %s", ip, rec.Code, rec.Body)
		}
		return rec.Body.String()
	}
	if got := get(ramIP); got != "" {
		t.Errorf("with no file: %q", got)
	}
	write := func(s string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("client:\n  name: Nyx\ngroups:\n  builders:\n    logins: [friend@example.com]\n    access: [chat.view]\n")
	for _, ip := range []string{ramIP, outIP} { // tagged, and not
		if got := get(ip); strings.TrimSpace(got) != "client:\n    name: Nyx" {
			t.Errorf("from %s: %q", ip, got)
		}
	}
	write("client:\n  name: Ira\n") // read per request
	if got := get(ramIP); !strings.Contains(got, "Ira") {
		t.Errorf("after an edit: %q", got)
	}
	write("client: [")
	if got := get(ramIP); got != "" {
		t.Errorf("a broken file: %q", got)
	}
	if rec := tdo(t, h, "GET", "/install.yaml", taggedIP, "", ""); rec.Code != 403 {
		t.Errorf("a tagged Tailscale device: %d", rec.Code)
	}
}

func TestInstallYAMLWithNoneOrAnError(t *testing.T) {
	_, h, _ := tailnetSetup(t)
	if rec := tdo(t, h, "GET", "/install.yaml", ramIP, "", ""); rec.Code != 200 || rec.Body.Len() != 0 {
		t.Errorf("none given: %d %q", rec.Code, rec.Body)
	}
	_, api := setup(t)
	h = Tailnet(api, tailnetWho, tagDevices(t), &config.Tailnet{}, WithClient(func() (custom.Client, error) {
		return custom.Client{Name: "Nyx"}, errors.New("unreadable")
	}))
	if rec := tdo(t, h, "GET", "/install.yaml", ramIP, "", ""); rec.Code != 200 || rec.Body.Len() != 0 {
		t.Errorf("an error: %d %q", rec.Code, rec.Body)
	}
}
