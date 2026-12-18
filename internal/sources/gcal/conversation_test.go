package gcal

import "testing"

func TestACalendarEventIsItsOwnConversation(t *testing.T) {
	a := Conversation("Me@Example.com", "ev1", "boss@example.com")
	if a.Key() != "conv:gcal:me@example.com/ev1" || a.Person != "boss@example.com" {
		t.Errorf("%+v %q", a, a.Key())
	}
}
