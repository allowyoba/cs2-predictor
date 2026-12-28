// Package quota handles provider request limits.
package quota

import (
	"net/http"
	"strconv"
	"time"
)

func RetryAt(raw string, now time.Time, fallback time.Duration) time.Time {
	if secs, err := strconv.ParseInt(raw, 10, 32); err == nil && secs > 0 {
		return now.Add(time.Duration(secs) * time.Second)
	}
	if date, err := http.ParseTime(raw); err == nil && date.After(now) {
		return date
	}
	return now.Add(fallback)
}
