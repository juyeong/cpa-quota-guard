package guard

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

func TestDefaultReleaseWindows(t *testing.T) {
	for _, tc := range []struct {
		provider, window string
		minutes          int
	}{
		{"codex", "five-hour", 15}, {"codex", "code-review-five-hour", 15}, {"codex", "additional-example-weekly-2", 120},
		{"claude", "five-hour", 15}, {"claude", "seven-day-opus", 120}, {"claude", "cloud-session-credits", 0},
		{"xai", "weekly", 120}, {"antigravity", "gemini-weekly", 120}, {"antigravity", "gemini-models-five-hour", 15},
		{"antigravity", "gemini-models-weekly-2", 120}, {"antigravity", "3p-5h", 15}, {"antigravity", "b1", 0},
		{"devin", "daily", 0}, {"copilot", "premium-interactions", 0},
		{"codex", "primary", 0}, {"kimi", "limit-0", 0},
	} {
		if got := DefaultReleaseMinutes(tc.provider, tc.window); got != tc.minutes {
			t.Errorf("%s/%s = %d, want %d", tc.provider, tc.window, got, tc.minutes)
		}
	}
}

func TestEarlyReleaseOnBoundaryAndFreshSample(t *testing.T) {
	for _, tc := range []struct {
		provider, window string
		lead             time.Duration
	}{
		{"codex", "five-hour", 15 * time.Minute}, {"xai", "weekly", 120 * time.Minute},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			a := testAccount()
			a.Provider = tc.provider
			backend := &fakeCPA{accounts: []quota.Account{a}}
			e := testEngine(t, backend)
			ctx := context.Background()
			now := time.Now().UTC()
			e.now = func() time.Time { return now }
			e.applyAccounts(pollEvent{accounts: backend.accounts, started: now})
			release := now.Add(time.Minute)
			reset := release.Add(tc.lead)
			observe := func(engine *Engine, at time.Time, percent float64) string {
				return engine.applyQuota(ctx, quotaResult{account: a, checked: at, windows: []quota.Window{{ID: tc.window, RemainingPercent: percent, ResetAt: reset}}})
			}
			if got := observe(e, now, 20); got != "at_threshold" {
				t.Fatalf("equality must not exclude: %s", got)
			}
			now = release.Add(-time.Nanosecond)
			if got := observe(e, now, 19); got != "excluded" {
				t.Fatalf("below threshold before cutoff: %s", got)
			}
			restored, err := New(e.cfg, backend, nil)
			if err != nil {
				t.Fatal(err)
			}
			if !restored.IsExcluded(a.ID, a.Provider, now) || restored.IsExcluded(a.ID, a.Provider, release) {
				t.Fatal("persisted deadline must expire exactly at cutoff")
			}
			now = release
			e.runDue(ctx)
			if e.IsExcluded(a.ID, a.Provider, now) || backend.fetchCalls.Load() != 0 {
				t.Fatal("early release must not query quota")
			}
			fresh := testEngine(t, backend)
			fresh.now = func() time.Time { return now }
			fresh.applyAccounts(pollEvent{accounts: backend.accounts, started: now})
			if got := observe(fresh, now, 19); got != "early_release_window" || fresh.IsExcluded(a.ID, a.Provider, now) {
				t.Fatalf("first reading exactly at cutoff must not exclude: %s", got)
			}
			now = now.Add(time.Second)
			if got := observe(e, now, 19); got != "early_release_window" || e.IsExcluded(a.ID, a.Provider, now) {
				t.Fatalf("new low sample must not re-exclude: %s", got)
			}
			// The cutoff guard only covers samples started before release. A poll
			// that starts afterward must still recognize the same unreset window.
			now = now.Add(time.Minute)
			if got := observe(e, now, 19); got != "early_release_window" || e.IsExcluded(a.ID, a.Provider, now) {
				t.Fatalf("same reset must not re-exclude after the cutoff guard expires: %s", got)
			}
			nextReset := reset.Add(time.Hour)
			if got := e.applyQuota(ctx, quotaResult{account: a, checked: now, windows: []quota.Window{{ID: tc.window, RemainingPercent: 19, ResetAt: nextReset}}}); got != "excluded" || !e.IsExcluded(a.ID, a.Provider, now) {
				t.Fatalf("a later provider reset should be able to exclude again: %s", got)
			}
		})
	}
}

func TestReleaseOverrideAndLatestEffectiveCutoff(t *testing.T) {
	off, five, tooLarge := 0, 5, MaxReleaseBeforeResetMinutes+1
	if _, err := NewPolicy([]Rule{{Provider: "codex", WindowID: "weekly", ThresholdPercent: 20, ReleaseBeforeResetMinutes: &tooLarge}}); err == nil {
		t.Fatal("out-of-range release override was accepted")
	}
	store, err := OpenPolicy(filepath.Join(t.TempDir(), "policy.json"))
	if err != nil {
		t.Fatal(err)
	}
	rules := []Rule{
		{Provider: "codex", AccountID: "account", WindowID: "five-hour", ThresholdPercent: 20, ReleaseBeforeResetMinutes: &off},
		{Provider: "codex", AccountID: "account", WindowID: "weekly", ThresholdPercent: 20},
		{Provider: "codex", WindowID: "weekly", ThresholdPercent: 20, ReleaseBeforeResetMinutes: &five},
	}
	policy, err := store.Save(store.Current().Revision, rules, nil)
	if err != nil {
		t.Fatal(err)
	}
	path := store.path
	*rules[0].ReleaseBeforeResetMinutes = 1
	*policy.Rules[0].ReleaseBeforeResetMinutes = 2
	if got := *store.Current().Rules[0].ReleaseBeforeResetMinutes; got != 0 {
		t.Fatalf("callers mutated live policy: %d", got)
	}
	restored, err := OpenPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	policy = restored.Current()
	now := policy.ActivatedAt.Add(time.Second)
	reset := now.Add(4 * time.Hour)
	windows := []WindowStatus{
		{ID: "five-hour", RemainingPercent: 19, ResetAt: reset, ObservedAt: now},
		{ID: "weekly", RemainingPercent: 8, ResetAt: reset.Add(time.Hour), ObservedAt: now},
		{ID: "monthly", RemainingPercent: 1, ObservedAt: now},
	}
	at, reasons, _ := evaluateWindows(windows, policy, "codex", "account", 20, now, nil, nil, 0)
	if !at.Equal(reset) || len(reasons) != 2 || *windows[0].ReleaseBeforeResetMinutes != 0 ||
		*windows[1].ReleaseBeforeResetMinutes != 120 || windows[2].Decision != "missing_future_reset" {
		t.Fatalf("wrong effective release or thresholds: %s %v %+v", at, reasons, windows)
	}
	preview := EvaluateCached(Snapshot{Enabled: true, ThresholdPercent: 20}, AccountStatus{
		ID: "account", Provider: "codex", Discovered: true, Windows: windows,
	}, policy, now)
	if !preview.WouldExcludeUntil.Equal(at) || !preview.Windows[1].ReleaseAt.Equal(reset.Add(-time.Hour)) {
		t.Fatalf("preview disagrees with live calculation: %+v", preview)
	}
	unchanged, err := restored.Save(policy.Revision, policy.Rules, nil)
	if err != nil || unchanged.Revision != policy.Revision {
		t.Fatalf("same values should keep the revision: %+v, %v", unchanged, err)
	}
	policy.Rules[0].ReleaseBeforeResetMinutes = nil
	changed, err := restored.Save(policy.Revision, policy.Rules, nil)
	if err != nil || changed.Revision == policy.Revision {
		t.Fatalf("removing an explicit zero should save a new revision: %+v, %v", changed, err)
	}
}
