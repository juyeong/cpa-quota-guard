package quota

import (
	"context"
	"errors"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"
)

const (
	metaQuotaURL    = "https://api.meta.ai/muse-code/key"
	copilotQuotaURL = "https://api.github.com/copilot_internal/user"
)

func fetchMeta(ctx context.Context, c Caller, a Account, _ time.Time) ([]Window, error) {
	credential, err := readAuth(ctx, c, a)
	if err != nil {
		return nil, err
	}
	// CPA's $TOKEN$ resolves the inference LLM key for Meta, not the DCA
	// credential required by this endpoint. Never use an inference key here.
	token := text(credential["dca_token"])
	payloadToken, hasPrefix := strings.CutPrefix(token, "dca:")
	if !hasPrefix || payloadToken == "" || !validHeaderValue(token) || strings.ContainsFunc(token, unicode.IsSpace) || strings.Contains(token, "$TOKEN$") {
		return nil, errors.New("Meta quota requires a DCA credential")
	}
	payload, err := call(ctx, c, a, http.MethodPost, metaQuotaURL, map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
		"Content-Type":  "application/json",
		"x-api-version": "1.0.0",
	}, "{}")
	if err != nil {
		return nil, err
	}
	usage := record(payload["subs_usage"])
	var windows []Window
	for _, id := range []string{"window", "weekly"} {
		window := record(usage[id])
		windows = appendUsed(windows, id, window["used_percent"], unixTime(window["resets_at"]))
	}
	return windows, nil
}

var githubOAuthToken = regexp.MustCompile(`^[A-Za-z0-9._~-]+$`)

func fetchCopilot(ctx context.Context, c Caller, a Account, _ time.Time) ([]Window, error) {
	credential, err := readAuth(ctx, c, a)
	if err != nil {
		return nil, err
	}
	// The GitHub OAuth token is persisted as refresh_token; CPA's access
	// token is for inference only. Make sure this is a Copilot file.
	token, _ := credential["refresh_token"].(string)
	if text(credential["type"]) != "copilot" || !githubOAuthToken.MatchString(token) {
		return nil, errors.New("Copilot quota requires a GitHub OAuth credential")
	}
	payload, err := call(ctx, c, a, http.MethodGet, copilotQuotaURL, map[string]string{
		"Authorization": "Bearer " + token,
		"Accept":        "application/json",
		"User-Agent":    "copilot/1.0.114",
	}, "")
	if err != nil {
		return nil, err
	}
	premium := record(record(payload["quota_snapshots"])["premium_interactions"])
	if binaryTrue(premium["unlimited"]) {
		return nil, nil
	}
	remaining, ok := number(premium["percent_remaining"])
	if !ok || remaining < 0 || remaining > 100 {
		return nil, nil
	}
	// Do not confuse an absent premium entitlement with a depleted quota.
	if granted, ok := number(premium["entitlement"]); ok && granted <= 0 {
		return nil, nil
	}
	reset := absoluteReset(premium["quota_reset_at"], premium["reset_date"], payload["quota_reset_date_utc"], payload["quota_reset_date"])
	if reset.IsZero() {
		// A date-only value in the explicitly UTC field has a known zone.
		// Plain quota_reset_date may be local and is not an exact instant.
		if day, err := time.Parse(time.DateOnly, text(payload["quota_reset_date_utc"])); err == nil {
			reset = day.UTC()
		}
	}
	return []Window{{ID: "premium-interactions", RemainingPercent: remaining, ResetAt: reset}}, nil
}
