package main

import (
	"io/fs"
	"net"
	"os"
	"time"
)

// localAddr says whether a listen address can be bound now: it names no
// address, or one of this host's.
func localAddr(address string, addrs func() ([]net.Addr, error)) (bool, error) {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false, err
	}
	ip := net.ParseIP(host)
	if host == "" || ip == nil || ip.IsUnspecified() {
		return true, nil
	}
	have, err := addrs()
	if err != nil {
		return false, err
	}
	for _, a := range have {
		if n, ok := a.(*net.IPNet); ok && n.IP.Equal(ip) {
			return true, nil
		}
	}
	return false, nil
}

// waitSocket returns once path is a unix socket, saying once that it is not yet.
func waitSocket(path string, every time.Duration, logf func(string, ...any)) {
	for logged := false; ; logged = true {
		if fi, err := os.Stat(path); err == nil && fi.Mode().Type() == fs.ModeSocket {
			return
		}
		if !logged {
			logf("tailnet api: no tailscaled socket at %s (the Tailscale app has none: run the open-source tailscaled); it listens once there is one", path)
		}
		time.Sleep(every)
	}
}
