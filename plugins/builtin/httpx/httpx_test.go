package httpx

import (
	"net/http"
	"testing"
	"time"
)

func TestParseRetryAfterMs(t *testing.T) {
	if got := ParseRetryAfterMs("15"); got != 15000 {
		t.Fatalf("expected 15000ms for integer seconds, got %d", got)
	}
	if got := ParseRetryAfterMs("0"); got != 0 {
		t.Fatalf("expected 0 for 0 seconds, got %d", got)
	}
	if got := ParseRetryAfterMs("-5"); got != 0 {
		t.Fatalf("expected 0 for negative seconds, got %d", got)
	}

	future := time.Now().UTC().Add(12 * time.Second).Format(http.TimeFormat)
	if got := ParseRetryAfterMs(future); got < 9000 || got > 14000 {
		t.Fatalf("expected ~12000ms for HTTP-date %q, got %d", future, got)
	}

	past := time.Now().UTC().Add(-10 * time.Second).Format(http.TimeFormat)
	if got := ParseRetryAfterMs(past); got != 0 {
		t.Fatalf("expected 0 for past HTTP-date %q, got %d", past, got)
	}

	if got := ParseRetryAfterMs("not-a-date"); got != 0 {
		t.Fatalf("expected 0 for invalid Retry-After, got %d", got)
	}
}
