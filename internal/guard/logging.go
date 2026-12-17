package guard

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

// LogFunc receives sanitized events. The host decides which levels to write.
type LogFunc func(level, event, message string, fields map[string]string)

func (e *Engine) log(level, event, message string, fields map[string]string) {
	if e.logger != nil {
		e.logger(level, event, message, fields)
	}
}

func accountLogFields(a quota.Account) map[string]string {
	provider := strings.ToLower(strings.TrimSpace(a.Provider))
	switch provider {
	case "codex", "claude", "antigravity", "kimi", "kimi-ai", "kimi.ai", "kimi.com", "devin", "copilot", "meta", "google-ultra", "google_ultra", "xai", "x-ai", "x_ai", "grok":
	default:
		provider = "other"
	}
	return map[string]string{"auth": a.ID, "provider": provider}
}

// Dynamic window IDs can contain strings derived from upstream names. Keep
// known labels readable and use stable fingerprints for everything else.
func windowLogID(id string) string {
	switch id {
	case "five-hour", "five_hour", "weekly", "seven-day", "monthly", "daily", "primary", "secondary", "summary", "window", "premium-interactions",
		"seven-day-oauth-apps", "seven-day-opus", "seven-day-sonnet", "seven-day-cowork", "seven-day-fable", "cloud-session-credits":
		return id
	default:
		sum := sha256.Sum256([]byte(id))
		return "window-" + hex.EncodeToString(sum[:6])
	}
}

func (e *Engine) trackRelease(p protection) {
	key := candidateKey(p.Provider, p.ID)
	if p.ReleaseAt.After(e.pendingReleases[key].ReleaseAt) {
		e.pendingReleases[key] = p
	}
}

func (e *Engine) logProtection(event, message string, p protection, includeWindows bool, pollID string) {
	if e.logger == nil {
		return
	}
	fields := accountLogFields(p.account())
	if pollID != "" {
		fields["poll_id"] = pollID
	}
	fields["release_at"] = p.ReleaseAt.UTC().Format(time.RFC3339Nano)
	addReleaseLogFields(fields, p.Windows, p.Reasons)
	if includeWindows {
		fields["threshold_percent"] = fmt.Sprint(e.cfg.ThresholdPercent) // Global fallback.
		addThresholdLogFields(fields, p.Windows, p.Reasons)
		var windows []string
		for _, w := range p.Windows {
			if slices.Contains(p.Reasons, w.ID) {
				windows = append(windows, fmt.Sprintf("%s:%g%%:%s", windowLogID(w.ID), w.RemainingPercent, w.Source))
			}
			if len(windows) == 8 {
				break
			}
		}
		if len(windows) > 0 {
			fields["windows"] = strings.Join(windows, ",")
		}
	}
	e.log("info", event, message, fields)
}

func addThresholdLogFields(fields map[string]string, windows []WindowStatus, reasons []string) {
	var applied []string
	for _, w := range windows {
		if w.ThresholdPercent == 0 || (reasons != nil && !slices.Contains(reasons, w.ID)) {
			continue
		}
		applied = append(applied, fmt.Sprintf("%s:%d%%:%s", windowLogID(w.ID), w.ThresholdPercent, w.ThresholdSource))
		if len(applied) == 8 {
			break
		}
	}
	if len(applied) != 0 {
		fields["window_thresholds"] = strings.Join(applied, ",")
	}
}

// Report provider resets and effective release separately, including historic
// rows where the reset exists but no window-level release was recorded.
func addReleaseLogFields(fields map[string]string, windows []WindowStatus, reasons []string) {
	var resets, releases []string
	for _, w := range windows {
		if (reasons != nil && !slices.Contains(reasons, w.ID)) || w.ResetAt.IsZero() {
			continue
		}
		id := windowLogID(w.ID) + ":"
		resets = append(resets, id+w.ResetAt.UTC().Format(time.RFC3339Nano))
		if w.ReleaseBeforeResetMinutes != nil && !w.ReleaseAt.IsZero() {
			releases = append(releases, fmt.Sprintf("%s%s(-%dm)", id, w.ReleaseAt.UTC().Format(time.RFC3339Nano), *w.ReleaseBeforeResetMinutes))
		}
		if len(resets) == 8 {
			break
		}
	}
	if len(resets) != 0 {
		fields["window_resets"] = strings.Join(resets, ",")
	}
	if len(releases) != 0 {
		fields["window_releases"] = strings.Join(releases, ",")
	}
}

func failureLogFields(err error) map[string]string {
	var status quota.UpstreamHTTPError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return map[string]string{"reason": "timeout"}
	case errors.Is(err, context.Canceled):
		return map[string]string{"reason": "canceled"}
	case errors.As(err, &status) && status.StatusCode >= 100 && status.StatusCode <= 599:
		return map[string]string{"reason": "upstream_http", "http_status": fmt.Sprint(status.StatusCode)}
	case errors.Is(err, quota.ErrCredentialUnreadable):
		return map[string]string{"reason": "credential_unreadable"}
	case errors.Is(err, quota.ErrMissingToken):
		return map[string]string{"reason": "missing_token"}
	case errors.Is(err, quota.ErrInvalidResponse):
		return map[string]string{"reason": "invalid_response"}
	case errors.Is(err, quota.ErrHostCallback):
		return map[string]string{"reason": "host_callback_failed"}
	case errors.Is(err, quota.ErrXAIAPIKey):
		return map[string]string{"reason": "xai_api_key"}
	case errors.Is(err, quota.ErrXAINoWeeklyQuota):
		return map[string]string{"reason": "xai_no_weekly_quota"}
	case errors.Is(err, quota.ErrUnsupported):
		return map[string]string{"reason": "unsupported_source"}
	case errors.Is(err, quota.ErrNoWindows):
		return map[string]string{"reason": "no_measured_windows"}
	default:
		return map[string]string{"reason": "lookup_failed"}
	}
}

func (e *Engine) logLookupFailure(key string, a quota.Account, result quotaResult) {
	if e.logger == nil || errors.Is(result.failure, context.Canceled) {
		return
	}
	fields := failureLogFields(result.failure)
	signature := fields["reason"] + ":" + fields["http_status"]
	if e.lookupFailures[key] == signature {
		return
	}
	e.lookupFailures[key] = signature
	for k, v := range accountLogFields(a) {
		fields[k] = v
	}
	if result.pollID != "" {
		fields["poll_id"] = result.pollID
	}
	e.log("warn", "quota_lookup_failed", "Quota lookup failed. This check did not change any exclusions.", fields)
}

// Limit decision diagnostics per account and reason, including those triggered
// by usage events. Stale entries are pruned during inventory refresh.
func (e *Engine) decisionLog(a quota.Account, source, reason, window string) {
	if e.logger == nil {
		return
	}
	key := accountKey(a) + "\x00" + reason
	now := e.now()
	until, seen := e.decisionLogs[key]
	if now.Before(until) || (!seen && len(e.decisionLogs) >= 4096) {
		return
	}
	e.decisionLogs[key] = now.Add(e.cfg.PollInterval)
	fields := accountLogFields(a)
	fields["source"], fields["reason"] = source, reason
	if window != "" {
		fields["window"] = windowLogID(window)
	}
	e.log("debug", "observation_skipped", "Quota observation did not change any exclusions.", fields)
}
