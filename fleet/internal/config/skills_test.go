package config

import (
	"slices"
	"testing"
)

// The lead's skill is never published, whatever skills.except says.
func TestUnpublishedKeepsTheLeadSkill(t *testing.T) {
	for _, tc := range []struct {
		except, want []string
	}{
		{nil, []string{"fleet", "fleet-memory", "karmax", "synced", LeadSkill}},
		{[]string{}, []string{LeadSkill}},
		{[]string{"mine"}, []string{"mine", LeadSkill}},
		{[]string{LeadSkill, "mine"}, []string{LeadSkill, "mine"}},
	} {
		s := Skills{Except: tc.except}
		if got := s.Unpublished(); !slices.Equal(got, tc.want) {
			t.Errorf("except %q: %q, want %q", tc.except, got, tc.want)
		}
		if len(tc.except) > 0 && &s.Unpublished()[0] == &tc.except[0] {
			t.Errorf("except %q: Unpublished shares Except's array", tc.except)
		}
	}
}
