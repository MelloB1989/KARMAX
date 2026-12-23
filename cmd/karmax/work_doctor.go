package main

import (
	"fmt"
	"io"

	"github.com/MelloB1989/karmax/internal/work"
)

// workDoctor says what is wrong with the record of live work and with its copy
// to GitLoom. The daemon knows, so it is asked.
func workDoctor(w io.Writer) {
	if work.ModeFromEnv() == work.Off {
		return
	}
	var st work.Status
	on, err := workCall(io.Discard, "status", nil, &st)
	switch {
	case err != nil:
		fmt.Fprintf(w, "Work items:  FAIL (%v)\n", err)
		return
	case !on:
		fmt.Fprintln(w, "Work items:  OFF in the running daemon; restart it to apply KARMAX_WORK")
		return
	}
	problems := workProblems(st)
	if len(problems) == 0 {
		fmt.Fprintf(w, "Work items:  OK (%s)\n", st.Mode)
		return
	}
	fmt.Fprintf(w, "Work items:  FAIL (%s)\n", st.Mode)
	for _, p := range problems {
		fmt.Fprintln(w, "  - "+p)
	}
}

func workProblems(st work.Status) (out []string) {
	if st.Degraded {
		out = append(out, "the last write failed: "+st.Reason)
	}
	if st.StuckSince > 0 {
		out = append(out, fmt.Sprintf("nothing has reached GitLoom since %s, %d rows wait", workWhen(st.StuckSince), st.Pending))
	}
	if st.CopyWaits {
		out = append(out, "this GitLoom is too old to keep work items; update it")
	}
	if st.Quarantined > 0 {
		out = append(out, fmt.Sprintf("GitLoom refused %d rows for good", st.Quarantined))
		for _, q := range st.Quarantine {
			out = append(out, "  "+q)
		}
	}
	return out
}
