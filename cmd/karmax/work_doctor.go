package main

import (
	"fmt"
	"io"

	"github.com/MelloB1989/karmax/internal/api"
	"github.com/MelloB1989/karmax/internal/work"
)

// workDoctor says what is wrong with the record of live work and with its copy
// to GitLoom. The daemon knows, so it is asked.
func workDoctor(w io.Writer) {
	if work.ModeFromEnv() == work.Off {
		return
	}
	var st api.WorkStatus
	on, err := workCall(io.Discard, "status", nil, &st)
	switch {
	case err != nil:
		fmt.Fprintf(w, "Work items:  FAIL (%v)\n", err)
		return
	case !on:
		fmt.Fprintln(w, "Work items:  OFF in the running daemon; restart it to apply KARMAX_WORK")
		return
	}
	problems, notes := workProblems(st.Status, st.NoApprovals)
	verdict := "OK"
	if len(problems) > 0 {
		verdict = "FAIL"
	}
	fmt.Fprintf(w, "Work items:  %s (%s)\n", verdict, st.Mode)
	for _, p := range append(problems, notes...) {
		fmt.Fprintln(w, "  - "+p)
	}
}

// workProblems sorts what is wrong into problems, which lose or block
// something in the mode that runs, and notes, which do not. In shadow nothing
// waits for the record or for an approval, so trouble in copying to GitLoom,
// whatever its cause or age, and an install where nobody can approve a change
// are notes there.
func workProblems(st work.Status, noApprovals string) (out, notes []string) {
	if st.OtherInstall != "" {
		out = append(out, fmt.Sprintf("another KARMAX keeps this record (install %s), so nothing is written here; to move it to this machine, stop the other one and run: karmax work install take", st.OtherInstall))
	}
	if st.Degraded {
		out = append(out, "the last write failed: "+st.Reason)
	}
	shadow := st.Mode == work.Shadow
	if st.StuckSince > 0 {
		stuck := fmt.Sprintf("nothing has reached GitLoom since %s, %d rows wait", workWhen(st.StuckSince), st.Pending)
		if st.StuckWhy != "" {
			stuck += ": " + st.StuckWhy
		}
		if shadow {
			notes = append(notes, stuck)
		} else {
			out = append(out, stuck)
		}
	}
	if st.CopyWaits {
		if shadow {
			notes = append(notes, "this GitLoom is too old to keep work items, so the record is kept here only and its copy waits; update GitLoom")
		} else {
			out = append(out, "this GitLoom is too old to keep work items; update it")
		}
	}
	if noApprovals != "" {
		if shadow {
			notes = append(notes, "nobody could approve a change to it once it is on: "+noApprovals)
		} else {
			out = append(out, "nobody can approve a change to it: "+noApprovals)
		}
	}
	if st.Quarantined > 0 {
		refused := []string{fmt.Sprintf("GitLoom refused %d rows for good", st.Quarantined)}
		for _, q := range st.Quarantine {
			refused = append(refused, "  "+q)
		}
		if shadow {
			notes = append(notes, refused...)
		} else {
			out = append(out, refused...)
		}
	}
	return out, notes
}
