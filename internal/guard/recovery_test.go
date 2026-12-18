package guard

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

func TestPollRecoversExcludedAccountBeforeScheduledRelease(t *testing.T) {
	e, a, clock, logs := loggedEngine(t)
	ctx := context.Background()
	key := accountKey(a)
	initial := *clock
	reset := initial.Add(2 * time.Hour)
	low := lowQuota(a, initial, reset)
	if got := e.applyQuota(ctx, low); got != "excluded" {
		t.Fatalf("initial exclusion: %s", got)
	}
	// Simulate a manual reset that leaves the provider's reset date unchanged.
	*clock = initial.Add(e.cfg.PollInterval)
	backend := &fakeCPA{accounts: []quota.Account{a}, windows: []quota.Window{{ID: "fixture-window", RemainingPercent: 20, ResetAt: reset}}}
	e.backend = backend
	events := make(chan pollEvent, 4)
	e.poll(ctx, events)
	close(events)
	var decision string
	for event := range events {
		if event.listed {
			e.applyAccounts(event)
		} else if event.result != nil {
			event.result.pollID = "recheck"
			decision = e.applyQuota(ctx, *event.result)
		}
	}
	if backend.fetchCalls.Load() != 1 || decision != "exclusion_recovered" || e.IsExcluded(a.ID, a.Provider, *clock) {
		t.Fatalf("poll did not restore eligibility: reads=%d decision=%s", backend.fetchCalls.Load(), decision)
	}
	if entry := (*logs)[len(*logs)-1]; entry.event != "exclusion_recovered" || entry.fields["poll_id"] != "recheck" || entry.fields["release_at"] != reset.Format(time.RFC3339Nano) {
		t.Fatalf("missing recovery log: %+v", entry)
	}
	e.publish(true)
	if got := e.Snapshot(); !got.NextRelease.IsZero() || got.Accounts[0].Status != "active" || !got.Accounts[0].ReleaseAt.IsZero() {
		t.Fatalf("status still shows a release: %+v", got)
	}
	restored, err := New(e.cfg, backend, nil)
	if err != nil {
		t.Fatal(err)
	}
	if restored.IsExcluded(a.ID, a.Provider, *clock) || !restored.state.ReleaseWatermarks[key].Equal(*clock) {
		t.Fatal("early recovery did not survive reopening state")
	}
	restored.now = e.now
	restored.applyAccounts(pollEvent{accounts: backend.accounts, started: *clock})
	low.checked = clock.Add(-time.Second)
	if got := restored.applyQuota(ctx, low); got != "before_last_release" {
		t.Fatalf("out-of-order low result after recovery: %s", got)
	}
	*clock = clock.Add(time.Second)
	low.checked = *clock
	if got := restored.applyQuota(ctx, low); got != "excluded" {
		t.Fatalf("fresh low quota in the same provider window must still exclude: %s", got)
	}
	*clock = reset
	e.runDue(ctx)
	if len(*logs) != 2 {
		t.Fatalf("recovered exclusion also logged a scheduled expiry: %+v", *logs)
	}
}

func TestRecheckRequiresFreshHealthyMeasurementsForEveryTrigger(t *testing.T) {
	for _, name := range []string{"partial", "invalid", "still_low", "new_low_window", "429", "passive", "old", "old_credential", "policy_lowered", "legacy", "canceled", "save_failure", "complete", "other_provider"} {
		t.Run(name, func(t *testing.T) {
			a := testAccount()
			if name == "other_provider" {
				a.Provider = "antigravity"
			}
			e := testEngine(t, &fakeCPA{})
			ctx := context.Background()
			store, err := OpenPolicy(filepath.Join(t.TempDir(), "policy.json"))
			if err != nil {
				t.Fatal(err)
			}
			e.policy = store
			now := time.Now().UTC()
			e.now = func() time.Time { return now }
			e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
			short, week := now.Add(time.Hour), now.Add(72*time.Hour)
			initial := quotaResult{account: a, checked: now, windows: []quota.Window{
				{ID: "five-hour", RemainingPercent: 15, ResetAt: short},
				{ID: "weekly", RemainingPercent: 15, ResetAt: week},
			}}
			if got := e.applyQuota(ctx, initial); got != "excluded" {
				t.Fatalf("initial exclusion: %s", got)
			}
			now = now.Add(time.Minute)
			current := quotaResult{account: a, checked: now, windows: []quota.Window{
				{ID: "five-hour", RemainingPercent: 95, ResetAt: short.Add(time.Hour)},
				{ID: "weekly", RemainingPercent: 90, ResetAt: week},
			}}
			switch name {
			case "partial":
				current.windows = current.windows[:1]
			case "invalid":
				current.windows[1].RemainingPercent = math.NaN()
			case "still_low":
				current.windows[1].RemainingPercent = 15
				current.windows[1].ResetAt = week.Add(time.Hour)
			case "new_low_window":
				current.windows = append(current.windows, quota.Window{ID: "monthly", RemainingPercent: 5, ResetAt: week.Add(-time.Hour)})
			case "429":
				current.failure = quota.UpstreamHTTPError{StatusCode: 429}
			case "passive":
				current.passive = true
			case "old":
				current.checked = initial.checked
			case "old_credential":
				current.account.AuthIndex = "previous-index"
			case "policy_lowered":
				if _, err := store.Save(store.Current().Revision, []Rule{{Provider: a.Provider, WindowID: "weekly", ThresholdPercent: 10}}, nil); err != nil {
					t.Fatal(err)
				}
				current.windows[1].RemainingPercent = 15
			case "legacy":
				key := accountKey(a)
				record := e.state.Protections[key]
				record.Windows = nil
				e.state.Protections[key] = record
			case "canceled":
				canceled, cancel := context.WithCancel(ctx)
				cancel()
				ctx = canceled
			case "save_failure":
				if err := os.Remove(e.cfg.StatePath); err != nil {
					t.Fatal(err)
				}
				if err := os.Mkdir(e.cfg.StatePath, 0700); err != nil {
					t.Fatal(err)
				}
			}
			decision := e.applyQuota(ctx, current)
			wantRecovery := name == "complete" || name == "other_provider"
			if got := !e.IsExcluded(a.ID, a.Provider, now); got != wantRecovery || (decision == "exclusion_recovered") != wantRecovery {
				t.Fatalf("recovered=%v decision=%s, want recovery=%v", got, decision, wantRecovery)
			}
			if !wantRecovery {
				wantDeadline := week.Add(-2 * time.Hour)
				if name == "new_low_window" {
					// A newly observed low window can still extend protection.
					wantDeadline = week.Add(-time.Hour)
				}
				if got := e.state.Protections[accountKey(a)].ReleaseAt; !got.Equal(wantDeadline) {
					t.Fatalf("deadline = %v, want %v", got, wantDeadline)
				}
			}
			if name == "canceled" && (decision != "canceled" || len(e.state.ReleaseWatermarks) != 0) {
				t.Fatalf("canceled poll mutated recovery state: %s %+v", decision, e.state)
			}
			if name == "save_failure" && (decision != "state_save_failed" || len(e.state.ReleaseWatermarks) != 0 || !e.releaseAt[accountKey(a)].IsZero()) {
				t.Fatalf("failed save mutated recovery state: %s %+v", decision, e.state)
			}
		})
	}
}
