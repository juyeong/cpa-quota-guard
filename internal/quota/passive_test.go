package quota

import (
	"net/http"
	"strconv"
	"testing"
	"time"
)

func TestSupportsResponseHeaders(t *testing.T) {
	for _, provider := range []string{" CLAUDE ", "Codex"} {
		if !SupportsResponseHeaders(provider) {
			t.Errorf("missing header adapter for %q", provider)
		}
	}
	for _, provider := range []string{"", "anthropic", "openai", "copilot"} {
		if SupportsResponseHeaders(provider) {
			t.Errorf("unexpected header adapter for %q", provider)
		}
	}
}

func TestFromResponseHeadersClaude(t *testing.T) {
	at := time.Unix(1_800_000_000, 0).UTC()
	reset5h := at.Add(3 * time.Hour)
	reset7d := at.Add(48 * time.Hour)
	headers := http.Header{
		"date": {at.Format(http.TimeFormat)},
		"anthropic-ratelimit-unified-5h-utilization":    {" 0.8\t"},
		"Anthropic-Ratelimit-Unified-5h-Reset":          {passiveEpoch(reset5h)},
		"Anthropic-Ratelimit-Unified-7d-Utilization":    {"1.02"},
		"anthropic-ratelimit-unified-7d-reset":          {passiveEpoch(reset7d)},
		"anthropic-ratelimit-unified-5h-status":         {"rejected"},
		"anthropic-ratelimit-unified-7d_oi-utilization": {"0.99"},
	}
	// Fresh response headers can be received after a slow request, and their
	// delivery via usage.handle can lag behind the upstream timestamp.
	got, observedAt := FromResponseHeaders(" CLAUDE ", headers, at.Add(-time.Hour), at.Add(4*time.Minute))
	checkWindows(t, got, []Window{{ID: "five-hour", RemainingPercent: 20, ResetAt: reset5h}, {ID: "seven-day", RemainingPercent: 0, ResetAt: reset7d}})
	if !observedAt.Equal(at) || got[0].RemainingPercent != 20 {
		t.Fatalf("want upstream observation at %s and exactly 20%% left; got %s, %+v", at, observedAt, got)
	}

	// A malformed short window does not invalidate an independent weekly sample.
	headers["Anthropic-Ratelimit-Unified-5h-Utilization"] = []string{"1"}
	got, _ = FromResponseHeaders("claude", headers, at, at)
	checkWindows(t, got, []Window{{ID: "seven-day", RemainingPercent: 0, ResetAt: reset7d}})
}

func TestFromResponseHeadersCodex(t *testing.T) {
	at := time.Unix(1_800_000_000, 0).UTC()
	reset5h := at.Add(time.Hour)
	reset7d := at.Add(6 * 24 * time.Hour)
	headers := http.Header{
		"Date":                                  {at.Format(http.TimeFormat)},
		"x-codex-primary-window-minutes":        {"10080"},
		"x-codex-primary-used-percent":          {"80.0"},
		"x-codex-primary-reset-after-seconds":   {strconv.FormatInt(int64(reset7d.Sub(at)/time.Second), 10)},
		"X-Codex-Secondary-Window-Minutes":      {"300"},
		"X-Codex-Secondary-Used-Percent":        {"55.5"},
		"X-Codex-Secondary-Reset-At":            {passiveEpoch(reset5h)},
		"X-Codex-Secondary-Reset-After-Seconds": {"1200"},
	}
	got, observedAt := FromResponseHeaders("Codex", headers, at.Add(-30*time.Second), at.Add(2*time.Minute))
	checkWindows(t, got, []Window{{ID: "five-hour", RemainingPercent: 44.5, ResetAt: reset5h}, {ID: "weekly", RemainingPercent: 20, ResetAt: reset7d}})
	if !observedAt.Equal(at) || got[1].RemainingPercent != 20 {
		t.Fatalf("want upstream observation at %s and exactly 20%% left; got %s, %+v", at, observedAt, got)
	}

	// A request started within the response Date's second is a better lower
	// bound for ordering, while the reset stays anchored to the upstream Date.
	requestedAt := at.Add(100 * time.Millisecond)
	got, observedAt = FromResponseHeaders("codex", headers, requestedAt, at.Add(PassiveMaxAge))
	checkWindows(t, got, []Window{{ID: "five-hour", RemainingPercent: 44.5, ResetAt: reset5h}, {ID: "weekly", RemainingPercent: 20, ResetAt: reset7d}})
	if !observedAt.Equal(requestedAt) {
		t.Fatalf("observed at %s, want %s", observedAt, requestedAt)
	}

	// Requests without a Date safely use the local request timestamp, including
	// its subsecond precision; callback delivery never shifts the reset.
	requestedAt = at.Add(-1234 * time.Millisecond)
	headers.Del("Date")
	got, observedAt = FromResponseHeaders("codex", headers, requestedAt, at.Add(2*time.Minute))
	checkWindows(t, got, []Window{{ID: "five-hour", RemainingPercent: 44.5, ResetAt: reset5h}, {ID: "weekly", RemainingPercent: 20, ResetAt: reset7d.Add(-1234 * time.Millisecond)}})
	if !observedAt.Equal(requestedAt) {
		t.Fatalf("observed at %s, want %s", observedAt, requestedAt)
	}
}

func TestFromResponseHeadersRejectsUnusableDate(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	freshDate := now.Format(http.TimeFormat)
	for _, tc := range []struct {
		name        string
		requestedAt time.Time
		date        []string
	}{
		{"missing all times", time.Time{}, nil},
		{"stale request", now.Add(-PassiveMaxAge), nil},
		{"future request", now.Add(time.Nanosecond), nil},
		{"stale response", now, []string{now.Add(-PassiveMaxAge).Format(http.TimeFormat)}},
		{"future response", now, []string{now.Add(time.Second).Format(http.TimeFormat)}},
		{"malformed response Date", now, []string{"yesterday"}},
		{"duplicate Date", now, []string{freshDate, freshDate}},
		{"combined Date", now, []string{freshDate + ", " + freshDate}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			headers := http.Header{
				"anthropic-ratelimit-unified-5h-utilization": {"0.95"},
				"anthropic-ratelimit-unified-5h-reset":       {passiveEpoch(now.Add(time.Hour))},
			}
			if tc.date != nil {
				headers["dAtE"] = tc.date
			}
			assertNoPassiveWindows(t, "claude", headers, tc.requestedAt, now)
		})
	}
}

func TestFromResponseHeadersRejectsInvalidUsage(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	for _, used := range []string{"", "50%", "NaN", "-Inf", "-0.12", "-1e-400", "1e400", "0x1p1", "0.91, 0.92", "0.9\n"} {
		t.Run(used, func(t *testing.T) {
			claude := http.Header{
				"anthropic-ratelimit-unified-5h-utilization": {used},
				"anthropic-ratelimit-unified-5h-reset":       {passiveEpoch(now.Add(time.Hour))},
			}
			assertNoPassiveWindows(t, "claude", claude, now, now)
			codex := http.Header{
				"x-codex-primary-window-minutes": {"300"},
				"x-codex-primary-used-percent":   {used},
				"x-codex-primary-reset-at":       {passiveEpoch(now.Add(time.Hour))},
			}
			assertNoPassiveWindows(t, "codex", codex, now, now)
		})
	}
}

func TestClaudePassiveDecimalThresholdEquality(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	headers := http.Header{
		"Anthropic-Ratelimit-Unified-5h-Utilization": {"5.5e-1"},
		"Anthropic-Ratelimit-Unified-5h-Reset":       {strconv.FormatInt(now.Add(time.Hour).Unix(), 10)},
	}
	windows, _ := FromResponseHeaders("claude", headers, now, now)
	if len(windows) != 1 || windows[0].RemainingPercent != 45 {
		t.Fatalf("55%% used must be exactly 45%% remaining: %+v", windows)
	}
}

func TestFromResponseHeadersRequiresMeasuredWindowAndUsableReset(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	epoch := passiveEpoch(now.Add(time.Hour))
	t.Run("Claude status alone is not exhaustion", func(t *testing.T) {
		headers := http.Header{
			"anthropic-ratelimit-unified-status":    {"rejected"},
			"anthropic-ratelimit-unified-5h-status": {"rejected"},
			"anthropic-ratelimit-unified-5h-reset":  {epoch},
			"retry-after":                           {"30"},
		}
		assertNoPassiveWindows(t, "claude", headers, now, now)
	})
	t.Run("invalid or missing absolute reset", func(t *testing.T) {
		for _, reset := range []string{"", "invalid", "0", "-1", passiveEpoch(now), passiveEpoch(now.Add(-time.Second)), epoch + "000", epoch + ", " + epoch, passiveEpoch(now.Add(6 * time.Hour))} {
			headers := http.Header{
				"anthropic-ratelimit-unified-5h-utilization": {"1"},
				"anthropic-ratelimit-unified-5h-reset":       {reset},
			}
			assertNoPassiveWindows(t, "claude", headers, now, now)
		}
		assertNoPassiveWindows(t, "claude", http.Header{"anthropic-ratelimit-unified-5h-utilization": {"1"}}, now, now)
	})
	t.Run("invalid or expired relative reset", func(t *testing.T) {
		for _, reset := range []string{"", "invalid", "-1", "0", "60", "18001", "4294967296", "100, 110"} {
			headers := http.Header{
				"x-codex-primary-window-minutes":      {"300"},
				"x-codex-primary-used-percent":        {"100"},
				"x-codex-primary-reset-after-seconds": {reset},
			}
			assertNoPassiveWindows(t, "codex", headers, now.Add(-time.Minute), now)
		}
	})
	t.Run("ambiguous absolute reset is not absent", func(t *testing.T) {
		headers := http.Header{
			"x-codex-primary-window-minutes":      {"300"},
			"x-codex-primary-used-percent":        {"100"},
			"x-codex-primary-reset-at":            {epoch, passiveEpoch(now.Add(3 * time.Hour))},
			"x-codex-primary-reset-after-seconds": {"3600"},
		}
		assertNoPassiveWindows(t, "codex", headers, now, now)
	})
	t.Run("no positional or provider inference", func(t *testing.T) {
		headers := http.Header{
			"x-codex-primary-used-percent": {"100"},
			"x-codex-primary-reset-at":     {epoch},
		}
		assertNoPassiveWindows(t, "codex", headers, now, now)
		headers["x-codex-primary-window-minutes"] = []string{"300", "10080"}
		assertNoPassiveWindows(t, "codex", headers, now, now)
		headers["x-codex-primary-window-minutes"] = []string{"300"}
		assertNoPassiveWindows(t, "unknown", headers, now, now)
	})
}

func TestFromResponseHeadersCodexDuplicateWindows(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	reset := now.Add(2 * time.Hour)
	headers := http.Header{
		"x-codex-primary-window-minutes":   {"300"},
		"x-codex-primary-used-percent":     {"100"},
		"x-codex-primary-reset-at":         {passiveEpoch(reset)},
		"x-codex-secondary-window-minutes": {"300"},
		"x-codex-secondary-reset-at":       {passiveEpoch(reset)},
	}
	want := []Window{{ID: "five-hour", RemainingPercent: 0, ResetAt: reset}}
	got, _ := FromResponseHeaders("codex", headers, now, now)
	checkWindows(t, got, want) // The other slot is incomplete.
	headers["x-codex-secondary-used-percent"] = []string{"100"}
	got, _ = FromResponseHeaders("codex", headers, now, now)
	checkWindows(t, got, want) // Identical measurements can be collapsed.
	headers["x-codex-secondary-used-percent"] = []string{"20"}
	assertNoPassiveWindows(t, "codex", headers, now, now)
	headers["x-codex-secondary-used-percent"] = []string{"100"}
	headers["x-codex-secondary-reset-at"] = []string{passiveEpoch(reset.Add(time.Minute))}
	assertNoPassiveWindows(t, "codex", headers, now, now)
}

func passiveEpoch(at time.Time) string { return strconv.FormatInt(at.Unix(), 10) }

func assertNoPassiveWindows(t *testing.T, provider string, headers http.Header, requestedAt, now time.Time) {
	t.Helper()
	got, at := FromResponseHeaders(provider, headers, requestedAt, now)
	if len(got) != 0 || !at.IsZero() {
		t.Fatalf("unexpected passive observation: windows %+v at %s", got, at)
	}
}
