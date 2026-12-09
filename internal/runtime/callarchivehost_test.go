package runtime

import "testing"

func TestTheEndOfACallIsReportedOnce(t *testing.T) {
	n := 0
	b := &voiceBrain{done: make(chan struct{}), ended: func() { n++ }}
	b.End()
	b.End()
	if n != 1 {
		t.Fatalf("ended was told %d times", n)
	}
	var rt *KarmaxRuntime
	rt.callEnded()
	(&KarmaxRuntime{}).callEnded()
}
