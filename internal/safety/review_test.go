package safety

import "testing"

func TestReviewMaskOrdinary(t *testing.T) {
	for _, s := range []string{
		"The office is at 12 MG Road, Bengaluru, PIN: 560034.",
		"His address PIN is 560034.",
		"5003 is the error code the gateway returns.",
		"1042 is the order code for the lamp.",
		"The project token is ERC20-compatible.",
		"cache_key: user2024profile is what the API reads.",
		"idempotency_key=order_20260114_77 was used twice.",
		"primary_key: customer_id2 on the orders table.",
		"The roadmap sheet is 1BxiMVs0XRA5nFMdKvBdBZjgmUUqptlbs74OgvE2upms.",
		"Deployed as dpl_5WJWYSyB7BvgTj3EuwF37WMRg9A4 on Tuesday.",
		"Calendar event 7Hq2kP9xLm4TbN8wYc3RsJ6DfG1aQe5Zv moved.",
		"Order 403-8812345-9912345 ships Friday.",
		"Call +91 98450 12345 about it.",
		"commit 90f3cf8a fixes it",
		"UUID 550e8400-e29b-41d4-a716-446655440000",
		"Security code 2048 of the building act applies.",
		"secret: launch2027plan is the codename",
	} {
		if got := Mask(s); got != s {
			t.Errorf("%v\n  %q\n  %q", Secrets(s), s, got)
		}
	}
	f := NewFilter(knownFromEnv([]string{"DB_PASSWORD=postgres"})...)
	if s := "The team moved from MySQL to postgres."; f.Mask(s) != s {
		t.Errorf("env: %q", f.Mask(s))
	}
}
