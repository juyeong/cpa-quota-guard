package quota

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	xaiWeeklyURL        = "https://cli-chat-proxy.grok.com/v1/billing?format=credits"
	xaiLegacyBillingURL = "https://cli-chat-proxy.grok.com/v1/billing"
	xaiVersion          = "1.0.70"
)

// ErrXAIAPIKey means CPA identifies this credential as a developer API key,
// which does not have a Grok subscription quota window.
var ErrXAIAPIKey = fmt.Errorf("xAI API key has no subscription quota: %w", ErrUnsupported)

// ErrXAINoWeeklyQuota means xAI billing returned no measured weekly percentage.
var ErrXAINoWeeklyQuota = fmt.Errorf("xAI billing did not report weekly usage: %w", ErrNoWindows)

func fetchXAI(ctx context.Context, c Caller, a Account, _ time.Time) ([]Window, error) {
	if strings.EqualFold(strings.TrimSpace(a.AccountType), "api_key") {
		return nil, ErrXAIAPIKey
	}

	// JWT tiers and inference routing flags don't tell us whether a Grok
	// subscription has weekly credits. Read credentials only for the subject
	// header; CPA resolves the bearer token. Never probe inference for quota.
	var userID string
	if !a.RuntimeOnly && strings.TrimSpace(a.Name) != "" {
		if credential, err := readAuth(ctx, c, a); err == nil {
			userID = xaiSubject(credential)
		} else if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	headers := func() map[string]string {
		h := map[string]string{
			"Authorization":         bearerToken,
			"x-xai-token-auth":      "xai-grok-cli",
			"x-grok-client-version": xaiVersion,
			"x-grok-client-mode":    "headless",
			"Accept":                "application/json",
			"User-Agent":            "grok-pager/" + xaiVersion + " grok-shell/" + xaiVersion + " (macos; aarch64)",
		}
		if userID != "" {
			h["x-userid"] = userID
		}
		return h
	}
	var creditsErr error
	var partial *Window
	for _, endpoint := range []string{xaiWeeklyURL, xaiLegacyBillingURL} {
		creditsEndpoint := endpoint == xaiWeeklyURL
		payload, err := call(ctx, c, a, http.MethodGet, endpoint, headers(), "")
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if !RetryDeadline(err).IsZero() {
				return nil, err
			}
			if creditsEndpoint {
				creditsErr = err
			}
			continue
		}
		window, ok := xaiWeeklyWindow(payload, creditsEndpoint)
		if !ok {
			continue
		}
		if !window.ResetAt.IsZero() {
			return []Window{window}, nil
		}
		if partial == nil {
			partial = &window
		}
	}
	if partial != nil {
		// Report the measured percentage without inventing a reset. A window
		// with no reset cannot schedule an exclusion.
		return []Window{*partial}, nil
	}
	if creditsErr != nil {
		// A legacy response without weekly usage can't tell us why the
		// credits lookup failed or whether the account has a weekly pool.
		return nil, creditsErr
	}
	return nil, ErrXAINoWeeklyQuota
}

func xaiWeeklyWindow(root object, creditsEndpoint bool) (Window, bool) {
	cfg := record(root["config"])
	rawPeriod := field(cfg, "currentPeriod", "current_period")
	period := record(rawPeriod)
	if rawPeriod != nil && period == nil {
		return Window{}, false
	}
	periodType := period["type"]
	kind := strings.ToLower(text(periodType))
	switch kind {
	case "weekly", "usage_period_type_weekly":
	case "":
		// The credits endpoint may omit the type. The plain billing
		// endpoint requires an explicit weekly period.
		if periodType != nil || !creditsEndpoint {
			return Window{}, false
		}
	default:
		return Window{}, false
	}
	remaining, ok := remainingFromUsed(field(cfg, "creditUsagePercent", "credit_usage_percent"))
	if !ok {
		return Window{}, false
	}
	reset := absoluteReset(period["end"])
	if reset.IsZero() && kind != "" {
		// Preserve the older response shape only when the period is explicitly
		// weekly and there is no monthly limit to explain the billing rollover.
		limit := field(cfg, "monthlyLimit", "monthly_limit")
		absent := limit == nil
		if amount := record(limit); amount != nil {
			limit = amount["val"]
		}
		if n, valid := number(limit); absent || (valid && n == 0) {
			reset = absoluteReset(cfg["billingPeriodEnd"], cfg["billing_period_end"])
		}
	}
	return Window{ID: "weekly", RemainingPercent: remaining, ResetAt: reset}, true
}

func xaiSubject(credential object) string {
	records := []object{credential}
	for _, key := range []string{"metadata", "attributes", "oauth"} {
		if node := record(credential[key]); node != nil {
			records = append(records, node)
		}
	}
	for _, node := range records {
		if subject := text(field(node, "sub", "subject", "user_id", "userId")); routeID.MatchString(subject) {
			return subject
		}
	}
	for _, node := range records {
		for _, key := range []string{"access_token", "accessToken", "id_token", "idToken"} {
			parts := strings.SplitN(text(node[key]), ".", 3)
			if len(parts) != 3 {
				continue
			}
			payload, err := base64.RawURLEncoding.DecodeString(parts[1])
			if err != nil {
				continue
			}
			// The unverified claim is only a header hint, not a quota or
			// authentication decision.
			claims, err := decodeObject(payload)
			if err != nil {
				continue
			}
			if subject := text(claims["sub"]); routeID.MatchString(subject) {
				return subject
			}
		}
	}
	return ""
}
