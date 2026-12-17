package guard

import (
	"context"
	"testing"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

func TestMixedObservationsPreferNewerWindows(t *testing.T) {
	a := testAccount()
	e := testEngine(t, &fakeCPA{})
	now := time.Now().UTC()
	e.now = func() time.Time { return now }
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now.Add(-time.Minute)})
	short, weekly := now.Add(time.Hour), now.Add(72*time.Hour)
	apply := func(age time.Duration, passive bool, windows ...quota.Window) {
		e.applyQuota(context.Background(), quotaResult{account: a, windows: windows, checked: now.Add(-age), passive: passive})
	}
	apply(time.Second, true, quota.Window{ID: "five-hour", RemainingPercent: 20, ResetAt: short})
	// A slow poll arrives after the header. Its older five-hour window must
	// not trigger protection, but its separately reported weekly quota is useful.
	apply(10*time.Second, false,
		quota.Window{ID: "five-hour", RemainingPercent: 0, ResetAt: short},
		quota.Window{ID: "weekly", RemainingPercent: 25, ResetAt: weekly})
	if e.IsExcluded(a.ID, a.Provider, now) {
		t.Fatal("old polled value displaced exactly 20% from response headers")
	}
	windows := e.rows[accountKey(a)].Windows
	if len(windows) != 2 || windows[0].RemainingPercent != 20 || windows[0].Source != sourceResponse || windows[1].Source != sourcePoll {
		t.Fatalf("wrong merged quota: %+v", windows)
	}
	apply(0, true,
		quota.Window{ID: "five-hour", RemainingPercent: 19, ResetAt: short},
		quota.Window{ID: "weekly", RemainingPercent: 10, ResetAt: weekly})
	p := e.state.Protections[accountKey(a)]
	if len(p.Reasons) != 2 || !p.ReleaseAt.Equal(weekly.Add(-2*time.Hour)) || !e.IsExcluded(a.ID, a.Provider, now) {
		t.Fatalf("response headers should protect until the latest low-window reset: %+v", p)
	}
}

func TestInvalidAndDelayedObservationsCannotExclude(t *testing.T) {
	a := testAccount()
	c := &fakeCPA{}
	e := testEngine(t, c)
	now := time.Now().UTC()
	e.now = func() time.Time { return now }
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	apply := func(account quota.Account, checked, reset time.Time) {
		sample := lowQuota(account, checked, reset)
		sample.passive = true
		e.applyQuota(context.Background(), sample)
	}
	other := a
	other.ID = "other.json"
	apply(other, now, now.Add(time.Hour))
	apply(a, now.Add(-quota.PassiveMaxAge), now.Add(time.Hour))
	apply(a, now, time.Time{})
	a.Disabled = true
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	apply(a, now, now.Add(time.Hour))
	if e.IsExcluded(a.ID, a.Provider, now) {
		t.Fatal("nonmatching identity, stale timestamp, missing reset, or disabled state caused protection")
	}
	a.Disabled = false
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	reset := now.Add(time.Minute)
	apply(a, now, reset)
	if !e.IsExcluded(a.ID, a.Provider, reset.Add(-time.Nanosecond)) || e.IsExcluded(a.ID, a.Provider, reset) {
		t.Fatal("passive exclusion did not end at the exact reset")
	}
	now = reset.Add(time.Second)
	e.runDue(context.Background())
	// A post-reset poll can list the account while a pre-reset stream is
	// still finishing. Its otherwise valid long window cannot undo release.
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	apply(a, reset.Add(-time.Second), now.Add(time.Hour))
	if e.IsExcluded(a.ID, a.Provider, now) || c.fetchCalls.Load() != 0 {
		t.Fatal("release required a read or an old observation reapplied protection")
	}
	apply(a, now, now.Add(time.Hour))
	if !e.IsExcluded(a.ID, a.Provider, now) {
		t.Fatal("a fresh observation after reset should be able to start protection")
	}
}

func TestOldResponseDoesNotOverrideNewPoll(t *testing.T) {
	a := testAccount()
	e := testEngine(t, &fakeCPA{})
	now := time.Now().UTC()
	e.now = func() time.Time { return now }
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	short := now.Add(time.Hour)
	e.applyQuota(context.Background(), quotaResult{account: a, checked: now, windows: []quota.Window{{ID: "five-hour", RemainingPercent: 75, ResetAt: short}}})
	e.applyQuota(context.Background(), quotaResult{account: a, checked: now.Add(-time.Second), passive: true, windows: []quota.Window{{ID: "five-hour", RemainingPercent: 0, ResetAt: short}}})
	if e.IsExcluded(a.ID, a.Provider, now) || e.rows[accountKey(a)].Windows[0].RemainingPercent != 75 {
		t.Fatal("an older response displaced a newer polled measurement")
	}
}
