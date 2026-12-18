package guard

import (
	"context"
	"sync"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

type pollRetry struct {
	AuthIndex string    `json:"auth_index"`
	Until     time.Time `json:"until"`
}

type retryEntry struct {
	pollRetry
	canOffer bool
	trace    string
	offered  time.Time
}

type pollRetries struct {
	mu      sync.Mutex
	entries map[string]retryEntry
	// Keep request deduplication separately so removing or re-offering a
	// candidate cannot admit another candidate for a retry of the same request.
	traces map[string]time.Time
}

// syncPollRetries publishes retry deadlines and offer eligibility from the
// engine loop. Only the scheduler records offers. Rate-limit them even if CPA
// never picks the candidate or the response supplies no quota evidence.
func (e *Engine) syncPollRetries() {
	e.retries.mu.Lock()
	defer e.retries.mu.Unlock()
	now := e.now()
	for trace, until := range e.retries.traces {
		if !now.Before(until) {
			delete(e.retries.traces, trace)
		}
	}
	for key := range e.retries.entries {
		if _, ok := e.state.PollRetries[key]; !ok {
			delete(e.retries.entries, key)
		}
	}
	for key, retry := range e.state.PollRetries {
		entry := e.retries.entries[key]
		if entry.pollRetry != retry {
			entry = retryEntry{pollRetry: retry}
		}
		a := e.inventory[key]
		p := e.state.Protections[key]
		entry.canOffer = e.cfg.Enabled && a.AuthIndex == retry.AuthIndex && pollSkipReason(a) == "" && canConfirmFromResponse(p)
		e.retries.entries[key] = entry
	}
}

func canConfirmFromResponse(p protection) bool {
	if len(p.Reasons) == 0 {
		return false
	}
	for _, id := range p.Reasons {
		if !quota.SupportsResponseWindow(p.Provider, id) || !hasTriggerThreshold(p, id) {
			return false
		}
	}
	return true
}

func (e *Engine) retryAt(a quota.Account, now time.Time) time.Time {
	e.retries.mu.Lock()
	defer e.retries.mu.Unlock()
	retry := e.retries.entries[accountKey(a)]
	if retry.AuthIndex == a.AuthIndex && retry.Until.After(now) {
		return retry.Until
	}
	return time.Time{}
}

func (e *Engine) recordPollRetry(ctx context.Context, a quota.Account, result quotaResult, now time.Time) {
	at := quota.RetryDeadline(result.failure)
	if result.passive || ctx.Err() != nil || a.AuthIndex == "" || a.AuthIndex != result.account.AuthIndex || !at.After(now) {
		return
	}
	key := accountKey(a)
	if existing := e.state.PollRetries[key]; existing.AuthIndex == a.AuthIndex && !at.After(existing.Until) {
		return
	}
	retry := pollRetry{AuthIndex: a.AuthIndex, Until: at.UTC()}
	e.state.PollRetries[key] = retry
	e.syncPollRetries()
	fields := accountLogFields(a)
	fields["retry_at"] = retry.Until.Format(time.RFC3339Nano)
	if result.pollID != "" {
		fields["poll_id"] = result.pollID
	}
	if err := saveState(e.cfg.StatePath, e.state); err != nil {
		e.log("warn", "quota_retry_save_failed", "Could not persist the quota retry deadline; it still applies while this worker runs.", fields)
	}
	e.log("info", "quota_check_deferred", "The provider rate-limited quota checks for this account.", fields)
}

// TryRecoveryCandidate gives this CPA selection pass one exception to our
// exclusion filter. It neither picks a credential nor removes its protection.
func (e *Engine) TryRecoveryCandidate(id, provider, trace string, now time.Time) bool {
	if !validTrace(trace) {
		return false
	}
	key := candidateKey(provider, id)
	e.retries.mu.Lock()
	defer e.retries.mu.Unlock()
	entry := e.retries.entries[key]
	interval := max(e.cfg.PollInterval, quota.PassiveMaxAge)
	if !entry.canOffer || !entry.Until.After(now) || now.Before(entry.offered.Add(interval)) || !e.IsExcluded(id, provider, now) {
		return false
	}
	if now.Before(e.retries.traces[trace]) {
		return false
	}
	entry.trace, entry.offered = trace, now
	e.retries.entries[key] = entry
	e.retries.traces[trace] = now.Add(interval).Add(quota.PassiveMaxAge)
	return true
}

func validTrace(trace string) bool {
	// CPA generates lowercase UUIDs for inbound requests; older versions
	// can use their short hex form. Do not accept arbitrary metadata values.
	if len(trace) != 8 && len(trace) != 36 {
		return false
	}
	for i, c := range trace {
		if len(trace) == 36 && (i == 8 || i == 13 || i == 18 || i == 23) {
			if c != '-' {
				return false
			}
		} else if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
			return false
		}
	}
	return true
}

func (e *Engine) isRecoveryResponse(a quota.Account, result quotaResult) bool {
	if !result.passive || !result.successful || !validTrace(result.trace) {
		return false
	}
	e.retries.mu.Lock()
	defer e.retries.mu.Unlock()
	entry := e.retries.entries[accountKey(a)]
	return entry.canOffer && entry.AuthIndex == a.AuthIndex && entry.trace == result.trace &&
		!result.requestedAt.Before(entry.offered) && result.requestedAt.Before(entry.Until) &&
		!result.checked.Before(entry.offered)
}
