package quota

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	kimiComUsageURL = "https://api.kimi.com/coding/v1/usages"
	kimiAIUsageURL  = "https://api.kimi.ai/coding/v1/usages"
)

func fetchKimi(ctx context.Context, c Caller, a Account, now time.Time) ([]Window, error) {
	endpoint, err := kimiEndpoint(ctx, c, a)
	if err != nil {
		return nil, err
	}
	payload, err := call(ctx, c, a, http.MethodGet, endpoint, map[string]string{"Authorization": bearerToken}, "")
	if err != nil {
		return nil, err
	}
	return kimiWindows(payload, now), nil
}

func kimiDomain(value string) string {
	v := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(value)), "_", "-")
	switch {
	case v == "ai", v == "kimi-ai", v == "kimi.ai", strings.HasSuffix(v, ".kimi.ai"):
		return kimiAIUsageURL
	case v == "com", v == "kimi", v == "kimi.com", strings.HasSuffix(v, ".kimi.com"):
		return kimiComUsageURL
	default:
		return ""
	}
}

func kimiEndpoint(ctx context.Context, c Caller, a Account) (string, error) {
	// The credential's explicit domain can override its type/provider. The
	// management list does not expose domain/base_url in v8.1.24.
	if !a.RuntimeOnly && strings.TrimSpace(a.Name) != "" {
		credential, err := readAuth(ctx, c, a)
		if err != nil {
			return "", err
		}
		if domain := text(credential["domain"]); domain != "" {
			if kimiDomain(domain) == kimiAIUsageURL {
				return kimiAIUsageURL, nil
			}
			return kimiComUsageURL, nil
		}
		baseURL, hasBaseURL := credential["base_url"]
		if !hasBaseURL {
			baseURL = credential["base-url"]
		}
		if base, err := url.Parse(text(baseURL)); err == nil && base.IsAbs() {
			host := strings.ToLower(base.Hostname())
			if host == "kimi.ai" || strings.HasSuffix(host, ".kimi.ai") {
				return kimiAIUsageURL, nil
			}
			if host == "kimi.com" || strings.HasSuffix(host, ".kimi.com") {
				return kimiComUsageURL, nil
			}
		}
		if endpoint := kimiDomain(text(credential["type"])); endpoint != "" {
			return endpoint, nil
		}
	}
	if endpoint := kimiDomain(a.Provider); endpoint != "" {
		return endpoint, nil
	}
	return kimiComUsageURL, nil
}

func kimiWindows(payload object, now time.Time) []Window {
	var windows []Window
	reset := func(value object) time.Time {
		return firstReset(
			absoluteReset(value["reset_at"], value["resetAt"], value["reset_time"], value["resetTime"]),
			relativeReset(now, value["reset_in"], value["resetIn"], value["ttl"]),
		)
	}
	appendCount := func(id string, value object, resetAt time.Time) {
		limit, ok := number(value["limit"])
		if !ok || limit <= 0 {
			return
		}
		if used, ok := number(value["used"]); ok && used >= 0 {
			remaining := normalizePercent(100 * (math.Max(limit-used, 0) / limit))
			windows = append(windows, Window{ID: id, RemainingPercent: remaining, ResetAt: resetAt})
			return
		}
		if left, ok := number(value["remaining"]); ok && left >= 0 && left <= limit {
			windows = append(windows, Window{ID: id, RemainingPercent: normalizePercent((left / limit) * 100), ResetAt: resetAt})
		}
	}
	for i, value := range array(payload["limits"]) {
		item := record(value)
		detail := record(item["detail"])
		if detail == nil {
			detail = item
		}
		appendCount("limit-"+strconv.Itoa(i), detail, firstReset(reset(detail), reset(item), reset(record(item["window"]))))
	}
	usage := record(payload["usage"])
	appendCount("summary", usage, reset(usage))
	monthly := record(record(payload["usages"])["limit_month_total"])
	if used, ok := number(monthly["used_ratio"]); ok && used >= 0 {
		// Convert to used percent before subtracting so an ordinary decimal
		// like 0.8 is not rounded below the 20% guard threshold.
		remaining := normalizePercent(100 - math.Min(used, 1)*100)
		windows = append(windows, Window{ID: "monthly", RemainingPercent: remaining, ResetAt: reset(monthly)})
	}
	return windows
}
