package runtime

import "testing"

func TestASessionIsNamedByItsKind(t *testing.T) {
	for _, tc := range [][3]string{
		{"task:t1", "task", "task:t1"}, {"main/a", "main", "orchestrator:main/a"}, {"chat:1", "chat", "orchestrator:chat:1"},
		{"loop-gateway/digest", "gateway", "loop:loop-gateway/digest"}, {"loop-summarize/digest", "loop-summarize", "loop:loop-summarize/digest"},
	} {
		if got := workActorOf(tc[0], tc[1]); got != tc[2] {
			t.Errorf("%s (%s) is %q, want %q", tc[0], tc[1], got, tc[2])
		}
	}
}
