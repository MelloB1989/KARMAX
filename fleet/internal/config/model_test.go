package config

import "testing"

func TestTheBuiltInModelIsOneTheListAllows(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		list []string
		want string
	}{
		{nil, "sonnet"},
		{[]string{"sonnet"}, "sonnet"},
		{[]string{"sonnet", "opus"}, "opus"},
		{[]string{"sonnet", "Opus"}, "opus"},
		{[]string{"sonnet", "claude-opus-5-5"}, "claude-opus-5-5"},
		{[]string{"claude-opus-5-5", "opus"}, "opus"},
		{[]string{"haiku", "sonnet"}, "sonnet"},
		{[]string{"haiku"}, "haiku"},
	} {
		if got := BuiltInModel(c.list); got != c.want {
			t.Errorf("BuiltInModel(%v) = %q, want %q", c.list, got, c.want)
		}
	}
}
