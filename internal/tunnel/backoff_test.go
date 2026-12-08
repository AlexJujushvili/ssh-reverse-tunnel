package tunnel

import (
	"testing"
	"time"

	"rssh/internal/config"
)

func TestBackoffStaysWithinBounds(t *testing.T) {
	cfg := config.Default()
	cfg.Behavior.ReconnectMinDelay = config.Duration(100 * time.Millisecond)
	cfg.Behavior.ReconnectMaxDelay = config.Duration(2 * time.Second)

	tt := &Tunnel{cfg: cfg}
	min := cfg.Behavior.ReconnectMinDelay.Std()
	max := cfg.Behavior.ReconnectMaxDelay.Std()

	for attempt := 1; attempt <= 50; attempt++ {
		d := tt.backoff(attempt)
		if d < min || d > max {
			t.Fatalf("attempt %d: delay %v outside [%v, %v]", attempt, d, min, max)
		}
	}
}

func TestBackoffGrows(t *testing.T) {
	cfg := config.Default()
	cfg.Behavior.ReconnectMinDelay = config.Duration(100 * time.Millisecond)
	cfg.Behavior.ReconnectMaxDelay = config.Duration(10 * time.Second)
	tt := &Tunnel{cfg: cfg}

	first := tt.backoff(1)
	last := tt.backoff(20)
	if last <= first {
		t.Fatalf("backoff did not grow: first=%v last=%v", first, last)
	}
}
