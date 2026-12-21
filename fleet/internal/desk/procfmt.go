package desk

import (
	"bytes"
	"encoding/binary"
	"strconv"
	"strings"
	"time"
)

// What darwin's kernel and tools answer with, read here so that tests run anywhere.

// lstart is a start time as LC_ALL=C TZ=UTC ps -o lstart= writes it, trimmed.
func lstart(sec int64) string {
	return time.Unix(sec, 0).UTC().Format("Mon Jan _2 15:04:05 2006")
}

// parseLstart is a start time lstart wrote, in UTC, however its day is padded.
func parseLstart(s string) (time.Time, bool) {
	t, err := time.Parse("Mon Jan 2 15:04:05 2006", strings.Join(strings.Fields(s), " "))
	return t, err == nil
}

// sameStart says whether a session file's procStart is the process's start:
// the same, or (lstart's, which ps and sysctl may round apart) within a second.
func sameStart(file, proc string) bool {
	if file == proc {
		return true
	}
	a, ok := parseLstart(file)
	b, ok2 := parseLstart(proc)
	return ok && ok2 && a.Sub(b).Abs() <= time.Second
}

// proc is a process as darwin's process table has it.
type proc struct {
	pid, ppid, uid int
	start          int64 // unix seconds
	comm           string
}

// childrenOf is each process's children, in the table's order.
func childrenOf(table []proc) map[int][]int {
	kids := map[int][]int{}
	for _, p := range table {
		if p.pid > 0 {
			kids[p.ppid] = append(kids[p.ppid], p.pid)
		}
	}
	return kids
}

// loginStart is when uid's console login began: the start of its earliest
// loginwindow, which a logout ends and the next login starts again.
func loginStart(table []proc, uid int) (int64, bool) {
	var at int64
	for _, p := range table {
		if p.comm == "loginwindow" && p.uid == uid && (at == 0 || p.start < at) {
			at = p.start
		}
	}
	return at, at != 0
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
