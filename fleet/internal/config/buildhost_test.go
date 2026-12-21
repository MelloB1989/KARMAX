package config

import (
	"strings"
	"testing"
)

func TestBuildHostPinning(t *testing.T) {
	const key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIexample"
	cases := []struct {
		name string
		h    BuildHost
		want string
	}{
		{"pinned", BuildHost{HostKey: key}, ""},
		{"tofu", BuildHost{TrustFirstUse: true}, ""},
		{"unpinned", BuildHost{}, "pin it"},
		{"junk", BuildHost{HostKey: "nonsense"}, "host_key"},
		{"not base64", BuildHost{HostKey: "ssh-ed25519 !!!"}, "base64"},
		{"pinned and tofu", BuildHost{HostKey: key, TrustFirstUse: true}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := tc.h
			h.Exec, h.SSH = []string{"docker", "--context", "build-1"}, "fleet@build-1"
			h.Capacity = Capacity{CPU: 4, MemGB: 8}
			h.JobRoot, h.CacheDir = "/var/tmp/fleet-jobs", "/var/cache/fleet-deps"
			c := &Config{BuildHosts: map[string]BuildHost{"build-1": h}}
			c.projectDefaults()
			err := c.projectValidate()
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestKnownHostsLine(t *testing.T) {
	h := BuildHost{HostKey: "ssh-ed25519 AAAA comment"}
	if got := h.KnownHostsLine("192.0.2.9"); got != "192.0.2.9 ssh-ed25519 AAAA" {
		t.Fatalf("got %q", got)
	}
	if (BuildHost{}).KnownHostsLine("x") != "" {
		t.Fatal("unpinned has a line")
	}
}
