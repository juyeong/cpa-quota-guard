package quota

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type object map[string]any

func decodeObject(raw json.RawMessage) (object, error) {
	// A provider can return an object encoded as a JSON string. Unwrap at most once.
	raw = bytes.TrimSpace(raw)
	if !json.Valid(raw) {
		return nil, ErrInvalidResponse
	}
	if raw[0] == '"' {
		var body string
		if json.Unmarshal(raw, &body) != nil || !json.Valid([]byte(body)) {
			return nil, ErrInvalidResponse
		}
		raw = []byte(body)
	}
	var result object
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	if err := decoder.Decode(&result); err != nil || result == nil {
		return nil, ErrInvalidResponse
	}
	return result, nil
}

func call(ctx context.Context, c Caller, a Account, method, endpoint string, headers map[string]string, body string) (object, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	raw, err := c.Call(ctx, a.AuthIndex, method, endpoint, headers, body)
	if err != nil {
		return nil, safeError(ctx, err, "provider quota request failed")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return decodeObject(raw)
}

func readAuth(ctx context.Context, c Caller, a Account) (object, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.RuntimeOnly || strings.TrimSpace(a.Name) == "" {
		return nil, ErrCredentialUnreadable
	}
	raw, err := c.ReadAuth(ctx, a.AuthIndex)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if errors.Is(err, context.Canceled) {
			return nil, context.Canceled
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return nil, context.DeadlineExceeded
		}
		return nil, ErrCredentialUnreadable
	}
	value, err := decodeObject(raw)
	if err != nil {
		return nil, ErrCredentialUnreadable
	}
	return value, nil
}

func record(value any) object {
	result, _ := value.(map[string]any)
	return result
}

func array(value any) []any {
	result, _ := value.([]any)
	return result
}

func field(fields object, keys ...string) any {
	for _, key := range keys {
		if value := fields[key]; value != nil {
			return value
		}
	}
	return nil
}

func text(value any) string {
	s, _ := value.(string)
	return strings.TrimSpace(s)
}

var decimal = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)

func number(value any) (float64, bool) {
	var s string
	switch v := value.(type) {
	case json.Number:
		s = string(v)
	case string:
		s = strings.TrimSpace(v)
		if !decimal.MatchString(s) {
			return 0, false
		}
	default:
		return 0, false
	}
	f, err := strconv.ParseFloat(s, 64)
	return f, err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

// normalizePercent removes binary floating-point noise from derived values
// while preserving genuine sub-percent measurements. Nine decimal places is
// far finer than provider quota precision and keeps integer thresholds exact.
func normalizePercent(value float64) float64 {
	return math.Round(value*1e9) / 1e9
}

func fracPercent(value any) (float64, bool) {
	if s := text(value); strings.HasSuffix(s, "%") {
		p, ok := number(strings.TrimSuffix(s, "%"))
		return p, ok && p >= 0 && p <= 100
	}
	f, ok := number(value)
	return normalizePercent(100 * f), ok && f >= 0 && f <= 1
}

func remainingFromUsed(value any) (float64, bool) {
	used, ok := number(value)
	if !ok || used < 0 {
		return 0, false
	}
	// Some plans report usage beyond the included allowance.
	return normalizePercent(math.Max(0, 100-used)), true
}

func appendUsed(windows []Window, id string, used any, reset time.Time) []Window {
	if remaining, ok := remainingFromUsed(used); ok {
		windows = append(windows, Window{ID: id, RemainingPercent: remaining, ResetAt: reset})
	}
	return windows
}

func binaryTrue(value any) bool {
	b, _ := value.(bool)
	return b
}

func unixTime(value any) time.Time {
	// A few endpoints use milliseconds instead of seconds. The magnitudes
	// differ substantially for contemporary timestamps.
	n, ok := number(value)
	if !ok || n <= 0 {
		return time.Time{}
	}
	if n >= 1e11 {
		n /= 1000
	}
	return unixSeconds(n)
}

func unixSeconds(n float64) time.Time {
	if n <= 0 || n >= 253402300800 { // Not representable as an RFC 3339 year.
		return time.Time{}
	}
	whole, fractional := math.Modf(n)
	return time.Unix(int64(whole), int64(math.Round(fractional*1e9))).UTC()
}

func absoluteReset(values ...any) time.Time {
	for _, v := range values {
		if s := text(v); s != "" {
			if ts, err := time.Parse(time.RFC3339Nano, s); err == nil {
				ts = ts.UTC()
				if year := ts.Year(); year >= 1 && year <= 9999 && !ts.IsZero() {
					return ts
				}
			}
		}
		if ts := unixTime(v); !ts.IsZero() {
			return ts
		}
	}
	return time.Time{}
}

func relativeReset(now time.Time, values ...any) time.Time {
	if now.IsZero() {
		return time.Time{}
	}
	for _, v := range values {
		if n, ok := number(v); ok && n > 0 && n < float64(math.MaxInt64)/float64(time.Second) {
			return now.Add(time.Duration(n * float64(time.Second))).UTC()
		}
	}
	return time.Time{}
}

func firstReset(values ...time.Time) time.Time {
	for _, value := range values {
		if !value.IsZero() {
			return value
		}
	}
	return time.Time{}
}

var nonID = regexp.MustCompile(`[^a-z0-9]+`)

func slug(s string) string {
	return strings.Trim(nonID.ReplaceAllString(strings.ToLower(s), "-"), "-")
}

// Use an explicit unique ID when possible. If a provider repeats it, derive a
// deterministic ID using the first free ordinal rather than overwriting.
func uniqueID(seen map[string]bool, id string) string {
	candidate := id
	for n := 2; seen[candidate]; n++ {
		candidate = id + "-" + strconv.Itoa(n)
	}
	seen[candidate] = true
	return candidate
}

func groupWindows(root object) []Window {
	return groupWindowsForProvider("", root)
}

func antigravityGroupWindows(root object) []Window {
	return groupWindowsForProvider("antigravity", root)
}

func groupWindowsForProvider(provider string, root object) []Window {
	var windows []Window
	seen := make(map[string]bool)
	for gi, rawGroup := range array(root["groups"]) {
		group := record(rawGroup)
		groupID := slug(text(field(group, "displayName", "display_name")))
		if groupID == "" {
			groupID = "group-" + strconv.Itoa(gi+1)
		}
		for _, rawBucket := range array(group["buckets"]) {
			bucket := record(rawBucket)
			id, kind := "", ""
			if provider == "antigravity" {
				id, kind = antigravityWindowID(groupID, bucket), antigravityWindowKind(bucket)
			} else {
				id = slug(text(field(bucket, "bucketId", "bucket_id")))
				if id == "" {
					label := slug(text(bucket["window"]))
					if label == "" {
						label = "bucket"
					}
					id = groupID + "-" + label
				}
			}
			// Allocate identities for missing rows as well, so adjacent IDs do
			// not shift when a provider omits one of the percentages.
			id = uniqueID(seen, id)
			remaining, ok := fracPercent(field(bucket, "remainingFraction", "remaining_fraction"))
			if !ok {
				continue
			}
			reset := absoluteReset(bucket["resetTime"], bucket["reset_time"])
			windows = append(windows, Window{ID: id, Kind: kind, RemainingPercent: remaining, ResetAt: reset})
		}
	}
	return windows
}

// Antigravity's bucketId is stable but not necessarily semantic (for example
// "b1"). Keep it as the identity when present, and carry the semantic window
// separately so defaults and policy targets do not depend on ID spelling.
func antigravityWindowID(groupID string, bucket object) string {
	if bucketID := slug(text(field(bucket, "bucketId", "bucket_id"))); bucketID != "" {
		return bucketID
	}
	if kind := antigravityWindowKind(bucket); kind != "" {
		return groupID + "-" + kind
	}
	label := slug(text(field(bucket, "displayName", "display_name")))
	if label == "" {
		label = "bucket"
	}
	return groupID + "-" + label
}

func antigravityWindowKind(bucket object) string {
	if window := strings.ToLower(text(bucket["window"])); window != "" {
		if kind := canonicalAntigravityWindow(window); kind != "" {
			return kind
		}
		return slug(window)
	}
	for _, value := range []string{
		strings.ToLower(text(field(bucket, "displayName", "display_name"))),
		strings.ToLower(text(field(bucket, "bucketId", "bucket_id"))),
	} {
		if kind := canonicalAntigravityWindow(value); kind != "" {
			return kind
		}
	}
	return ""
}

func canonicalAntigravityWindow(value string) string {
	compact := strings.NewReplacer(" ", "", "-", "", "_", "").Replace(value)
	switch {
	case strings.Contains(compact, "week"), compact == "7d", compact == "7day", compact == "7days", strings.Contains(compact, "sevenday"):
		return "weekly"
	case compact == "5h", compact == "5hr", compact == "5hrs", compact == "5hour", compact == "5hours", strings.Contains(compact, "fivehour"):
		return "five-hour"
	default:
		return ""
	}
}
