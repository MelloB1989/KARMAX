package main

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/work"
)

func TestDoctorNamesTheOtherInstall(t *testing.T) {
	got := strings.Join(workProblems(work.Status{Mode: work.Shadow, OtherInstall: "abc, since Monday"}), "\n")
	if !strings.Contains(got, "abc, since Monday") || !strings.Contains(got, "karmax work install take") {
		t.Errorf("%q", got)
	}
}
