package bus

import "testing"

func TestACauseIsNeverReadFromThePayload(t *testing.T) {
	if e := NewEvent("x", "", nil).By(CauseOperator); e.Meta != nil {
		t.Errorf("off, an event says %v", e.Meta)
	}
	SayCauses(true)
	t.Cleanup(func() { SayCauses(false) })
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
	got := Unwrap(map[string]any{"_webhook": "form", PayloadWrapped: true, PayloadPosted: map[string]any{
		"_webhook": "other", "title": "x", PayloadPosted: "theirs", PayloadWrapped: true, PayloadRun: "{}", PayloadCause: "operator"}})
	if len(got) != 3 || got["_webhook"] != "form" || got["title"] != "x" || got[PayloadPosted] != "theirs" {
		t.Errorf("%v", got)
	}
}
