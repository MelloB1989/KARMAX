package link

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"testing"
)

// The masks know a value by sums alone. No spelling that add makes of it may
// stay in this process's memory: serve lives as long as the devpod. The test
// itself knows each spelling only with every bit turned, and looks for that.
func TestMasksLeaveNoSpellingInMemory(t *testing.T) {
	turn := func(b []byte) []byte {
		for i := range b {
			b[i] = ^b[i]
		}
		return b
	}
	m := newMasks()
	var turned [][]byte
	end := make(chan struct{})
	defer close(end)
	for range 20 {
		v := make([]byte, 40)
		_, _ = rand.Read(v)
		for i := range v {
			v[i] = 'a' + v[i]%26
		}
		x := make([]byte, hex.EncodedLen(len(v)))
		hex.Encode(x, v)
		turned = append(turned, turn(x[len(x)-16:]))
		for before := range 3 {
			in := append(make([]byte, before), v...)
			b := make([]byte, base64.RawStdEncoding.EncodedLen(len(in)))
			base64.RawStdEncoding.Encode(b, in)
			whole := len(in) / 3 * 4 // what comes after may depend on more than v
			turned = append(turned, bytes.Clone(turn(b[whole-16:whole])))
			clear(b)
			clear(in)
		}
		clear(x[:len(x)-16])
		// As in serve: what took the value lives on, and waits.
		took := make(chan bool)
		go func() {
			took <- m.add(v)
			<-end
		}()
		if !<-took {
			t.Fatal("the value was not taken")
		}
		clear(v)
	}
	if n := inMemory(t, turned); n > 0 {
		t.Errorf("%d spellings of values are still in memory", n)
	}
	// The control: what is kept is found.
	kept := turn(bytes.Clone(turned[0]))
	if inMemory(t, turned[:1]) == 0 {
		t.Error("CONTROL FAILED: a spelling that is kept was not found")
	}
	clear(kept)
}

// inMemory says how many of the turned texts stand unturned in this process's
// writable memory.
func inMemory(t *testing.T, turned [][]byte) (n int) {
	maps, err := os.ReadFile("/proc/self/maps")
	if err != nil {
		t.Skip(err)
	}
	mem, err := os.Open("/proc/self/mem")
	if err != nil {
		t.Skip(err)
	}
	defer mem.Close()
	first := map[byte][]int{}
	for i, w := range turned {
		first[^w[0]] = append(first[^w[0]], i)
	}
	seen := map[int]bool{}
	buf := make([]byte, 1<<20)
	for _, line := range strings.Split(string(maps), "\n") {
		var from, to int64
		var may string
		if _, err := fmt.Sscanf(line, "%x-%x %s", &from, &to, &may); err != nil || !strings.HasPrefix(may, "rw") {
			continue
		}
		for at := from; at < to; at += int64(len(buf)) - 64 {
			got, _ := mem.ReadAt(buf[:min(int64(len(buf)), to-at)], at)
			for i := range got {
			next:
				for _, k := range first[buf[i]] {
					if i+len(turned[k]) > got {
						continue
					}
					for j, c := range turned[k] {
						if buf[i+j] != ^c {
							continue next
						}
					}
					seen[k] = true
				}
			}
		}
	}
	clear(buf)
	return len(seen)
}
