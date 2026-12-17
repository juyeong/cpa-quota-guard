package quota

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"time"
)

const (
	codexUsageURL  = "https://chatgpt.com/backend-api/wham/usage"
	claudeUsageURL = "https://api.anthropic.com/api/oauth/usage"
	bearerToken    = "Bearer $TOKEN$"
)

func fetchCodex(ctx context.Context, c Caller, a Account, now time.Time) ([]Window, error) {
	headers := map[string]string{
		"Authorization": bearerToken,
		"Content-Type":  "application/json",
		"User-Agent":    "codex-tui/0.149.1 (Mac OS 26.5.2; arm64) iTerm.app/3.6.11 (codex-tui; 0.149.1)",
	}
	id := strings.TrimSpace(a.ChatGPTAccountID)
	if id == "" && a.CodexIDToken != nil {
		id = strings.TrimSpace(a.CodexIDToken.ChatGPTAccountID)
	}
	if routeID.MatchString(id) {
		headers["Chatgpt-Account-Id"] = id
	}
	payload, err := call(ctx, c, a, http.MethodGet, codexUsageURL, headers, "")
	if err != nil {
		return nil, err
	}
	return codexWindows(payload, now), nil
}

func codexWindows(payload object, now time.Time) []Window {
	var windows []Window
	seen := make(map[string]bool)
	appendLimit := func(prefix string, info object) {
		if info == nil {
			return
		}
		keys := [2]string{"primary", "secondary"}
		values := [2]object{
			record(field(info, "primary_window", "primaryWindow")),
			record(field(info, "secondary_window", "secondaryWindow")),
		}
		ids := [2]string{}
		reserved := make(map[string]bool)
		for i, value := range values {
			seconds, _ := number(field(value, "limit_window_seconds", "limitWindowSeconds"))
			switch {
			case seconds == 5*60*60:
				ids[i] = "five-hour"
			case seconds == 7*24*60*60:
				ids[i] = "weekly"
			case seconds >= 28*24*60*60 && seconds <= 31*24*60*60:
				ids[i] = "monthly"
			}
			if ids[i] != "" {
				reserved[ids[i]] = true
			}
		}
		for i, value := range values {
			if value == nil {
				continue
			}
			id := ids[i]
			if id == "" {
				id = keys[i]
				// Legacy Codex payloads carry only positional windows.
				if _, ok := number(field(value, "limit_window_seconds", "limitWindowSeconds")); !ok {
					fallback := [2]string{"five-hour", "weekly"}[i]
					if !reserved[fallback] {
						id = fallback
					}
				}
			}
			id = uniqueID(seen, prefix+id)
			reset := firstReset(absoluteReset(value["reset_at"], value["resetAt"]), relativeReset(now, value["reset_after_seconds"], value["resetAfterSeconds"]))
			// The parent limit_reached/allowed flag cannot identify which
			// sibling window is exhausted. Do not infer percentages from it.
			windows = appendUsed(windows, id, field(value, "used_percent", "usedPercent"), reset)
		}
	}
	appendLimit("", record(field(payload, "rate_limit", "rateLimit")))
	appendLimit("code-review-", record(field(payload, "code_review_rate_limit", "codeReviewRateLimit")))
	additional := make(map[string]bool)
	for _, value := range array(field(payload, "additional_rate_limits", "additionalRateLimits")) {
		item := record(value)
		name := slug(text(field(item, "limit_name", "limitName")))
		if name == "" {
			name = slug(text(field(item, "metered_feature", "meteredFeature")))
		}
		if name == "" {
			name = "limit"
		}
		appendLimit("additional-"+uniqueID(additional, name)+"-", record(field(item, "rate_limit", "rateLimit")))
	}
	return windows
}

func fetchClaude(ctx context.Context, c Caller, a Account, _ time.Time) ([]Window, error) {
	payload, err := call(ctx, c, a, http.MethodGet, claudeUsageURL, map[string]string{
		"Authorization":  bearerToken,
		"Content-Type":   "application/json",
		"Accept":         "application/json",
		"User-Agent":     "claude-cli/2.1.280 (external, cli)",
		"anthropic-beta": "oauth-2025-04-20",
	}, "")
	if err != nil {
		return nil, err
	}
	return claudeWindows(payload), nil
}

func claudeWindows(payload object) []Window {
	var windows []Window
	for _, key := range []string{"five_hour", "seven_day", "seven_day_oauth_apps", "seven_day_opus", "seven_day_sonnet", "seven_day_cowork"} {
		value := record(payload[key])
		if key != "five_hour" && key != "seven_day" && claudeBalance(value) {
			continue // The balance pool is handled below.
		}
		windows = appendUsed(windows, strings.ReplaceAll(key, "_", "-"), value["utilization"], absoluteReset(value["resets_at"]))
	}

	// Prefer the active scoped Fable limit to the legacy iguana_necktie
	// alias. Some plans use that alias for a distinct cloud session pool.
	var fable object
	for _, entry := range array(payload["limits"]) {
		limit := record(entry)
		name := strings.ToLower(text(record(record(limit["scope"])["model"])["display_name"]))
		if !strings.EqualFold(text(limit["kind"]), "weekly_scoped") || (name != "fable" && name != "fable 5") {
			continue
		}
		if _, ok := remainingFromUsed(limit["percent"]); !ok {
			continue
		}
		if fable == nil || binaryTrue(limit["is_active"]) {
			fable = limit
		}
		if binaryTrue(limit["is_active"]) {
			break
		}
	}
	legacy := record(payload["iguana_necktie"])
	if fable != nil {
		windows = appendUsed(windows, "seven-day-fable", fable["percent"], absoluteReset(fable["resets_at"]))
	} else if !claudeBalance(legacy) {
		windows = appendUsed(windows, "seven-day-fable", legacy["utilization"], absoluteReset(legacy["resets_at"]))
	}

	// Cloud-session balances are separate capacity pools, not extra_usage
	// pay-as-you-go. The UI tracks their explicit reset instants even when it
	// renders their amounts rather than a plan meter.
	keys := make([]string, 0, len(payload))
	for key, raw := range payload {
		if key == "five_hour" || key == "seven_day" || key == "extra_usage" || !routeID.MatchString(key) || !claudeBalance(record(raw)) {
			continue
		}
		keys = append(keys, key)
	}
	sort.Strings(keys)
	seen := make(map[string]bool, len(windows))
	for _, window := range windows {
		seen[window.ID] = true
	}
	for _, key := range keys {
		balance := record(payload[key])
		id := key
		if key == "iguana_necktie" {
			id = "cloud-session-credits"
		}
		id = uniqueID(seen, id)
		reset := absoluteReset(balance["resets_at"])
		if _, ok := remainingFromUsed(balance["utilization"]); ok {
			windows = appendUsed(windows, id, balance["utilization"], reset)
			continue
		}
		limit, limitOK := number(balance["limit_dollars"])
		left, leftOK := number(balance["remaining_dollars"])
		if limitOK && leftOK && limit > 0 && left >= 0 && left <= limit {
			windows = append(windows, Window{ID: id, RemainingPercent: normalizePercent(100 * (left / limit)), ResetAt: reset})
		}
	}
	return windows
}

func claudeBalance(window object) bool {
	for _, key := range []string{"limit_dollars", "used_dollars", "remaining_dollars"} {
		if _, ok := number(window[key]); ok {
			return true
		}
	}
	return false
}
