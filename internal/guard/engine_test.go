package guard

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

type fakeCPA struct {
	accounts   []quota.Account
	windows    []quota.Window
	fetchCalls atomic.Int32
}

func (c *fakeCPA) List(context.Context) ([]quota.Account, error) { return c.accounts, nil }
func (c *fakeCPA) Fetch(context.Context, quota.Account, time.Time) ([]quota.Window, error) {
	c.fetchCalls.Add(1)
	return c.windows, nil
}

func testAccount() quota.Account {
	return quota.Account{ID: "a.json", Name: "a.json", Provider: "codex", AuthIndex: "abc"}
}

func testEngine(t *testing.T, backend Backend) *Engine {
	t.Helper()
	cfg := DefaultConfig()
	cfg.StatePath = filepath.Join(t.TempDir(), "state.json")
	e, err := New(cfg, backend, nil)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func lowQuota(a quota.Account, checked, reset time.Time) quotaResult {
	return quotaResult{account: a, checked: checked, windows: []quota.Window{{ID: "fixture-window", RemainingPercent: 19, ResetAt: reset}}}
}

func TestEvaluate(t *testing.T) {
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	short, weekly := now.Add(time.Hour), now.Add(72*time.Hour)
	for _, test := range []struct {
		name string
		a, b float64
		want time.Time
	}{
		{"21% remains eligible", 21, 50, time.Time{}}, {"20% remains eligible", 20, 50, time.Time{}},
		{"19.999% triggers", 19.999, 50, short}, {"zero triggers", 0, 50, short},
		{"weekly triggers", 51, 19, weekly.Add(-2 * time.Hour)}, {"both use latest release", 19, 19, weekly.Add(-2 * time.Hour)},
		{"invalid percentage does not trigger", -1, 101, time.Time{}},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, _, decision := evaluateWindows([]WindowStatus{{ID: "short", RemainingPercent: test.a, ResetAt: short}, {ID: "weekly", RemainingPercent: test.b, ResetAt: weekly}}, Policy{}, "codex", "account", DefaultThresholdPercent, now, nil, nil, 0)
			if !got.Equal(test.want) || (decision == "below_threshold") != !test.want.IsZero() {
				t.Fatalf("got %v / %s, want deadline %v", got, decision, test.want)
			}
		})
	}
	for _, invalid := range []time.Time{time.Time{}, now, now.Add(-time.Second)} {
		got, _, decision := evaluateWindows([]WindowStatus{{RemainingPercent: 19, ResetAt: invalid}}, Policy{}, "codex", "account", DefaultThresholdPercent, now, nil, nil, 0)
		if !got.IsZero() || (decision != "missing_future_reset" && decision != "reset_elapsed") {
			t.Fatalf("missing or past reset must be reported: %v / %s", got, decision)
		}
	}
}

func TestLowQuotaStatusExplainsWhyNoExclusionWasScheduled(t *testing.T) {
	now := time.Now().UTC()
	for _, tc := range []struct {
		reset             time.Time
		decision, message string
	}{
		{time.Time{}, "missing_future_reset", "The low-quota reading had no provider reset time. Quota Guard did not schedule an exclusion."},
		{now.Add(-time.Second), "reset_elapsed", "The provider reset time for the low-quota reading has already passed. Quota Guard did not schedule an exclusion."},
	} {
		t.Run(tc.decision, func(t *testing.T) {
			e := testEngine(t, &fakeCPA{})
			e.now = func() time.Time { return now }
			a := testAccount()
			e.applyAccounts(pollEvent{started: now, accounts: []quota.Account{a}})
			decision := e.applyQuota(context.Background(), lowQuota(a, now, tc.reset))
			if row := e.rows[accountKey(a)]; decision != tc.decision || row.Status != "error" || row.Error != tc.message || e.IsExcluded(a.ID, a.Provider, now) {
				t.Fatalf("wrong quota status or exclusion decision: %s / %+v", decision, row)
			}
		})
	}
}

func TestConfiguredThresholdAppliesToPollAndResponse(t *testing.T) {
	for _, source := range []struct {
		name    string
		passive bool
	}{{"poll", false}, {"response headers", true}} {
		t.Run(source.name, func(t *testing.T) {
			a := testAccount()
			cfg := DefaultConfig()
			cfg.StatePath = filepath.Join(t.TempDir(), "state.json")
			cfg.ThresholdPercent = 35
			e, err := New(cfg, &fakeCPA{}, nil)
			if err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			e.now = func() time.Time { return now }
			e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
			reset := now.Add(time.Hour)
			apply := func(remaining float64) {
				e.applyQuota(context.Background(), quotaResult{account: a, checked: now, passive: source.passive,
					windows: []quota.Window{{ID: "five-hour", RemainingPercent: remaining, ResetAt: reset}}})
			}
			apply(35)
			if e.Snapshot().ThresholdPercent != 35 || e.IsExcluded(a.ID, a.Provider, now) {
				t.Fatal("exactly 35% must remain eligible with a 35% threshold")
			}
			now = now.Add(time.Second)
			apply(34.99)
			release := reset.Add(-15 * time.Minute)
			if !e.IsExcluded(a.ID, a.Provider, release.Add(-time.Nanosecond)) || e.IsExcluded(a.ID, a.Provider, release) {
				t.Fatal("below 35% must exclude only until the configured release")
			}
		})
	}
}

func TestExclusionRestoresAndExpiresWithoutAnotherRead(t *testing.T) {
	a := testAccount()
	c := &fakeCPA{accounts: []quota.Account{a}}
	e := testEngine(t, c)
	now := time.Now().UTC()
	e.now = func() time.Time { return now }
	at := now.Add(2 * time.Hour)
	e.applyAccounts(pollEvent{accounts: c.accounts, started: now})
	e.applyQuota(context.Background(), lowQuota(a, now, at))
	e.applyQuota(context.Background(), lowQuota(a, now, at.Add(time.Hour))) // repeated observation is ignored
	if !e.IsExcluded(a.ID, a.Provider, now) || e.IsExcluded(a.ID, "claude", now) || e.IsExcluded("unrelated", a.Provider, now) {
		t.Fatal("wrong candidate excluded")
	}
	stored, err := loadState(e.cfg.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	if p := stored.Protections[accountKey(a)]; !p.ReleaseAt.Equal(at) {
		t.Fatalf("missing durable exclusion: %+v", p)
	}
	refreshed := a
	refreshed.AuthIndex = "def"
	e.applyAccounts(pollEvent{accounts: []quota.Account{refreshed}, started: now})
	if got := e.applyQuota(context.Background(), lowQuota(refreshed, now, at)); got != "already_excluded" {
		t.Fatalf("same reset after auth refresh returned %s", got)
	}
	if len(e.state.Protections) != 1 || !e.IsExcluded(a.ID, a.Provider, at.Add(-time.Nanosecond)) || e.IsExcluded(a.ID, a.Provider, at) {
		t.Fatalf("auth index refresh changed the exclusion: %+v", e.state.Protections)
	}
	if got := e.state.Protections[accountKey(a)].AuthIndex; got != "def" {
		t.Fatalf("protection kept stale auth index %q", got)
	}
	legacy := filepath.Join(t.TempDir(), "legacy.json")
	raw := fmt.Sprintf(`{"version":2,"protections":{"codex:legacy:old":{"id":"legacy","auth_index":"old","provider":"codex","name":"legacy","excluded_at":%q,"release_at":%q},"codex:legacy:new":{"id":"legacy","auth_index":"new","provider":"codex","name":"legacy","excluded_at":%q,"release_at":%q}}}`,
		now.Add(-2*time.Hour).Format(time.RFC3339Nano), at.Add(time.Hour).Format(time.RFC3339Nano), now.Format(time.RFC3339Nano), at.Format(time.RFC3339Nano))
	if err := os.WriteFile(legacy, []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := DefaultConfig()
	cfg.StatePath = legacy
	loaded, err := New(cfg, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.state.Protections) != 1 || !loaded.IsExcluded("legacy", "codex", at.Add(time.Hour).Add(-time.Nanosecond)) {
		t.Fatal("legacy auth-index records were not collapsed to the latest deadline")
	}
	restored, err := New(e.cfg, c, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !restored.IsExcluded(a.ID, a.Provider, at.Add(-time.Nanosecond)) || restored.IsExcluded(a.ID, a.Provider, at) {
		t.Fatal("restored exclusion did not expire at the exact reset")
	}
	restored.now = func() time.Time { return at }
	restored.runDue(context.Background())
	if len(restored.state.Protections) != 0 || c.fetchCalls.Load() != 0 {
		t.Fatal("unexpected cleanup or quota query")
	}
	late, err := New(e.cfg, c, nil)
	if err != nil || late.IsExcluded(a.ID, a.Provider, at.Add(time.Minute)) {
		t.Fatal("expired state excluded a candidate after restart")
	}
}

func TestWorkerPublishesAndCleansUpDeadline(t *testing.T) {
	a := testAccount()
	at := time.Now().Add(700 * time.Millisecond)
	c := &fakeCPA{accounts: []quota.Account{a}, windows: []quota.Window{{ID: "five-hour", RemainingPercent: 19, ResetAt: at.Add(15 * time.Minute)}}}
	e := testEngine(t, c)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- e.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	wait := func(check func() bool) {
		t.Helper()
		end := time.Now().Add(5 * time.Second)
		for !check() {
			if time.Now().After(end) {
				t.Fatal("worker did not reach expected state")
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	wait(func() bool { return e.Snapshot().NextRelease.Equal(at) })
	wait(func() bool { return e.Snapshot().NextRelease.IsZero() && !e.IsExcluded(a.ID, a.Provider, time.Now()) })
	if c.fetchCalls.Load() != 1 {
		t.Fatalf("reset must not query quota again, reads=%d", c.fetchCalls.Load())
	}
}

func TestUnknownQuotaAndSaveFailureNeverExclude(t *testing.T) {
	a := testAccount()
	e := testEngine(t, &fakeCPA{accounts: []quota.Account{a}})
	now := time.Now().UTC()
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	e.applyQuota(context.Background(), quotaResult{account: a, checked: now, failure: errors.New("quota unavailable")})
	e.applyQuota(context.Background(), lowQuota(a, now, time.Time{}))
	if e.IsExcluded(a.ID, a.Provider, now) {
		t.Fatal("incomplete data excluded an account")
	}
	if err := os.Mkdir(e.cfg.StatePath, 0700); err != nil {
		t.Fatal(err)
	}
	e.applyQuota(context.Background(), lowQuota(a, now, now.Add(time.Hour)))
	if e.IsExcluded(a.ID, a.Provider, now) || e.saveError == "" {
		t.Fatal("storage failure did not prevent an exclusion")
	}
}

func TestManualDisableIsIndependent(t *testing.T) {
	a := testAccount()
	a.Disabled = true
	e := testEngine(t, &fakeCPA{})
	now := time.Now().UTC()
	e.now = func() time.Time { return now }
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	e.applyQuota(context.Background(), lowQuota(a, now, now.Add(time.Hour)))
	if len(e.state.Protections) != 0 || e.rows[accountKey(a)].Status != "manual_disabled" {
		t.Fatal("manually disabled account was claimed")
	}
	a.Disabled = false
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	e.applyQuota(context.Background(), lowQuota(a, now, now.Add(time.Hour)))
	a.Disabled = true
	now = now.Add(2 * time.Hour)
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	e.runDue(context.Background())
	if len(e.state.Protections) != 0 || !e.rows[accountKey(a)].Disabled {
		t.Fatal("release changed manual state")
	}
}

func TestLegacyStateRequiresManualReview(t *testing.T) {
	cfg := DefaultConfig()
	cfg.StatePath = filepath.Join(t.TempDir(), "legacy.json")
	if err := os.WriteFile(cfg.StatePath, []byte(`{"version":1,"protections":{"legacy":{"phase":"protected"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(cfg, &fakeCPA{}, nil); !errors.Is(err, ErrLegacyState) {
		t.Fatalf("expected migration warning, got %v", err)
	}
}

func TestReleaseWatermarkSurvivesRestart(t *testing.T) {
	a := testAccount()
	backend := &fakeCPA{accounts: []quota.Account{a}}
	e := testEngine(t, backend)
	now := time.Now().UTC().Truncate(time.Second)
	e.now = func() time.Time { return now }
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	shortReset := now.Add(time.Hour)
	if got := e.applyQuota(context.Background(), quotaResult{account: a, checked: now,
		windows: []quota.Window{{ID: "five-hour", RemainingPercent: 10, ResetAt: shortReset}}}); got != "excluded" {
		t.Fatalf("initial exclusion: %s", got)
	}
	release := shortReset.Add(-15 * time.Minute)
	now = release
	e.runDue(context.Background())
	if len(e.state.Protections) != 0 {
		t.Fatal("release did not remove the protection")
	}
	stored, err := loadState(e.cfg.StatePath)
	if err != nil {
		t.Fatal(err)
	}
	if at := stored.ReleaseWatermarks[accountKey(a)]; !at.Equal(release) {
		t.Fatalf("release watermark was not persisted: %v", at)
	}

	reopened, err := New(e.cfg, backend, nil)
	if err != nil {
		t.Fatal(err)
	}
	now = release.Add(time.Second)
	reopened.now = func() time.Time { return now }
	reopened.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	stale := quotaResult{account: a, checked: release.Add(-time.Minute), passive: true,
		windows: []quota.Window{{ID: "weekly", RemainingPercent: 10, ResetAt: now.Add(72 * time.Hour)}}}
	if got := reopened.applyQuota(context.Background(), stale); got != "before_last_release" {
		t.Fatalf("stale pre-release observation after restart: %s", got)
	}
	if reopened.IsExcluded(a.ID, a.Provider, now) {
		t.Fatal("stale observation re-excluded the account after restart")
	}
}

func TestExtensionReplacesNewTriggerSnapshot(t *testing.T) {
	a := testAccount()
	e := testEngine(t, &fakeCPA{})
	now := time.Now().UTC()
	e.now = func() time.Time { return now }
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	shortReset, weeklyReset := now.Add(time.Hour), now.Add(72*time.Hour)
	if got := e.applyQuota(context.Background(), quotaResult{account: a, checked: now, windows: []quota.Window{
		{ID: "five-hour", RemainingPercent: 10, ResetAt: shortReset},
		{ID: "weekly", RemainingPercent: 80, ResetAt: weeklyReset},
	}}); got != "excluded" {
		t.Fatalf("initial exclusion: %s", got)
	}
	now = now.Add(time.Second)
	if got := e.applyQuota(context.Background(), quotaResult{account: a, checked: now, passive: true,
		windows: []quota.Window{{ID: "weekly", RemainingPercent: 10, ResetAt: weeklyReset}}}); got != "exclusion_extended" {
		t.Fatalf("extension: %s", got)
	}
	record := e.state.Protections[accountKey(a)]
	for _, window := range record.Windows {
		if window.ID == "weekly" && window.RemainingPercent != 10 {
			t.Fatalf("extension kept the old non-trigger snapshot: %+v", record.Windows)
		}
	}
	e.publish(true)
	for _, window := range e.Snapshot().Accounts[0].TriggerWindows {
		if window.ID == "weekly" && window.RemainingPercent != 10 {
			t.Fatalf("trigger windows kept the old snapshot: %+v", e.Snapshot().Accounts[0].TriggerWindows)
		}
	}
}

func TestBlankAuthIndexRoundTripsAndSkipsPolling(t *testing.T) {
	a := testAccount()
	a.AuthIndex = ""
	e := testEngine(t, &fakeCPA{})
	now := time.Now().UTC()
	e.now = func() time.Time { return now }
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	if reason, _ := e.pollSkipReason(a, now); reason != skipIdentity {
		t.Fatalf("blank auth index should be skipped as missing identity, got %q", reason)
	}
	observed := a
	observed.AuthIndex = "usage-index"
	if got := e.applyQuota(context.Background(), quotaResult{account: observed, checked: now, passive: true,
		windows: []quota.Window{{ID: "five-hour", RemainingPercent: 10, ResetAt: now.Add(time.Hour)}}}); got != "excluded" {
		t.Fatalf("passive exclusion with inventory metadata: %s", got)
	}
	if got := e.state.Protections[accountKey(a)].AuthIndex; got != "" {
		t.Fatalf("test did not exercise blank auth-index persistence: %q", got)
	}
	if _, err := loadState(e.cfg.StatePath); err != nil {
		t.Fatalf("writer produced state its loader rejects: %v", err)
	}
}

func TestLegacyEqualDeadlineDedupeIsDeterministic(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	release := now.Add(time.Hour)
	raw := fmt.Sprintf(`{"version":2,"protections":{
		"codex:legacy:old":{"id":"legacy","auth_index":"old","provider":"codex","name":"old","excluded_at":%q,"release_at":%q,"last_checked":%q,"reasons":["short"]},
		"codex:legacy:new":{"id":"legacy","auth_index":"new","provider":"codex","name":"new","excluded_at":%q,"release_at":%q,"last_checked":%q,"reasons":["weekly"]}
	}}`, now.Add(-time.Hour).Format(time.RFC3339Nano), release.Format(time.RFC3339Nano), now.Add(-time.Minute).Format(time.RFC3339Nano),
		now.Add(-time.Hour).Format(time.RFC3339Nano), release.Format(time.RFC3339Nano), now.Format(time.RFC3339Nano))
	key := accountKey(quota.Account{ID: "legacy", Provider: "codex"})
	for i := 0; i < 20; i++ {
		path := filepath.Join(t.TempDir(), "state.json")
		if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
		stored, err := loadState(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := stored.Protections[key].AuthIndex; got != "new" {
			t.Fatalf("equal-deadline dedupe depended on map order: %q", got)
		}
	}
}

func TestReenabledAccountRestoresPreviousStatus(t *testing.T) {
	a := testAccount()
	e := testEngine(t, &fakeCPA{})
	now := time.Now().UTC()
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	key := accountKey(a)
	row := e.rows[key]
	row.Status, row.Error, row.QuotaCheckIssue = "error", "lookup failed", issueLookupFailed
	e.rows[key] = row
	a.Disabled = true
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	a.Disabled = false
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	if got := e.rows[key].Status; got != "error" {
		t.Fatalf("re-enabled account kept a stale disabled label: %q", got)
	}
}
