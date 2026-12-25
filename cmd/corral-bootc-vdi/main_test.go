package main

import (
	"testing"
	"time"
)

func TestWaits(t *testing.T) {
	for text, want := range map[string]time.Duration{"7d": 7 * 24 * time.Hour, "36h": 36 * time.Hour, "none": 0} {
		if got, err := waits(text); err != nil || got != want {
			t.Errorf("%s: %s %v", text, got, err)
		}
	}
	for _, text := range []string{"", "7", "0", "0d", "-1d", "1m", "d", "366d", "1.5d", "99999999999999d"} {
		if got, err := waits(text); err == nil {
			t.Errorf("%q: %s", text, got)
		}
	}
}
