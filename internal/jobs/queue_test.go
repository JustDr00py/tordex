package jobs

import (
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestBackoff(t *testing.T) {
	tests := []struct {
		attempt int
		base    time.Duration
	}{
		{0, 10 * time.Second},
		{1, 10 * time.Second},
		{2, 20 * time.Second},
		{3, 40 * time.Second},
		{9, 2560 * time.Second},
		{10, time.Hour}, // 5120s capped
		{50, time.Hour}, // no overflow
	}
	for _, tt := range tests {
		for range 50 {
			got := Backoff(tt.attempt)
			lo, hi := time.Duration(float64(tt.base)*0.8), time.Duration(float64(tt.base)*1.2)
			if got < lo || got > hi {
				t.Fatalf("Backoff(%d) = %v, want within [%v, %v]", tt.attempt, got, lo, hi)
			}
		}
	}
}

func TestPermanent(t *testing.T) {
	base := errors.New("bad payload")
	if Permanent(nil) != nil {
		t.Error("Permanent(nil) should be nil")
	}
	p := Permanent(base)
	if !IsPermanent(p) || !errors.Is(p, base) {
		t.Errorf("Permanent lost its identity: %v", p)
	}
	if !IsPermanent(fmt.Errorf("wrapped: %w", p)) {
		t.Error("IsPermanent should see through wrapping")
	}
	if IsPermanent(base) || IsPermanent(nil) {
		t.Error("plain errors are not permanent")
	}
}
