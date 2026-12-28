package desk

import (
	"fmt"
	"testing"
	"time"
)

// What came out of Claude Code's queue before a message was sent says nothing of
// that message: a command that waited there is run, and no user line may follow it.
func TestReviewADequeueFromBeforeIsNotOfTheNewMessage(t *testing.T) {
	t.Parallel()
	since := time.Now()
	at := func(d time.Duration) string { return since.Add(d).UTC().Format(time.RFC3339Nano) }
	b := fmt.Sprintf(`{"type":"queue-operation","operation":"enqueue","timestamp":%q,"content":"/cost"}
{"type":"queue-operation","operation":"dequeue","timestamp":%q}
{"type":"system","subtype":"local_command","timestamp":%q,"content":"<command-name>/cost</command-name>"}
{"type":"user","timestamp":%q,"message":{"role":"user","content":"yes"}}
`, at(-time.Minute), at(-50*time.Second), at(-50*time.Second), at(time.Second))
	fate, err := FateOf(func(int64, int) ([]byte, int64, error) { return []byte(b), 0, nil }, func(s string) bool { return s == "yes" }, since)
	if err != nil || fate != FateRead {
		t.Errorf("fate %v %v", fate, err)
	}
}
