package fleetapi

import "testing"

func TestShellTemplated(t *testing.T) {
	for _, tc := range []struct {
		argv []string
		want int
	}{
		{[]string{"sh", "-c", "echo {{project.id}}"}, 2},
		{[]string{"/bin/bash", "-lc", "echo hi", "{{project.id}}"}, -1}, // $0
		{[]string{"sh", "-c", `grep -- "$1" x`, "sh", "{{project.id}}"}, -1},
		{[]string{"bash", "-o", "pipefail", "-c", "{{vars.x}}"}, 4},
		{[]string{"bash", "--rcfile", "{{vars.x}}", "-c", "true"}, 2},
		{[]string{"env", "LANG=C", "sh", "-ec", "{{project.repo}}"}, 4},
		{[]string{"timeout", "5", "busybox", "sh", "-c", "ls {{project.base}}"}, 5},
		{[]string{"sh", "script.sh", "{{project.id}}"}, -1},
		{[]string{"git", "-c", "{{project.id}}"}, -1},
		{[]string{"ls", "{{project.repo}}/specs"}, -1},
		{[]string{"docker", "ps", "--format", `{{"{{"}}json .}}`}, -1},
	} {
		if got := ShellTemplated(tc.argv); got != tc.want {
			t.Errorf("%q: %d, want %d", tc.argv, got, tc.want)
		}
	}
}
