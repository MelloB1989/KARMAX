package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestMarksSince(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	for s, want := range map[string]time.Time{"3h": now.Add(-3 * time.Hour), "2026-12-24T09:30:00Z": time.Date(2026, 12, 24, 9, 30, 0, 0, time.UTC),
		"2026-12-20": time.Date(2026, 12, 20, 0, 0, 0, 0, time.Local)} {
		if got, err := marksSince(s, now); err != nil || !got.Equal(want) {
			t.Errorf("%s: %v %v", s, got, err)
		}
	}
	for _, s := range []string{"", "soon", "-3h"} {
		if _, err := marksSince(s, now); err == nil {
			t.Errorf("%q is taken for a time", s)
		}
	}
}

func TestRenderMarks(t *testing.T) {
	var b bytes.Buffer
	renderMarks(&b, map[string]any{"marks": []any{
		map[string]any{"id": "a1", "kind": "outdated", "at": "2026-12-24T09:30:00Z", "older": "On alder.", "older_at": "2026-12-20T09:30:00Z", "newer": "On birch.", "newer_at": "2026-12-23T09:30:00Z", "p": 0.95},
		map[string]any{"id": "b2", "kind": "same", "undone": true, "older": "On birch.", "newer": "Still on birch."}}})
	for _, want := range []string{"a1", "older    2026-12-20  On alder.", "newer    2026-12-23  On birch.", "same, undone", "not kept"} {
		if !strings.Contains(b.String(), want) {
			t.Errorf("missing %q in:\n%s", want, b.String())
		}
	}
}
