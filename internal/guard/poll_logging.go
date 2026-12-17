package guard

import (
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

const (
	skipDisabled    = "disabled_in_cpa"
	skipIdentity    = "missing_account_identity"
	skipUnsupported = "unsupported_source"
	skipExcluded    = "already_excluded"
)

type pollSkip struct {
	account   quota.Account
	reason    string
	releaseAt time.Time
}

// Check conditions in the same order used to decide whether a lookup runs.
func (e *Engine) pollSkipReason(a quota.Account, started time.Time) (string, time.Time) {
	switch {
	case a.Disabled:
		return skipDisabled, time.Time{}
	case accountKey(a) == "" || a.Name == "" || strings.TrimSpace(a.AuthIndex) == "":
		return skipIdentity, time.Time{}
	case !quota.Supports(a):
		return skipUnsupported, time.Time{}
	}
	if at := (*e.exclusions.Load())[candidateKey(a.Provider, a.ID)]; at.After(started) {
		return skipExcluded, at
	}
	return "", time.Time{}
}

// pollLog is owned by the engine loop. A round completes after all scheduled
// fetches have reported and their results have been applied on that loop.
type pollLog struct {
	id                              string
	started                         time.Time
	discoveryFailure                error
	discovered, checked, measured   int
	unmeasured, unsupported, failed int
	newExclusions                   int
	skipped                         map[string]int
}

func newPollLog(event pollEvent) *pollLog {
	return &pollLog{
		id: strconv.FormatInt(event.started.UnixNano(), 36), started: event.started,
		discoveryFailure: event.failure, discovered: len(event.accounts), skipped: make(map[string]int),
	}
}

func (e *Engine) logQuotaSkip(round *pollLog, skip pollSkip) {
	round.skipped[skip.reason]++
	fields := accountLogFields(skip.account)
	if skip.account.ID == "" {
		delete(fields, "auth")
	}
	fields["poll_id"], fields["reason"] = round.id, skip.reason
	if !skip.releaseAt.IsZero() {
		fields["release_at"] = skip.releaseAt.UTC().Format(time.RFC3339Nano)
	}
	e.log("debug", "quota_check_skipped", "Skipped account quota check.", fields)
}

func (e *Engine) logQuotaCheck(round *pollLog, result quotaResult, decision string) {
	round.checked++
	outcome := "measured"
	switch {
	case errors.Is(result.failure, quota.ErrUnsupported):
		outcome = "unsupported"
		round.unsupported++
	case errors.Is(result.failure, quota.ErrNoWindows):
		outcome = "unmeasured"
		round.unmeasured++
	case result.failure != nil:
		outcome = "failed"
		round.failed++
	default:
		outcome = "unmeasured"
		for _, w := range result.windows {
			if validPercent(w.RemainingPercent) {
				outcome = "measured"
				break
			}
		}
		if outcome == "measured" {
			round.measured++
		} else {
			round.unmeasured++
		}
	}
	if decision == "excluded" {
		round.newExclusions++
	}
	// A newer passive observation may have overridden part of this sample.
	// Log the raw normalized poll windows separately from the applied decision.
	fields := accountLogFields(result.account)
	fields["poll_id"], fields["outcome"], fields["decision"] = round.id, outcome, decision
	fields["source"] = sourcePoll
	fields["elapsed_ms"] = strconv.FormatInt(result.elapsed.Milliseconds(), 10)
	fields["threshold_percent"] = strconv.Itoa(e.cfg.ThresholdPercent) // Global fallback.
	if applied := e.rows[accountKey(result.account)].Windows; result.failure == nil && decision != "before_policy_change" {
		addThresholdLogFields(fields, applied, nil)
		addReleaseLogFields(fields, applied, nil)
	}
	if result.failure != nil {
		for key, value := range failureLogFields(result.failure) {
			fields[key] = value
		}
	} else {
		addWindowLogFields(fields, result.windows)
	}
	e.log("debug", "quota_check_completed", "Account quota check completed.", fields)
}

func addWindowLogFields(fields map[string]string, input []quota.Window) {
	// Bound the log line and omit free-form window IDs and unmeasured values.
	const maxWindows = 8
	var windows []string
	count := 0
	for _, w := range input {
		if !validPercent(w.RemainingPercent) {
			continue
		}
		count++
		if len(windows) == maxWindows {
			continue
		}
		item := windowLogID(w.ID) + ":" + strconv.FormatFloat(w.RemainingPercent, 'g', -1, 64) + "%"
		if !w.ResetAt.IsZero() {
			item += "@" + w.ResetAt.UTC().Format(time.RFC3339Nano)
		}
		windows = append(windows, item)
	}
	if count > 0 {
		fields["windows"] = strings.Join(windows, ",")
		fields["window_count"] = strconv.Itoa(count)
	}
}

func (e *Engine) logPollCompleted(round *pollLog) {
	fields := map[string]string{
		"poll_id": round.id, "outcome": "completed", "discovered": strconv.Itoa(round.discovered),
		"checked": strconv.Itoa(round.checked), "measured": strconv.Itoa(round.measured),
		"unmeasured": strconv.Itoa(round.unmeasured), "unsupported": strconv.Itoa(round.unsupported),
		"failed": strconv.Itoa(round.failed), "new_exclusions": strconv.Itoa(round.newExclusions),
		"elapsed_ms": strconv.FormatInt(e.now().Sub(round.started).Milliseconds(), 10),
	}
	var skipped int
	for _, count := range round.skipped {
		skipped += count
	}
	fields["skipped"] = strconv.Itoa(skipped)
	for reason, key := range map[string]string{
		skipDisabled: "skipped_disabled", skipIdentity: "skipped_missing_identity",
		skipUnsupported: "skipped_unsupported", skipExcluded: "skipped_excluded",
	} {
		if count := round.skipped[reason]; count > 0 {
			fields[key] = strconv.Itoa(count)
		}
	}
	message := "Quota poll completed."
	if round.discoveryFailure != nil {
		message = "Quota poll stopped because account discovery failed."
		fields["outcome"] = "discovery_failed"
		for key, value := range failureLogFields(round.discoveryFailure) {
			fields[key] = value
		}
	}
	e.log("debug", "poll_completed", message, fields)
}
