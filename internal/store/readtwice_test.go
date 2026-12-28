package store

import (
	"errors"
	"testing"
)

func TestAReadIsTriedTwiceAndNoMore(t *testing.T) {
	down := errors.New("disk I/O error")
	for fails, want := range map[int]struct {
		tries int
		err   error
	}{0: {1, nil}, 1: {2, nil}, 2: {2, down}, 3: {2, down}} {
		tries := 0
		got, err := ReadTwice(func() (string, error) {
			if tries++; tries <= fails {
				return "", down
			}
			return "read", nil
		})
		if tries != want.tries || !errors.Is(err, want.err) || (err == nil) != (got == "read") {
			t.Errorf("failing %d times: %q, %v after %d tries; want %v after %d", fails, got, err, tries, want.err, want.tries)
		}
	}
}
