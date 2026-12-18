package quota

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// PassiveMaxAge bounds the age of a quota observation carried by a usage event.
const PassiveMaxAge = 5 * time.Minute

const (
	passiveFiveHours = 5 * time.Hour
	passiveWeek      = 7 * 24 * time.Hour
)

// SupportsResponseHeaders reports whether the provider has a passive quota adapter.
func SupportsResponseHeaders(provider string) bool {
	switch providerKey(provider) {
	case "claude", "codex":
		return true
	default:
		return false
	}
}

// SupportsResponseWindow reports whether one usage response can measure this
// window. Scoped or provider-specific windows need the active quota endpoint.
func SupportsResponseWindow(provider, id string) bool {
	switch providerKey(provider) {
	case "codex":
		return id == "five-hour" || id == "weekly"
	case "claude":
		return id == "five-hour" || id == "seven-day"
	default:
		return false
	}
}

// FromResponseHeaders reads measured account quota for Claude and Codex. The
// upstream response Date anchors the sample, with requestedAt as a fallback
// if Date is absent. Usage can arrive well after the headers of a streaming
// response. Both return values are zero when no usable windows were measured.
func FromResponseHeaders(provider string, headers http.Header, requestedAt, now time.Time) (windows []Window, observedAt time.Time) {
	at := requestedAt
	if date, present := passiveHeader(headers, "Date"); present {
		var err error
		at, err = http.ParseTime(date)
		if err != nil {
			return nil, time.Time{}
		}
	}
	observedAt = at
	// Date has second precision. A request started in that same second is a
	// more precise lower bound for ordering, but not for relative deadlines.
	if requestedAt.After(at) && requestedAt.Sub(at) < time.Second {
		observedAt = requestedAt
	}
	if observedAt.IsZero() || observedAt.After(now) || now.Sub(observedAt) >= PassiveMaxAge {
		return nil, time.Time{}
	}
	at = at.UTC()

	switch providerKey(provider) {
	case "claude":
		for _, window := range []struct {
			label, id string
			length    time.Duration
		}{{"5h", "five-hour", passiveFiveHours}, {"7d", "seven-day", passiveWeek}} {
			prefix := "anthropic-ratelimit-unified-" + window.label + "-"
			used, ok := passiveUsed(headers, prefix+"utilization", 2)
			if !ok {
				continue
			}
			reset, _ := passiveHeader(headers, prefix+"reset")
			if resetAt := passiveAbsoluteReset(reset, now, window.length); !resetAt.IsZero() {
				windows = append(windows, Window{ID: window.id, RemainingPercent: 100 - min(100, used), ResetAt: resetAt})
			}
		}
	case "codex":
		windows = passiveCodexWindows(headers, at, now)
	}
	if len(windows) == 0 {
		return nil, time.Time{}
	}
	return windows, observedAt.UTC()
}

func passiveCodexWindows(headers http.Header, at, now time.Time) []Window {
	var slots [2]Window // five-hour, weekly
	for _, prefix := range []string{"x-codex-primary-", "x-codex-secondary-"} {
		minutes, _ := passiveHeader(headers, prefix+"window-minutes")
		var slot int
		var id string
		var length time.Duration
		switch minutes {
		case "300":
			slot, id, length = 0, "five-hour", passiveFiveHours
		case "10080":
			slot, id, length = 1, "weekly", passiveWeek
		default:
			continue
		}
		used, ok := passiveUsed(headers, prefix+"used-percent", 0)
		if !ok {
			continue
		}
		var resetAt time.Time
		if reset, present := passiveHeader(headers, prefix+"reset-at"); present {
			// An ambiguous or malformed absolute reset is not a missing one.
			resetAt = passiveAbsoluteReset(reset, now, length)
		} else {
			value, _ := passiveHeader(headers, prefix+"reset-after-seconds")
			seconds, err := strconv.ParseUint(value, 10, 32)
			if err == nil && seconds <= uint64(length/time.Second) {
				resetAt = at.Add(time.Duration(seconds) * time.Second)
			}
		}
		if !resetAt.After(now) {
			continue
		}
		w := Window{ID: id, RemainingPercent: 100 - min(100, used), ResetAt: resetAt}
		// Keep an unambiguous observation if the other slot is incomplete.
		// Only two slots are possible, so a disagreement leaves neither.
		if first := slots[slot]; first.ID != "" && first != w {
			slots[slot] = Window{}
		} else {
			slots[slot] = w
		}
	}
	var windows []Window
	for _, w := range slots {
		if w.ID != "" {
			windows = append(windows, w)
		}
	}
	return windows
}

// HTTP field names are case insensitive; usage events can preserve lowercase
// keys. Reject repeated case variants and multi-valued singleton headers.
// An empty value paired with present=true denotes a malformed header.
func passiveHeader(headers http.Header, name string) (value string, present bool) {
	for key, values := range headers {
		if !strings.EqualFold(key, name) {
			continue
		}
		if present || len(values) != 1 {
			return "", true
		}
		value, present = strings.Trim(values[0], " \t"), true
	}
	return value, present
}

func passiveUsed(headers http.Header, name string, decimalShift int64) (float64, bool) {
	value, _ := passiveHeader(headers, name)
	if strings.HasPrefix(value, "-") || len(value) > 64 || !decimal.MatchString(value) {
		return 0, false
	}
	if decimalShift != 0 {
		// Adjust the decimal exponent before converting to binary, so 0.55
		// utilization is exactly 55% used (45% left), not 55.00000000000001%.
		mantissa, exponent, hasExponent := strings.Cut(strings.ToLower(value), "e")
		if hasExponent {
			shift, err := strconv.ParseInt(exponent, 10, 32)
			if err != nil {
				return 0, false
			}
			decimalShift += shift
		}
		value = mantissa + "e" + strconv.FormatInt(decimalShift, 10)
	}
	used, err := strconv.ParseFloat(value, 64)
	return used, err == nil
}

func passiveAbsoluteReset(value string, now time.Time, length time.Duration) time.Time {
	seconds, err := strconv.ParseInt(value, 10, 64)
	// Bound plausible deadlines, allowing a little clock skew without
	// extending the observed reset itself.
	if err != nil || seconds <= 0 || seconds <= now.Unix() || seconds > now.Add(length+time.Minute).Unix() {
		return time.Time{}
	}
	return time.Unix(seconds, 0).UTC()
}
