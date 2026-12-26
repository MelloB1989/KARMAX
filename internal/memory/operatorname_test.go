package memory

import "testing"

func TestTheOperatorsNameIsAskedAsI(t *testing.T) {
	t.Setenv("KARMAX_OPERATOR_NAME", "Ravi Kumar")
	t.Setenv("KARMAX_OPERATOR_ALIASES", "RK, Kumar ji")
	for q, want := range map[string]string{
		"What music does Ravi like?":        "What music does I like?",
		"Who is Ravi Kumar's dentist?":      "Who is my dentist?",
		"ravi ka rent kitna hai?":           "I ka rent kitna hai?",
		"What did RK say about Kestrel?":    "What did I say about Kestrel?",
		"Did Kumar ji pay Ravikiran?":       "Did I pay Ravikiran?",
		"Who is Ravi Kumar?":                "Who is Ravi Kumar?", // nothing left to find without the name
		"What music do I like?":             "What music do I like?",
		"When is Ravi's and Neha's flight?": "When is my and Neha's flight?",
	} {
		if got := asOperator(q); got != want {
			t.Errorf("asOperator(%q) = %q, want %q", q, got, want)
		}
	}
	t.Setenv("KARMAX_OPERATOR_NAME", "")
	t.Setenv("KARMAX_OPERATOR_ALIASES", "")
	if got := asOperator("What music does Ravi like?"); got != "What music does Ravi like?" {
		t.Errorf("with no name configured, got %q", got)
	}
}
