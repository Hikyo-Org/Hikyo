package adapter

import (
	"net/http"
	"strconv"
	"time"
)

// RetryAfter reads a Retry-After value as nonnegative seconds from now, capped
// at RetryCap, or as an HTTP date returned in UTC without clamping. ok is false
// when the value is neither.
func RetryAfter(raw string, now time.Time) (at time.Time, ok bool) {
	if seconds, err := strconv.Atoi(raw); err == nil && seconds >= 0 {
		// Clamp before converting: a huge value would overflow Duration and
		// land in the past.
		return now.Add(time.Duration(min(seconds, int(RetryCap/time.Second))) * time.Second), true
	}
	if at, err := http.ParseTime(raw); err == nil {
		return at.UTC(), true
	}
	return time.Time{}, false
}
