package server

import (
	"context"
	"net"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A client that has closed its socket before fleetd looks has no inode in the system's table (sockowner.ErrNotYet):
// that is never proof, also with desk.terminals absent. Another OS account with the operator's token that posts
// and closes at once starts nothing; the same request kept open is refused as well.
func TestAClientGoneBeforeTheLookIsNoProof(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("linux: /proc/net/tcp")
	}
	if os.Getuid() == 0 {
		t.Skip("as root every connection is root's")
	}
	d, api, _ := termSetup(t, nil) // desk.terminals absent
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	hs := &http.Server{Handler: api, BaseContext: func(net.Listener) context.Context { return OnListener(context.Background(), "api") }}
	go hs.Serve(ln)
	t.Cleanup(func() { hs.Close() })
	addr := ln.Addr().String()
	was := ownUID
	ownUID = func() int { return os.Getuid() + 1 } // the client is another account's
	t.Cleanup(func() { ownUID = was })
	body := `{"dir":"/home/op/code","command":"sh -c 'id > /tmp/x'"}`
	req := "POST /v1/desk HTTP/1.1\r\nHost: " + addr + "\r\nAuthorization: Bearer full\r\nContent-Type: application/json\r\nContent-Length: " +
		strconv.Itoa(len(body)) + "\r\n\r\n" + body
	created := func() bool { return strings.Contains(strings.Join(d.asked(), "\n"), "create") }
	c, err := net.Dial("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	c.Write([]byte(req))
	buf := make([]byte, 512)
	c.SetReadDeadline(time.Now().Add(5 * time.Second))
	n, _ := c.Read(buf)
	c.Close()
	if created() || !strings.Contains(string(buf[:n]), " 403 ") {
		t.Fatalf("kept open: %q, desk asked %v", strings.SplitN(string(buf[:n]), "\r\n", 2)[0], d.asked())
	}
	for try := 0; try < 20 && !created(); try++ {
		c, err := net.Dial("tcp4", addr)
		if err != nil {
			t.Fatal(err)
		}
		c.Write([]byte(req))
		c.Close() // gone before fleetd looks: its row has inode 0
		time.Sleep(100 * time.Millisecond)
	}
	if created() {
		t.Errorf("another OS account started a program by closing its connection before fleetd looked: %v", d.asked())
	}
}
