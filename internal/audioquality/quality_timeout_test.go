package audioquality

import (
	"testing"
	"time"
)

func TestInspectTimeoutScalesWithDuration(t *testing.T) {
	if got := inspectTimeout(0); got != 30*time.Second {
		t.Fatalf("unknown duration timeout = %s", got)
	}
	if got := inspectTimeout(7200); got != 6*time.Minute+30*time.Second {
		t.Fatalf("two-hour duration timeout = %s", got)
	}
	if got := inspectTimeout(24 * 60 * 60); got != 10*time.Minute {
		t.Fatalf("timeout cap = %s", got)
	}
}
