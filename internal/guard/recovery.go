package guard

import (
	"context"
	"slices"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

func hasTriggerThreshold(record protection, id string) bool {
	return slices.ContainsFunc(record.Windows, func(w WindowStatus) bool {
		return w.ID == id && w.ThresholdPercent >= MinThresholdPercent
	})
}

// Every triggering window must be healthy in this observation, not merely
// present in the merged cache. A manual reset need not change ResetAt. Keep
// the original threshold as a floor even if the current policy was lowered.
func protectionRecovered(record protection, windows []WindowStatus, result quotaResult, source string) bool {
	if len(record.Reasons) == 0 {
		return false
	}
	for _, reason := range record.Reasons {
		original := slices.IndexFunc(record.Windows, func(w WindowStatus) bool { return w.ID == reason })
		if original < 0 || record.Windows[original].ThresholdPercent < MinThresholdPercent {
			// Some older records lack the original reading. Keep their deadline.
			return false
		}
		// Even if a cached reading shares this exact timestamp, it cannot
		// fill a missing window in this response.
		if !slices.ContainsFunc(result.windows, func(w quota.Window) bool {
			return w.ID == reason && validPercent(w.RemainingPercent)
		}) {
			return false
		}
		measured := false
		for _, w := range windows {
			if w.ID != reason {
				continue
			}
			if w.Source != source || !w.ObservedAt.Equal(result.checked) || !validPercent(w.RemainingPercent) {
				return false
			}
			threshold := float64(max(record.Windows[original].ThresholdPercent, w.ThresholdPercent))
			if w.RemainingPercent < threshold && !samePercent(w.RemainingPercent, threshold) {
				return false
			}
			measured = true
		}
		if !measured {
			return false
		}
	}
	return true
}

func (e *Engine) recoverProtection(ctx context.Context, key string, record protection, result quotaResult, policy Policy, source string) string {
	var committed bool
	commit := func() {
		if ctx.Err() != nil {
			return
		}
		previous := e.state.ReleaseWatermarks
		e.state.ReleaseWatermarks = cloneReleaseWatermarks(previous)
		e.state.ReleaseWatermarks[key] = result.checked
		// Unlike a scheduled release, recovery must not suppress a genuinely
		// new low measurement in the same provider window.
		if !e.update(key, nil, result.pollID) {
			e.state.ReleaseWatermarks = previous
			return
		}
		committed = true
	}
	if e.policy == nil {
		commit()
	} else if !e.policy.withRevision(policy.Revision, commit) {
		return "before_policy_change"
	}
	if !committed {
		if ctx.Err() != nil {
			return "canceled"
		}
		return "state_save_failed"
	}
	e.releaseAt[key] = result.checked
	delete(e.pendingReleases, key)
	fields := accountLogFields(record.account())
	fields["source"] = source
	fields["release_at"] = record.ReleaseAt.UTC().Format(time.RFC3339Nano)
	fields["recovered_at"] = result.checked.UTC().Format(time.RFC3339Nano)
	if result.pollID != "" {
		fields["poll_id"] = result.pollID
	}
	e.log("info", "exclusion_recovered", "Quota Guard released the account after confirming quota recovery.", fields)
	return "exclusion_recovered"
}
