package guard

import (
	"math"
	"slices"
	"strings"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

// Evaluation describes quota eligibility, not CPA's full routing decision.
type Evaluation struct {
	Account           AccountStatus  `json:"account"`
	Windows           []WindowStatus `json:"windows"`
	WouldExcludeUntil time.Time      `json:"would_exclude_until,omitzero"`
}

// StablePolicyWindow is intentionally conservative: positional and dynamically
// generated IDs are useful for display but are not persistent rule targets.
func StablePolicyWindow(provider, window string, kind ...string) bool {
	var ids []string
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "codex":
		ids = []string{"five-hour", "weekly", "monthly", "code-review-five-hour", "code-review-weekly", "code-review-monthly"}
	case "claude":
		ids = []string{"five-hour", "seven-day", "seven-day-oauth-apps", "seven-day-opus", "seven-day-sonnet", "seven-day-cowork", "seven-day-fable"}
	case "kimi", "kimi-ai", "kimi.ai", "kimi.com":
		ids = []string{"summary", "monthly"}
	case "devin":
		ids = []string{"daily", "weekly"}
	case "meta":
		ids = []string{"window", "weekly"}
	case "copilot":
		ids = []string{"premium-interactions"}
	case "xai", "x-ai", "x_ai", "grok":
		ids = []string{"weekly"}
	case "antigravity":
		// Antigravity bucket IDs can be opaque. The adapter carries the
		// semantic window separately, so policy targets do not depend on the
		// bucket ID spelling.
		if len(kind) > 0 && strings.TrimSpace(kind[0]) != "" {
			switch strings.ReplaceAll(strings.ToLower(strings.TrimSpace(kind[0])), "_", "-") {
			case "five-hour", "5h", "weekly", "seven-day", "7d":
				return true
			default:
				return false
			}
		}
		id := trimNumericSuffix(strings.ReplaceAll(strings.ToLower(strings.TrimSpace(window)), "_", "-"))
		if slices.Contains([]string{"five-hour", "5h", "weekly", "seven-day", "7d"}, id) {
			return true
		}
		for _, suffix := range []string{"-five-hour", "-5h", "-weekly", "-seven-day", "-7d"} {
			if strings.HasSuffix(id, suffix) {
				return true
			}
		}
		return false
	}
	return slices.Contains(ids, window)
}

const percentEqualityEpsilon = 1e-9

func samePercent(a, b float64) bool {
	return math.Abs(a-b) <= percentEqualityEpsilon
}

func decideWindow(w WindowStatus, now time.Time) string {
	threshold := float64(w.ThresholdPercent)
	switch {
	case !validPercent(w.RemainingPercent):
		return "no_new_measurement"
	case w.RemainingPercent > threshold && !samePercent(w.RemainingPercent, threshold):
		return "above_threshold"
	case samePercent(w.RemainingPercent, threshold):
		return "at_threshold"
	case w.ResetAt.IsZero():
		return "missing_future_reset"
	case !w.ResetAt.After(now):
		return "reset_elapsed"
	case !w.ReleaseAt.After(now):
		return "early_release_window"
	default:
		return "below_threshold"
	}
}

// evaluateWindows chooses the latest effective release among qualifying windows.
// A window without a usable reset never vetoes another window. Already-recorded
// reasons do not extend an exclusion again, and a window released for its current
// provider reset cannot start another exclusion until that reset changes.
func evaluateWindows(windows []WindowStatus, policy Policy, provider, account string, fallback int, now time.Time, recorded []string, released []releasedWindow, resetTolerance time.Duration) (time.Time, []string, string) {
	var at time.Time
	var reasons []string
	var missingReset, elapsedReset, earlyRelease, atThreshold, above, measured bool
	for i := range windows {
		w := &windows[i]
		if w.ObservedAt.Before(policy.ActivatedAt) {
			// Keep older readings visible without re-evaluating them under a
			// newly saved policy when an unrelated measurement arrives.
			continue
		}
		measured = true
		resolveWindow(policy, provider, account, w, fallback)
		w.Decision = decideWindow(*w, now)
		switch w.Decision {
		case "below_threshold":
			if !slices.Contains(recorded, w.ID) && !releasedForReset(released, w.ID, w.ResetAt, resetTolerance) {
				at = latest(at, w.ReleaseAt)
				if !slices.Contains(reasons, w.ID) {
					reasons = append(reasons, w.ID)
				}
			}
		case "missing_future_reset":
			missingReset = true
		case "reset_elapsed":
			elapsedReset = true
		case "early_release_window":
			earlyRelease = true
		case "at_threshold":
			atThreshold = true
		case "above_threshold":
			above = true
		}
	}
	switch {
	case !at.IsZero():
		return at, reasons, "below_threshold"
	case earlyRelease:
		return at, nil, "early_release_window"
	case missingReset:
		return at, nil, "missing_future_reset"
	case elapsedReset:
		return at, nil, "reset_elapsed"
	case atThreshold:
		return at, nil, "at_threshold"
	case above:
		return at, nil, "above_threshold"
	case len(windows) != 0 && !measured:
		return at, nil, "no_new_measurement"
	default:
		return at, nil, "no_measured_windows"
	}
}

// EvaluateCached evaluates only the provided snapshot. Even a due result does
// not start a poll, write state, or change existing exclusions.
func EvaluateCached(s Snapshot, account AccountStatus, policy Policy, now time.Time) Evaluation {
	result := Evaluation{Account: account, Windows: make([]WindowStatus, 0, len(account.Windows))}
	released := s.released[candidateKey(account.Provider, account.ID)]
	for _, w := range account.Windows {
		resolveWindow(policy, account.Provider, account.ID, &w, s.ThresholdPercent)
		decision := decideWindow(w, now)
		switch {
		case account.Disabled:
			decision = "disabled_in_cpa"
		case !s.Enabled:
			decision = "guard_disabled"
		case !account.Discovered:
			decision = "account_unavailable"
		case w.ObservedAt.IsZero(), w.ObservedAt.After(now),
			w.Source == sourceResponse && now.Sub(w.ObservedAt) >= quota.PassiveMaxAge:
			decision = "stale_observation"
		case !policy.ActivatedAt.IsZero() && w.ObservedAt.Before(policy.ActivatedAt):
			decision = "before_policy_change"
		}
		if decision == "below_threshold" && releasedForReset(released, w.ID, w.ResetAt, s.resetMatchTolerance) {
			decision = "already_released"
		}
		if decision == "below_threshold" && w.ReleaseAt.After(result.WouldExcludeUntil) {
			result.WouldExcludeUntil = w.ReleaseAt
		}
		w.Decision = decision
		result.Windows = append(result.Windows, w)
	}
	return result
}

func releasedForReset(released []releasedWindow, windowID string, reset time.Time, tolerance time.Duration) bool {
	if tolerance <= 0 {
		tolerance = minResetMatchTolerance
	}
	for _, window := range released {
		if window.WindowID != windowID {
			continue
		}
		delta := window.ResetAt.Sub(reset)
		if delta < 0 {
			delta = -delta
		}
		if delta <= tolerance {
			return true
		}
	}
	return false
}
