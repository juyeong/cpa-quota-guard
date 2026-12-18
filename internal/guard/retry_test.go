package guard

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

func TestQuotaRetryDoesNotMoveRelease(t *testing.T) {
	e, a, now, _ := loggedEngine(t)
	ctx := context.Background()
	reset := now.Add(4 * time.Hour)
	e.applyQuota(ctx, lowQuota(a, *now, reset))
	other := a
	other.ID = "other.json"
	backend := &fakeCPA{accounts: []quota.Account{a, other}}
	e.backend = backend
	*now = now.Add(time.Minute)
	retryAt := now.Add(72 * time.Hour)
	failure := quota.UpstreamHTTPError{StatusCode: 429, RetryAt: retryAt}
	if got := e.applyQuota(ctx, quotaResult{account: a, checked: *now, failure: failure}); got != "lookup_failed" {
		t.Fatalf("429 returned %s", got)
	}
	e.publish(true)
	if got := e.Snapshot(); !got.NextRelease.Equal(reset) || !got.Accounts[0].RetryAt.Equal(retryAt) {
		t.Fatalf("retry changed the release or did not appear in status: %+v", got)
	}
	reopened, err := New(e.cfg, backend, nil)
	if err != nil {
		t.Fatal(err)
	}
	reopened.now = e.now
	for _, instant := range []time.Time{now.Add(time.Minute), reset, retryAt} {
		*now = instant
		reopened.runDue(ctx)
		if reopened.IsExcluded(a.ID, a.Provider, *now) != instant.Before(reset) {
			t.Fatal("retry changed scheduled release after restart")
		}
		before := backend.fetchCalls.Load()
		reopened.poll(ctx, make(chan pollEvent, 8))
		want := int32(1)
		if !instant.Before(retryAt) {
			want = 2
		}
		if got := backend.fetchCalls.Load() - before; got != want {
			t.Fatalf("quota fetches at %v: got %d, want %d", instant, got, want)
		}
	}
	// An old credential's response never pauses a replacement credential.
	a.AuthIndex = "replacement"
	if got := reopened.retryAt(a, retryAt.Add(-time.Minute)); !got.IsZero() {
		t.Fatalf("old credential's 429 paused replacement until %v", got)
	}
}

func TestRetryRecoveryRequiresOneFreshCompleteSuccessfulResponse(t *testing.T) {
	for _, name := range []string{"healthy", "low", "partial", "failed", "unrelated", "old_credential", "stale", "absent_retry", "unpinned_window", "disabled"} {
		t.Run(name, func(t *testing.T) {
			e, a, now, _ := loggedEngine(t)
			ctx := context.Background()
			short, week := now.Add(2*time.Hour), now.Add(72*time.Hour)
			windows := []quota.Window{{ID: "five-hour", RemainingPercent: 5, ResetAt: short}, {ID: "weekly", RemainingPercent: 5, ResetAt: week}}
			if name == "unpinned_window" {
				windows[1].ID = "additional-weekly"
			}
			if got := e.applyQuota(ctx, quotaResult{account: a, checked: *now, windows: windows}); got != "excluded" {
				t.Fatalf("initial quota result: %s", got)
			}
			*now = now.Add(time.Minute)
			retryAt := week
			if name == "absent_retry" {
				retryAt = time.Time{}
			}
			e.applyQuota(ctx, quotaResult{account: a, checked: *now, failure: quota.UpstreamHTTPError{StatusCode: 429, RetryAt: retryAt}})
			if name == "disabled" {
				a.Disabled = true
				e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: *now})
			}
			*now = now.Add(time.Second)
			const trace = "01234567-89ab-7def-8123-abcdef012345"
			offer := e.TryRecoveryCandidate(a.ID, a.Provider, trace, *now)
			if offer == (name == "absent_retry" || name == "unpinned_window" || name == "disabled") {
				t.Fatalf("unexpected probe offer: %v", offer)
			}
			if !e.IsExcluded(a.ID, a.Provider, *now) || e.TryRecoveryCandidate(a.ID, a.Provider, "89abcdef", *now) {
				t.Fatal("offer removed protection or allowed another concurrent request")
			}
			started := *now
			*now = now.Add(time.Second)
			result := quotaResult{account: a, windows: []quota.Window{
				{ID: "five-hour", RemainingPercent: 100, ResetAt: short}, {ID: "weekly", RemainingPercent: 20, ResetAt: week},
			}, checked: *now, requestedAt: started, trace: trace, passive: true, successful: true}
			switch name {
			case "low":
				result.windows[1].RemainingPercent = 19
			case "partial":
				result.windows = result.windows[:1]
			case "failed":
				result.successful = false
			case "unrelated":
				result.trace = "89abcdef"
			case "old_credential":
				result.account.AuthIndex = "previous"
			case "stale":
				result.requestedAt = started.Add(-time.Second)
			}
			decision := e.applyQuota(ctx, result)
			if recovered := !e.IsExcluded(a.ID, a.Provider, *now); recovered != (name == "healthy") || recovered != (decision == "exclusion_recovered") {
				t.Fatalf("unexpected recovery=%v decision=%s", recovered, decision)
			}
			if name == "healthy" {
				if e.retryAt(a, *now).IsZero() {
					t.Fatal("recovery bypassed the endpoint's Retry-After")
				}
				return
			}
			if offer {
				*now = started.Add(max(e.cfg.PollInterval, quota.PassiveMaxAge))
				if e.TryRecoveryCandidate(a.ID, a.Provider, trace, *now) || !e.TryRecoveryCandidate(a.ID, a.Provider, "89abcdef", *now) {
					t.Fatal("did not reserve the next opportunity for a fresh request")
				}
			}
		})
	}
}

func TestConcurrentRecoveryOffersAllowOnlyOneCandidate(t *testing.T) {
	e, a, now, _ := loggedEngine(t)
	b := a
	b.ID = "other.json"
	e.applyAccounts(pollEvent{accounts: []quota.Account{a, b}, started: *now})
	for _, acct := range []quota.Account{a, b} {
		initial := lowQuota(acct, *now, now.Add(4*time.Hour))
		initial.windows[0].ID = "five-hour"
		e.applyQuota(context.Background(), initial)
		e.applyQuota(context.Background(), quotaResult{account: acct, checked: now.Add(time.Second), failure: quota.UpstreamHTTPError{StatusCode: 429, RetryAt: now.Add(time.Hour)}})
	}
	var n atomic.Int32
	var wg sync.WaitGroup
	for i := range 32 {
		wg.Go(func() {
			acct := []quota.Account{a, b}[i%2]
			if e.TryRecoveryCandidate(acct.ID, acct.Provider, "12345678", now.Add(time.Minute)) {
				n.Add(1)
			}
		})
	}
	wg.Wait()
	if n.Load() != 1 {
		t.Fatalf("one inbound request got %d offers", n.Load())
	}
}
