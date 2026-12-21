package main

import "net"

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
