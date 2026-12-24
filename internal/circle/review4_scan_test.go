package circle

import (
	"go/parser"
	"go/token"
	"testing"
)

// Review 4: ways to run a program that the scan does not see.
func TestReview4TheScanSeesEveryWayToRunAProgram(t *testing.T) {
	for name, src := range map[string]string{
		"exec under another name": `package p; import run "os/exec"; func f() { run.Command("claude").Run() }`,
		"exec imported by dot":    `package p; import . "os/exec"; func f() { Command("claude").Run() }`,
		"new(exec.Cmd)":           `package p; import "os/exec"; func f() { c := new(exec.Cmd); c.Path = "claude"; c.Run() }`,
		"var exec.Cmd":            `package p; import "os/exec"; func f() { var c exec.Cmd; c.Path = "claude"; c.Run() }`,
		"syscall.ForkExec":        `package p; import "syscall"; func f() { syscall.ForkExec("claude", nil, nil) }`,
	} {
		f, err := parser.ParseFile(token.NewFileSet(), "f.go", src, 0)
		if err != nil {
			t.Fatal(err)
		}
		if runs, _ := calls(f); !runs {
			t.Errorf("%s is not seen", name)
		}
	}
}
