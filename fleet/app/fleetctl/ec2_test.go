package fleetctl

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The answer fleet-ec2 prints loads the instance's key into an ssh-agent
// through secret exec: run as it is printed, the agent holds the key.
func TestFleetEC2sAnswerLoadsTheKeyIntoAnSSHAgent(t *testing.T) {
	for _, tool := range []string{"ssh-agent", "ssh-add", "ssh-keygen", "pkill"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	script, err := os.ReadFile("../../scripts/fleet-ec2")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`with fleetctl secret exec (.*?), then export SSH_AUTH_SOCK=(\S+) and ssh `).FindSubmatch(script)
	if m == nil {
		t.Fatal("fleet-ec2's answer has no secret exec recipe")
	}
	dir := t.TempDir()
	vars := strings.NewReplacer("$secret", "ec2-T1", "$task", "T1", "${hours}", "4", "/work/", dir+"/")
	recipe, sock := vars.Replace(string(m[1])), vars.Replace(string(m[2]))
	if strings.Contains(recipe, "secret get") || strings.Contains(recipe, "$") {
		t.Fatalf("recipe %q", recipe)
	}
	key := filepath.Join(dir, "key")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	value, _ := os.ReadFile(key) // as fleet-ec2 stores it, its last newline kept
	words, err := exec.Command("sh", "-c", `eval "set -- $1"; printf '%s\0' "$@"`, "sh", recipe).Output()
	if err != nil {
		t.Fatal(err)
	}
	pairs, argv, err := execArgs(strings.Split(strings.TrimSuffix(string(words), "\x00"), "\x00"))
	if err != nil || len(pairs) != 1 || pairs[0].secret != "ec2-T1" {
		t.Fatalf("exec args = %v %v, %v", pairs, argv, err)
	}
	// A shim ssh-agent keeps the environment it starts with, for the check below.
	real, _ := exec.LookPath("ssh-agent")
	shim := filepath.Join(dir, "bin")
	if err := os.MkdirAll(shim, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(shim, "ssh-agent"), []byte("#!/bin/sh\ncat /proc/$$/environ > "+dir+"/agent.env\nexec "+real+` "$@"`+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { exec.Command("pkill", "-f", "ssh-agent -a "+sock).Run() })
	if err := runWithEnv(argv, append(os.Environ(), "PATH="+shim+":"+os.Getenv("PATH"), pairs[0].env+"="+string(value))); err != nil {
		t.Fatalf("the recipe: %v", err)
	}
	ls := exec.Command("ssh-add", "-l")
	ls.Env = append(os.Environ(), "SSH_AUTH_SOCK="+sock)
	held, err := ls.Output()
	if err != nil {
		t.Fatalf("ssh-add -l: %v", err)
	}
	fp, _ := exec.Command("ssh-keygen", "-lf", key+".pub").Output()
	if f := strings.Fields(string(fp)); len(f) < 2 || !strings.Contains(string(held), f[1]) {
		t.Fatalf("the agent holds %q, not %q", held, fp)
	}
	dumped, err := os.ReadFile(filepath.Join(dir, "agent.env"))
	if err != nil {
		t.Fatal(err)
	}
	for _, kv := range strings.Split(string(dumped), "\x00") {
		if strings.HasPrefix(kv, pairs[0].env+"=") {
			t.Fatalf("ssh-agent starts with %s in its environment", pairs[0].env)
		}
	}
}
