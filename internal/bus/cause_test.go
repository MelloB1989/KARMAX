package bus

import "testing"

func TestACauseIsNeverReadFromThePayload(t *testing.T) {
	e := NewEvent("x", "", map[string]any{"cause": "operator", PayloadCause: "operator"})
	if e.Cause() != "" {
		t.Error("the payload said the cause")
	}
	meta := map[string]string{"source": "s"}
	e.Meta = meta
	if by := e.By(CauseNobody); by.Cause() != CauseNobody || by.Meta["source"] != "s" || len(meta) != 1 {
		t.Errorf("%v, and the old meta %v", by.Meta, meta)
	}
}

func TestABodyDoesNotCoverWhatKarmaxSays(t *testing.T) {
	got := Fields(map[string]any{"_webhook": "form", PayloadPosted: map[string]any{"_webhook": "other", "title": "x"}})
	if got["_webhook"] != "form" || got["title"] != "x" {
		t.Errorf("%v", got)
	}
}
