package main

import (
	"strings"
	"testing"

	"github.com/MelloB1989/karmax/internal/work"
)

func TestDoctorNamesTheOtherInstall(t *testing.T) {
	problems, _ := workProblems(work.Status{Mode: work.Shadow, OtherInstall: "abc, since Monday"}, "")
	got := strings.Join(problems, "\n")
	if !strings.Contains(got, "abc, since Monday") || !strings.Contains(got, "karmax work install take") {
		t.Errorf("%q", got)
	}
}
