package guard

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

func TestPolicySaveOnlyUsesNewObservationsAndPreservesRelease(t *testing.T) {
	a := testAccount()
	backend := &fakeCPA{accounts: []quota.Account{a}}
	e := testEngine(t, backend)
	store, err := OpenPolicy(filepath.Join(t.TempDir(), "policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	e.policy = store
	now := time.Now()
	e.now = func() time.Time { return now }
	e.applyAccounts(pollEvent{accounts: backend.accounts, started: now})
	week := now.Add(72 * time.Hour)
	short := now.Add(time.Hour)
	observe := func(at time.Time, windows ...quota.Window) string {
		return e.applyQuota(context.Background(), quotaResult{account: a, checked: at, windows: windows, passive: true})
	}
	weekly := quota.Window{ID: "weekly", RemainingPercent: 28, ResetAt: week}
	observe(now, weekly)
	policy, err := store.Save(store.Current().Revision, []Rule{{Provider: a.Provider, WindowID: "weekly", ThresholdPercent: 30}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.IsExcluded(a.ID, a.Provider, now) || backend.fetchCalls.Load() != 0 {
		t.Fatal("saving policy must not exclude or start a poll")
	}
	now = policy.ActivatedAt.Add(time.Second)
	if got := observe(now.Add(-2*time.Second), weekly); got != "before_policy_change" {
		t.Fatalf("old in-flight sample decision: %s", got)
	}
	if got := observe(now, quota.Window{ID: "five-hour", RemainingPercent: 90, ResetAt: short}); got != "above_threshold" || e.IsExcluded(a.ID, a.Provider, now) {
		t.Fatalf("an unrelated sample must not activate an old cached window: %s", got)
	}
	if got := observe(now, weekly); got != "excluded" {
		t.Fatalf("fresh weekly observation: %s", got)
	}
	if _, err := store.Save(policy.Revision, []Rule{{Provider: a.Provider, WindowID: "weekly", ThresholdPercent: 10}}, nil); err != nil {
		t.Fatal(err)
	}
	release := week.Add(-2 * time.Hour)
	if !e.IsExcluded(a.ID, a.Provider, release.Add(-time.Nanosecond)) || e.IsExcluded(a.ID, a.Provider, release) {
		t.Fatal("new policy modified an existing deadline")
	}
	e.publish(true)
	snapshot := e.Snapshot()
	w := snapshot.Accounts[0].TriggerWindows[0]
	if w.ThresholdPercent != 30 || w.ThresholdSource != "provider_window" {
		t.Fatalf("historical trigger lost its threshold: %+v", w)
	}
	preview := EvaluateCached(snapshot, snapshot.Accounts[0], store.Active(), now)
	if !preview.WouldExcludeUntil.IsZero() || !preview.Account.ReleaseAt.Equal(release) || backend.fetchCalls.Load() != 0 {
		t.Fatalf("preview should differ without editing live protection or querying: %+v", preview)
	}
}

func TestPolicyLatestValidWindowAndDistinctLaterObservation(t *testing.T) {
	a := testAccount()
	e := testEngine(t, &fakeCPA{accounts: []quota.Account{a}})
	now := time.Now()
	e.now = func() time.Time { return now }
	short, weekly := now.Add(time.Hour), now.Add(72*time.Hour)
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	poll := quotaResult{account: a, checked: now, windows: []quota.Window{
		{ID: "five-hour", RemainingPercent: 19, ResetAt: short},
		{ID: "monthly", RemainingPercent: 1},
	}}
	if got := e.applyQuota(context.Background(), poll); got != "excluded" {
		t.Fatalf("a resetless window must not veto a valid trigger: %s", got)
	}
	now = now.Add(time.Second)
	incoming := quotaResult{account: a, passive: true, checked: now, windows: []quota.Window{
		{ID: "weekly", RemainingPercent: 18, ResetAt: weekly},
	}}
	if got := e.applyQuota(context.Background(), incoming); got != "exclusion_extended" {
		t.Fatalf("a distinct low window should extend the exclusion: %s", got)
	}
	if !e.IsExcluded(a.ID, a.Provider, short) || e.IsExcluded(a.ID, a.Provider, weekly.Add(-2*time.Hour)) {
		t.Fatal("wrong release after a distinct triggering window")
	}
	e.publish(true)
	if got := e.Snapshot().Accounts[0].TriggerWindows; len(got) != 2 || got[0].ID != "five-hour" || got[0].RemainingPercent != 19 || got[1].ID != "weekly" {
		t.Fatalf("unexpected trigger windows: %+v", got)
	}
	now = now.Add(time.Second)
	again := quotaResult{account: a, checked: now, windows: []quota.Window{
		{ID: "five-hour", RemainingPercent: 1, ResetAt: short},
		{ID: "weekly", RemainingPercent: 1, ResetAt: weekly},
	}}
	e.applyQuota(context.Background(), again)
	e.publish(true)
	if got := e.Snapshot().Accounts[0].TriggerWindows; len(got) != 2 || got[0].RemainingPercent != 19 || got[1].RemainingPercent != 18 {
		t.Fatalf("extending an exclusion replaced its original trigger readings: %+v", got)
	}
	now = short.Add(time.Second)
	e.publish(true)
	got := e.Snapshot().Accounts[0]
	if len(got.TriggerWindows) != 1 || got.TriggerWindows[0].ID != "weekly" || len(got.Reasons) != 1 || got.Reasons[0] != "weekly" || !got.ReleaseAt.Equal(weekly.Add(-2*time.Hour)) {
		t.Fatalf("reset window remained a current trigger: %+v", got)
	}
}

func TestPolicyDoesNotTargetPositionDerivedWindows(t *testing.T) {
	policy, err := NewPolicy([]Rule{{Provider: "kimi", WindowID: "limit-0", ThresholdPercent: 99}})
	if err != nil {
		t.Fatal(err)
	}
	w := WindowStatus{ID: "limit-0"}
	resolveWindow(policy, "kimi", "account", &w, 20)
	if w.ThresholdPercent != 20 || w.ThresholdSource != "global" || *w.ReleaseBeforeResetMinutes != 0 {
		t.Fatalf("a positional ID must use the plugin defaults: %+v", w)
	}
}

func TestAntigravitySemanticWindowsAreStablePolicyTargets(t *testing.T) {
	for _, id := range []string{"weekly", "gemini-weekly", "gemini-5h", "gemini-models-weekly", "gemini-models-five-hour", "gemini-models-weekly-2"} {
		if !StablePolicyWindow("antigravity", id) {
			t.Errorf("semantic Antigravity window %q must be a stable policy target", id)
		}
	}
	for _, id := range []string{"b1", "biz-frac", "gemini-models-bucket"} {
		if StablePolicyWindow("antigravity", id) {
			t.Errorf("opaque Antigravity window %q must not be a stable policy target without a semantic kind", id)
		}
	}
	if !StablePolicyWindow("antigravity", "b1", "weekly") || StablePolicyWindow("antigravity", "gemini-weekly", "daily") {
		t.Fatal("semantic kind must determine Antigravity policy stability")
	}

	policy, err := NewPolicy([]Rule{{Provider: "antigravity", WindowID: "b1", ThresholdPercent: 30}})
	if err != nil {
		t.Fatal(err)
	}
	w := WindowStatus{ID: "b1", Kind: "weekly", ResetAt: time.Now().Add(72 * time.Hour)}
	resolveWindow(policy, "antigravity", "account", &w, 20)
	if w.ThresholdPercent != 30 || w.ThresholdSource != "provider_window" || w.ReleaseBeforeResetMinutes == nil || *w.ReleaseBeforeResetMinutes != 120 {
		t.Fatalf("opaque bucket did not use its semantic weekly defaults: %+v", w)
	}
}

func TestThresholdEqualityUsesNumericValue(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	for _, tc := range []struct {
		remaining float64
		threshold int
	}{{29, 29}, {28.999999999999996, 29}, {45, 45}, {44.99999999999999, 45}} {
		w := WindowStatus{ID: "fixture", RemainingPercent: tc.remaining, ThresholdPercent: tc.threshold, ResetAt: reset}
		if got := decideWindow(w, now); got != "at_threshold" {
			t.Fatalf("remaining %v at threshold %d: %s", tc.remaining, tc.threshold, got)
		}
	}
}

func TestEvaluateCachedHonorsReleasedWindowsAndResetTolerance(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Add(72 * time.Hour)
	released := []releasedWindow{{Provider: "codex", ID: "a", WindowID: "weekly", ResetAt: reset}}
	snapshot := Snapshot{
		Enabled: true, ThresholdPercent: 20,
		released: map[string][]releasedWindow{candidateKey("codex", "a"): released},
	}
	account := AccountStatus{ID: "a", Provider: "codex", Discovered: true, Windows: []WindowStatus{{
		ID: "weekly", RemainingPercent: 10, ResetAt: reset, ObservedAt: now, Source: sourcePoll,
	}}}
	preview := EvaluateCached(snapshot, account, Policy{}, now)
	if !preview.WouldExcludeUntil.IsZero() || preview.Windows[0].Decision != "already_released" {
		t.Fatalf("preview ignored same-reset release suppression: %+v", preview)
	}

	account.Windows[0].ResetAt = reset.Add(30 * time.Second)
	preview = EvaluateCached(snapshot, account, Policy{}, now)
	if !preview.WouldExcludeUntil.IsZero() || preview.Windows[0].Decision != "already_released" {
		t.Fatalf("preview did not tolerate relative-reset drift: %+v", preview)
	}

	account.Windows[0].ResetAt = reset.Add(2 * minResetMatchTolerance)
	preview = EvaluateCached(snapshot, account, Policy{}, now)
	if preview.WouldExcludeUntil.IsZero() || preview.Windows[0].Decision != "below_threshold" {
		t.Fatalf("a later provider reset must be eligible again: %+v", preview)
	}
}

func TestEvaluateCachedHonorsPolicyActivation(t *testing.T) {
	now := time.Now().UTC()
	policy := Policy{ActivatedAt: now.Add(time.Hour)}
	account := AccountStatus{ID: "a", Provider: "codex", Discovered: true, Windows: []WindowStatus{{
		ID: "weekly", RemainingPercent: 10, ResetAt: now.Add(72 * time.Hour), ObservedAt: now, Source: sourcePoll,
	}}}
	preview := EvaluateCached(Snapshot{Enabled: true, ThresholdPercent: 20}, account, policy, now)
	if !preview.WouldExcludeUntil.IsZero() || preview.Windows[0].Decision != "before_policy_change" {
		t.Fatalf("preview evaluated a pre-activation observation: %+v", preview)
	}
}
