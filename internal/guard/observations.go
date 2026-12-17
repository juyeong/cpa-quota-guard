package guard

import (
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

const (
	sourcePoll     = "poll"
	sourceResponse = "response_headers"
)

// For Claude and Codex, response headers are partial snapshots. Compare
// observations by window so a late poll cannot overwrite a newer header,
// while an unreported window can still be filled by the poll.
func mergeWindows(previous []WindowStatus, result quotaResult, now, releasedAt time.Time) ([]WindowStatus, bool) {
	merge := quota.SupportsResponseHeaders(result.account.Provider)
	windows := make([]WindowStatus, 0, len(result.windows))
	positions := make(map[string]int, len(result.windows))
	if merge {
		for _, w := range previous {
			if !w.ObservedAt.After(releasedAt) || now.Sub(w.ObservedAt) >= quota.PassiveMaxAge || (!w.ResetAt.IsZero() && !w.ResetAt.After(now)) {
				continue
			}
			positions[w.ID] = len(windows)
			windows = append(windows, w)
		}
	}
	source := sourcePoll
	if result.passive {
		source = sourceResponse
	}
	measured := false
	for _, w := range result.windows {
		if !validPercent(w.RemainingPercent) || (result.passive && !w.ResetAt.After(now)) {
			continue
		}
		observed := WindowStatus{ID: w.ID, Kind: w.Kind, RemainingPercent: w.RemainingPercent, ResetAt: w.ResetAt.UTC(), Source: source, ObservedAt: result.checked}
		if i, exists := positions[w.ID]; exists {
			if !replaces(windows[i], observed) {
				continue
			}
			windows[i] = observed
		} else {
			positions[w.ID] = len(windows)
			windows = append(windows, observed)
		}
		measured = true
	}
	return windows, measured
}

func replaces(previous, next WindowStatus) bool {
	if !previous.ObservedAt.Equal(next.ObservedAt) {
		return next.ObservedAt.After(previous.ObservedAt)
	}
	if previous.Source != next.Source {
		return next.Source == sourceResponse
	}
	return next.Source == sourcePoll || next.RemainingPercent < previous.RemainingPercent ||
		(next.RemainingPercent == previous.RemainingPercent && next.ResetAt.After(previous.ResetAt))
}

func latest(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}
