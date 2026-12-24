package bus

import "maps"

// Cause is who made an event happen, said by whoever publishes it. It travels in
// Meta and never in the payload, which may be a stranger's.
type Cause string

const (
	metaCause = "cause"

	// CauseOperator: a delivery the operator's own secret vouches for, or
	// something fetched with their own credentials.
	CauseOperator Cause = "operator"
	// CauseMessage: a message in a chat; its sender and its chat decide.
	CauseMessage Cause = "message"
	// CauseSource: KARMAX read it from a service; the chat it names decides,
	// under whatever kind it is published.
	CauseSource Cause = "source"
	// CauseSetter: a timer, a job or a delegation; its payload says who set it.
	CauseSetter Cause = "setter"
	// CauseRecord: KARMAX's own record of something that anybody may have
	// caused. It proves nothing.
	CauseRecord Cause = "record"
	// CauseNobody: anybody could have sent it.
	CauseNobody Cause = "nobody"
)

// Signed is the cause of a delivery: the operator's when a secret of theirs was checked.
func Signed(checked bool) Cause {
	if checked {
		return CauseOperator
	}
	return CauseNobody
}

// By is e with who caused it.
func (e Event) By(c Cause) Event {
	e.Meta = maps.Clone(e.Meta)
	if e.Meta == nil {
		e.Meta = map[string]string{}
	}
	e.Meta[metaCause] = string(c)
	return e
}

// Cause is what By said, "" for an event from before causes were said.
func (e Event) Cause() Cause { return Cause(e.Meta[metaCause]) }

// Fields of a payload that KARMAX itself writes and believes.
const (
	// PayloadPosted holds the body of a custom webhook, with KARMAX_PEOPLE=on.
	PayloadPosted = "posted"
	// PayloadCause is an event's cause in the trigger of a loop's run.
	PayloadCause = "karmax_cause"
	// PayloadRun is whose a run is that waited (runtime/waiters.go).
	PayloadRun = "karmax_run"
)

var reserved = []string{"event_kind", "event_id", "event_at", "memory_source", "karmax_circle", PayloadCause, PayloadRun,
	PayloadPosted, PayloadSenderVerified, "sender_is_operator", "_webhook", "webhook_id", "job_id", "timer_id"}

// DropReserved takes out of a payload somebody else wrote what only KARMAX may say.
func DropReserved(payload map[string]any) {
	for _, k := range reserved {
		delete(payload, k)
	}
}

// Fields is a payload for a template or a matcher: a webhook's body as if it
// were at the top, under KARMAX's own fields. Nothing in it proves anything.
func Fields(payload map[string]any) map[string]any {
	posted, ok := payload[PayloadPosted].(map[string]any)
	if !ok {
		return payload
	}
	out := maps.Clone(posted)
	maps.Copy(out, payload)
	return out
}
