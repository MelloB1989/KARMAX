//go:build !linux

package main

import (
	"log"
	"net"
	"syscall"
	"time"
)

// addrEvery is how often an address this host does not have yet is looked for.
var addrEvery = 2 * time.Second

// freebind waits, where a socket cannot bind an address this host does not
// have yet, until the host has it.
func freebind(_, address string, _ syscall.RawConn) error {
	for logged := false; ; logged = true {
		ok, err := localAddr(address, net.InterfaceAddrs)
		if ok || err != nil {
			return err
		}
		if !logged {
			log.Printf("%s is not this host's yet: bound once it is", address)
		}
		time.Sleep(addrEvery)
	}
}

// tailnetBind waits for tailscaled's socket (the app has none), then for the
// address. On a Mac the tailnet is optional (ssh links reach fleetd): the rest
// serves meanwhile.
func tailnetBind(socket string) func(string, string, syscall.RawConn) error {
	return func(network, address string, c syscall.RawConn) error {
		waitTailscaled(socket, addrEvery, log.Printf)
		return freebind(network, address, c)
	}
}
