package config

import (
	"bytes"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// defaults fills in what a build host leaves unset.
func (h *BuildHost) defaults() {
	if h.JobRoot == "" {
		h.JobRoot = "/var/tmp/fleet-jobs"
	}
	if h.CacheDir == "" {
		h.CacheDir = "/var/cache/fleet-deps"
	}
	if h.WakeTimeout == 0 {
		h.WakeTimeout = 5 * time.Minute
	}
}

// check says what is wrong with the build host called name.
func (h BuildHost) check(name string) error {
	if len(h.Exec) == 0 {
		return fmt.Errorf("%s: exec is empty (want e.g. [docker, --context, %s])", name, name)
	}
	if h.SSH == "" {
		return fmt.Errorf("%s: ssh is empty (the rsync target, e.g. fleetbuild@%s)", name, name)
	}
	if h.HostKey != "" {
		if err := checkHostKey(h.HostKey); err != nil {
			return fmt.Errorf("%s: host_key: %w", name, err)
		}
	} else if !h.TrustFirstUse {
		return fmt.Errorf("%s: host_key is empty: pin it (fleet-gcp hostkey prints it) or set trust_first_use: true", name)
	}
	if h.Capacity.CPU <= 0 || h.Capacity.MemGB <= 0 {
		return fmt.Errorf("%s: capacity needs cpu and mem_gb", name)
	}
	if len(h.Wake) > 0 && strings.TrimSpace(h.Wake[0]) == "" {
		return fmt.Errorf("%s: wake is an argv: its first word is empty", name)
	}
	if h.WakeTimeout < 0 {
		return fmt.Errorf("%s: wake_timeout is negative", name)
	}
	if !filepath.IsAbs(h.JobRoot) || !filepath.IsAbs(h.CacheDir) {
		return fmt.Errorf("%s: job_root and cache_dir must be absolute", name)
	}
	return nil
}

// A temporary host's exec and ssh come over the API, and exec is an argv fleetd runs on its own machine: only
// docker, reaching the host by a context or over ssh, is taken.
var (
	dockerContext = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)
	tempSSH       = regexp.MustCompile(`^([a-zA-Z0-9_][a-zA-Z0-9_.-]*@)?[a-zA-Z0-9][a-zA-Z0-9.-]*(:[0-9]{1,5})?$`)
)

// ParseTemporaryHost reads the spec of a build host added while fleetd runs: JSON with the keys of a build_hosts entry.
func ParseTemporaryHost(name string, spec []byte) (BuildHost, error) {
	var h BuildHost
	if !hostAlias.MatchString(name) {
		return h, fmt.Errorf("%q: want letters, digits, . _ -", name)
	}
	dec := yaml.NewDecoder(bytes.NewReader(spec)) // JSON is YAML, so the keys and their checks are fleet.yaml's own
	dec.KnownFields(true)
	if err := dec.Decode(&h); err != nil {
		return h, fmt.Errorf("%s: spec: %w", name, err)
	}
	switch {
	case h.HostKey == "":
		return h, fmt.Errorf("%s: host_key is missing", name)
	case h.TrustFirstUse:
		return h, fmt.Errorf("%s: trust_first_use is not for a temporary host: pin its host_key", name)
	case len(h.Wake) > 0 || h.WakeTimeout != 0:
		return h, fmt.Errorf("%s: a temporary host has no wake", name)
	case h.Disabled:
		return h, fmt.Errorf("%s: a temporary host is not added disabled", name)
	case !tempSSH.MatchString(h.SSH):
		return h, fmt.Errorf("%s: ssh %q: want user@host", name, h.SSH)
	}
	if err := checkDockerExec(h.Exec); err != nil {
		return h, fmt.Errorf("%s: %w", name, err)
	}
	h.defaults()
	return h, h.check(name)
}

func checkDockerExec(argv []string) error {
	if len(argv) == 3 && argv[0] == "docker" {
		target, ssh := strings.CutPrefix(argv[2], "ssh://")
		if argv[1] == "--context" && dockerContext.MatchString(argv[2]) && argv[2] != "default" || argv[1] == "-H" && ssh && tempSSH.MatchString(target) {
			return nil
		}
	}
	return errors.New("exec: want [docker, --context, NAME], not the context default, or [docker, -H, ssh://user@host]")
}
