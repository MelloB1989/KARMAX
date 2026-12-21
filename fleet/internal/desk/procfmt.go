package desk

import (
	"bytes"
	"encoding/binary"
	"strconv"
	"time"
)

// What darwin's kernel and tools answer with, read here so that tests run anywhere.

// lstart is a start time as LC_ALL=C TZ=UTC ps -o lstart= writes it, trimmed.
func lstart(sec int64) string {
	return time.Unix(sec, 0).UTC().Format("Mon Jan _2 15:04:05 2006")
}

// parseProcArgs2 is the argv in a kern.procargs2 answer: argc, the
// executable's path, NUL padding, then argc NUL-ended strings.
func parseProcArgs2(b []byte) []string {
	if len(b) < 4 {
		return nil
	}
	argc := int(binary.LittleEndian.Uint32(b))
	b = b[4:]
	i := bytes.IndexByte(b, 0)
	if i < 0 {
		return nil
	}
	b = bytes.TrimLeft(b[i:], "\x00")
	var argv []string
	for len(argv) < argc && len(b) > 0 {
		i := bytes.IndexByte(b, 0)
		if i < 0 {
			i = len(b)
		}
		argv = append(argv, string(b[:i]))
		b = b[min(i+1, len(b)):]
	}
	if len(argv) < argc {
		return nil
	}
	return argv
}

// parseLsof is the n (name) fields of lsof -Fn's output, grouped by its p
// (pid) fields, in the order of pids.
func parseLsof(out []byte, pids []int) []string {
	by := map[int][]string{}
	pid := -1
	for _, l := range bytes.Split(out, []byte("\n")) {
		if len(l) < 2 {
			continue
		}
		switch l[0] {
		case 'p':
			n, err := strconv.Atoi(string(l[1:]))
			if err != nil {
				n = -1
			}
			pid = n
		case 'n':
			if pid >= 0 {
				by[pid] = append(by[pid], string(l[1:]))
			}
		}
	}
	var names []string
	for _, p := range pids {
		names = append(names, by[p]...)
	}
	return names
}
