package engine

import (
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

// retryDelay is the wait before a retry: the response's Retry-After header if
// usable, else retryAfter; clamped to limit. No clock: a Retry-After date counts
// from the response's own Date header.
func retryDelay(headers map[string][]string, retryAfter, limit time.Duration) time.Duration {
	d, ok := headerDelay(headers)
	if !ok {
		d = retryAfter
	}
	return min(d, limit)
}

func headerDelay(headers map[string][]string) (time.Duration, bool) {
	v, ok := header(headers, "Retry-After")
	if !ok {
		return 0, false
	}
	if v != "" && strings.Trim(v, "0123456789") == "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n > math.MaxInt64/int64(time.Second) {
			return math.MaxInt64, true
		}
		return time.Duration(n) * time.Second, true
	}
	at, err := http.ParseTime(v)
	if err != nil {
		return 0, false
	}
	dv, ok := header(headers, "Date")
	if !ok {
		return 0, false
	}
	date, err := http.ParseTime(dv)
	if err != nil {
		return 0, false
	}
	return max(at.Sub(date), 0), true
}

// header returns the first value of the named header, matched case-insensitively.
func header(headers map[string][]string, name string) (string, bool) {
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	for _, k := range keys {
		if strings.EqualFold(k, name) && len(headers[k]) > 0 {
			return strings.TrimSpace(headers[k][0]), true
		}
	}
	return "", false
}
