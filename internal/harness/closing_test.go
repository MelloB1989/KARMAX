package harness

import (
	"context"
	"os"
	"testing"
	"time"
)

// closingScript begins a command, and ends its turn only once it is stopped:
// with an error, as the CLI ends an interrupted turn, or with its answer.
func closingScript(end string) string {
	return `trap '` + end + `; exit 0' INT
while IFS= read -r line; do
  echo '{"type":"assistant","message":{"model":"m","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"send it"}}]}}' | sed 's/send it/post it/'
  while :; do sleep 0.05; done
done
`
}

// What a turn ran is known to the caller that gave up on it, also when the
// turn ends while its session is closed: a caller told of no call would have
// the same message done again. And its late answer has been heard by then.
func TestATurnThatEndsWhileItsSessionClosesIsKnownWhole(t *testing.T) {
	for name, end := range map[string]string{
		"with an error":   `printf "%s\n" "{\"type\":\"assistant\",\"message\":{\"model\":\"m\",\"content\":[{\"type\":\"tool_use\",\"id\":\"t2\",\"name\":\"Write\",\"input\":{}}]}}" "{\"type\":\"result\",\"subtype\":\"error_during_execution\",\"is_error\":true}"`,
		"with its answer": `printf "%s\n" "{\"type\":\"assistant\",\"message\":{\"model\":\"m\",\"content\":[{\"type\":\"tool_use\",\"id\":\"t2\",\"name\":\"Write\",\"input\":{}}]}}" "{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"done\"}"`,
	} {
		t.Run(name, func(t *testing.T) {
			audited := make(chan string, 20)
			sup := New(Config{
				Binary: writeScript(t, closingScript(end)), WorkdirRoot: t.TempDir(), MaxLive: 4, Env: os.Environ(),
				Policies: map[string]Policy{"agent": {TurnTimeout: 3 * time.Second, Idle: time.Minute}},
			}, newMemStore(), NewBreaker(0.95, nil), testLog{t}, func(_ string, tc ToolCall) { audited <- tc.Name })
			t.Cleanup(sup.Shutdown)
			heard := make(chan Turn, 1)
			turn, err := sup.SendWith(context.Background(), "agent:a", "agent", "go", Options{ToldEnd: true, OnLate: func(t Turn) {
				time.Sleep(200 * time.Millisecond) // a chat takes a moment
				heard <- t
			}})
			if err == nil {
				t.Fatal("the turn did not run out of time")
			}
			select {
			case <-heard:
			default:
				t.Error("the call returned before its late answer was heard")
			}
			names := map[string]int{}
			for _, tc := range turn.ToolCalls {
				names[tc.Name]++
			}
			if names["Bash"] != 1 || names["Write"] != 1 {
				t.Errorf("the caller is told of %v, want Bash and Write once each (unsure %v)", names, turn.Unsure)
			}
			if turn.Unsure {
				t.Error("everything it did is known, and it says it is unsure")
			}
			close(audited)
			n := map[string]int{}
			for a := range audited {
				n[a]++
			}
			if n["Bash"] != 1 || n["Write"] != 1 {
				t.Errorf("audited %v", n)
			}
		})
	}
}
