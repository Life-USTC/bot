package retry

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// AfterDelay reads the server's Retry-After value as delay-seconds or an HTTP date.
func AfterDelay(resp *http.Response, now time.Time) (time.Duration, bool) {
	if resp == nil {
		return 0, false
	}
	value := retryAfterHeader(resp.Header)
	if value == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 {
		if seconds > int64((time.Duration(1<<63-1))/time.Second) {
			return time.Duration(1<<63 - 1), true
		}
		return time.Duration(seconds) * time.Second, true
	}
	when, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	if !when.After(now) {
		return 0, true
	}
	return when.Sub(now), true
}

func retryAfterHeader(header http.Header) string {
	if len(header) == 0 {
		return ""
	}
	if value := header.Get("Retry-After"); value != "" {
		return strings.TrimSpace(value)
	}
	for key, values := range header {
		if strings.EqualFold(key, "Retry-After") && len(values) > 0 {
			return strings.TrimSpace(values[0])
		}
	}
	return ""
}
