package guard

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

type testLog struct {
	level, event, message string
	fields                map[string]string
}

func loggedEngine(t *testing.T) (*Engine, quota.Account, *time.Time, *[]testLog) {
	t.Helper()
	var logs []testLog
	cfg := DefaultConfig()
	cfg.StatePath = filepath.Join(t.TempDir(), "state.json")
	e, err := New(cfg, &fakeCPA{}, func(level, event, message string, fields map[string]string) {
		logs = append(logs, testLog{level, event, message, fields})
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	e.now = func() time.Time { return now }
	a := quota.Account{ID: "private@example.invalid.json", AuthIndex: "private-index", Name: "Secret account name", Provider: "codex"}
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: now})
	return e, a, &now, &logs
}

func TestProtectionLogsReflectRoutingTransitions(t *testing.T) {
	e, a, now, logs := loggedEngine(t)
	ctx := context.Background()
	reset := now.Add(time.Minute)
	sample := lowQuota(a, *now, reset)
	sample.windows[0].RemainingPercent = 20
	e.applyQuota(ctx, sample)
	if len(*logs) != 0 {
		t.Fatalf("normal quota emitted logs: %+v", *logs)
	}
	*now = now.Add(time.Second)
	sample.checked = *now
	sample.windows[0].RemainingPercent = 19
	sample.windows[0].ID = "private-upstream-name@example.invalid"
	e.applyQuota(ctx, sample)
	e.applyQuota(ctx, sample)
	if len(*logs) != 1 || !e.IsExcluded(a.ID, a.Provider, *now) {
		t.Fatalf("expected one successful exclusion: %+v", *logs)
	}
	event := (*logs)[0]
	if event.level != "info" || event.event != "account_excluded" || !strings.Contains(event.message, "excluded from CPA routing") || event.fields["threshold_percent"] != "20" || event.fields["release_at"] != reset.Format(time.RFC3339Nano) || !strings.HasSuffix(event.fields["windows"], ":19%:poll") || event.fields["auth"] != a.ID {
		t.Fatalf("wrong exclusion log: %+v", event)
	}
	e.publish(true)
	accounts := e.Snapshot().Accounts
	if len(accounts) != 1 || accounts[0].Name != a.Name || accounts[0].ID != event.fields["auth"] {
		t.Fatalf("status does not match the auth ID in the log: %+v", accounts)
	}
	for key, value := range event.fields {
		if key != "auth" && (strings.Contains(value, "private") || strings.Contains(value, a.Name)) {
			t.Fatalf("account information leaked: %+v", event)
		}
	}
	*now = reset
	e.runDue(ctx)
	e.runDue(ctx)
	if len(*logs) != 2 || (*logs)[1].event != "exclusion_expired" || (*logs)[1].fields["auth"] != event.fields["auth"] || e.IsExcluded(a.ID, a.Provider, *now) {
		t.Fatalf("missing or repeated expiry: %+v", *logs)
	}
}

func TestFailureAndDecisionLogsAvoidRawErrorsAndDuplicates(t *testing.T) {
	e, a, now, logs := loggedEngine(t)
	ctx := context.Background()
	for range 2 {
		e.applyAccounts(pollEvent{started: *now, failure: context.DeadlineExceeded, pollID: "test-poll"})
		e.applyQuota(ctx, quotaResult{account: a, checked: *now, failure: quota.UpstreamHTTPError{StatusCode: 429}})
	}
	if len(*logs) != 2 || (*logs)[0].fields["reason"] != "timeout" || (*logs)[0].fields["poll_id"] != "test-poll" || (*logs)[0].fields["auth"] != "" || (*logs)[1].fields["http_status"] != "429" || (*logs)[1].level != "warn" {
		t.Fatalf("wrong warnings: %+v", *logs)
	}
	for range 2 {
		sample := lowQuota(a, now.Add(-quota.PassiveMaxAge), now.Add(time.Hour))
		sample.passive = true
		e.applyQuota(ctx, sample)
	}
	if len(*logs) != 3 || (*logs)[2].level != "debug" || (*logs)[2].fields["reason"] != "outside_observation_age_limit" {
		t.Fatalf("wrong decision diagnostics: %+v", *logs)
	}
	e.applyQuota(ctx, quotaResult{account: a, checked: *now, failure: errors.New("private response body and token")})
	if entry := (*logs)[3]; strings.Contains(entry.message, "private") || entry.fields["reason"] != "lookup_failed" {
		t.Fatalf("error was not sanitized: %+v", entry)
	}
	// An unsupported result must not emit a warning or count as recovery.
	e.applyQuota(ctx, quotaResult{account: a, checked: *now, failure: quota.ErrUnsupported})
	if len(*logs) != 4 {
		t.Fatalf("unexpected unsupported-source warning: %+v", *logs)
	}
	sample := lowQuota(a, *now, time.Time{})
	sample.windows[0].RemainingPercent = 40
	e.applyQuota(ctx, sample)
	e.applyQuota(ctx, sample)
	if len(*logs) != 5 || (*logs)[4].event != "quota_lookup_recovered" || (*logs)[4].level != "info" {
		t.Fatalf("expected one recovery after a valid measurement: %+v", *logs)
	}
}

func TestPollDiagnosticsConnectChecksAndSummary(t *testing.T) {
	e, a, now, logs := loggedEngine(t)
	round := newPollLog(pollEvent{started: *now, accounts: make([]quota.Account, 5)})
	reset := now.Add(3 * time.Hour)
	for _, tc := range []struct {
		windows []quota.Window
		failure error
		want    string
	}{
		{[]quota.Window{{ID: "weekly", RemainingPercent: 20, ResetAt: reset}}, nil, "at_threshold"},
		{[]quota.Window{{ID: "weekly", RemainingPercent: 5}}, nil, "missing_future_reset"},
		{nil, quota.ErrUnsupported, "unsupported_source"},
		{nil, quota.ErrMissingToken, "lookup_failed"},
		{[]quota.Window{{ID: "weekly", RemainingPercent: 5, ResetAt: reset}}, nil, "excluded"},
	} {
		*now = now.Add(time.Second)
		r := quotaResult{account: a, windows: tc.windows, checked: *now, failure: tc.failure, elapsed: 3 * time.Millisecond, pollID: round.id}
		decision := e.applyQuota(context.Background(), r)
		if decision != tc.want {
			t.Fatalf("decision = %q, want %q", decision, tc.want)
		}
		e.logQuotaCheck(round, r, decision)
		entry := (*logs)[len(*logs)-1]
		if entry.event != "quota_check_completed" || entry.level != "debug" || entry.fields["poll_id"] != round.id || entry.fields["decision"] != decision || entry.fields["elapsed_ms"] != "3" || entry.fields["auth"] != a.ID {
			t.Fatalf("wrong account check log: %+v", entry)
		}
		if tc.failure == nil && (!strings.HasPrefix(entry.fields["windows"], "weekly:") || !strings.Contains(entry.fields["windows"], "%") || (decision != "missing_future_reset" && !strings.Contains(entry.fields["windows"], "@"+reset.Format(time.RFC3339Nano)))) {
			t.Fatalf("missing measurement details: %+v", entry)
		}
	}
	e.logPollCompleted(round)
	entry := (*logs)[len(*logs)-1]
	for k, want := range map[string]string{"poll_id": round.id, "outcome": "completed", "discovered": "5", "checked": "5", "measured": "3", "unsupported": "1", "failed": "1", "unmeasured": "0", "new_exclusions": "1", "elapsed_ms": "5000"} {
		if entry.event != "poll_completed" || entry.level != "debug" || entry.fields[k] != want {
			t.Fatalf("wrong poll summary field %s: %+v, want %q", k, entry, want)
		}
	}
}

func TestDiscoveryFailurePollSummary(t *testing.T) {
	e, _, now, logs := loggedEngine(t)
	round := newPollLog(pollEvent{started: *now, failure: context.DeadlineExceeded})
	e.logPollCompleted(round)
	if len(*logs) != 1 {
		t.Fatalf("expected one poll summary: %+v", *logs)
	}
	entry := (*logs)[0]
	if entry.level != "debug" || entry.event != "poll_completed" || entry.message != "Quota poll stopped because account discovery failed." ||
		entry.fields["outcome"] != "discovery_failed" || entry.fields["reason"] != "timeout" {
		t.Fatalf("wrong discovery failure summary: %+v", entry)
	}
}

func TestGrokQuotaOutcomesAreDistinguishable(t *testing.T) {
	e, a, now, logs := loggedEngine(t)
	a.Provider = "xai"
	e.applyAccounts(pollEvent{accounts: []quota.Account{a}, started: *now})
	round := newPollLog(pollEvent{started: *now})
	for _, tc := range []struct {
		failure                           error
		status, decision, outcome, reason string
		issue                             string
	}{
		{quota.UpstreamHTTPError{StatusCode: 403}, "error", "lookup_failed", "failed", "upstream_http", issueLookupFailed},
		{quota.ErrXAINoWeeklyQuota, "unmeasured", "xai_no_weekly_quota", "unmeasured", "xai_no_weekly_quota", issueNoQuotaReading},
		{quota.ErrXAIAPIKey, "unsupported", "xai_api_key", "unsupported", "xai_api_key", ""},
		{quota.ErrUnsupported, "unmeasured", "unsupported_source", "unsupported", "unsupported_source", ""},
	} {
		result := quotaResult{account: a, checked: *now, failure: tc.failure}
		decision := e.applyQuota(context.Background(), result)
		e.logQuotaCheck(round, result, decision)
		entry := (*logs)[len(*logs)-1]
		row := e.rows[accountKey(a)]
		if row.Status != tc.status || row.QuotaCheckIssue != tc.issue || decision != tc.decision || entry.fields["reason"] != tc.reason || entry.fields["outcome"] != tc.outcome {
			t.Fatalf("misclassified Grok quota result: %+v, %+v", row, entry)
		}
	}
}

func TestPollSkipLogsExplainUncheckedAccounts(t *testing.T) {
	e, a, now, logs := loggedEngine(t)
	reset := now.Add(time.Hour)
	e.applyQuota(context.Background(), lowQuota(a, *now, reset))
	active := a
	active.ID = "active.json"
	disabled := a
	disabled.Disabled = true
	missing := a
	missing.ID = ""
	unsupported := a
	unsupported.Provider = "unsupported"
	round := newPollLog(pollEvent{started: *now, accounts: []quota.Account{active, a, disabled, missing, unsupported}})
	for _, tc := range []struct {
		account quota.Account
		reason  string
	}{
		{active, ""}, {a, skipExcluded}, {disabled, skipDisabled}, {missing, skipIdentity}, {unsupported, skipUnsupported},
	} {
		reason, until := e.pollSkipReason(tc.account, *now)
		if reason != tc.reason {
			t.Fatalf("skip reason = %q, want %q", reason, tc.reason)
		}
		if reason == "" {
			e.logQuotaCheck(round, quotaResult{account: tc.account, failure: quota.ErrUnsupported}, "unsupported_source")
			continue
		}
		e.logQuotaSkip(round, pollSkip{account: tc.account, reason: reason, releaseAt: until})
		entry := (*logs)[len(*logs)-1]
		if entry.level != "debug" || entry.event != "quota_check_skipped" || entry.fields["auth"] != tc.account.ID || entry.fields["poll_id"] != round.id || entry.fields["reason"] != reason {
			t.Fatalf("wrong skip log: %+v", entry)
		}
		if reason == skipExcluded && entry.fields["release_at"] != reset.Format(time.RFC3339Nano) {
			t.Fatalf("missing release deadline: %+v", entry)
		}
	}
	e.logPollCompleted(round)
	entry := (*logs)[len(*logs)-1]
	for key, want := range map[string]string{"discovered": "5", "checked": "1", "skipped": "4", "unsupported": "1", "skipped_disabled": "1", "skipped_missing_identity": "1", "skipped_unsupported": "1", "skipped_excluded": "1"} {
		if got := entry.fields[key]; got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if reason, _ := e.pollSkipReason(a, reset); reason != "" {
		t.Fatalf("expired exclusion still skips quota checks: %s", reason)
	}
}

func TestExpiryLogSurvivesStateCleanupFailure(t *testing.T) {
	e, a, now, logs := loggedEngine(t)
	ctx := context.Background()
	reset := now.Add(time.Minute)
	e.applyQuota(ctx, lowQuota(a, *now, reset))
	if err := os.Remove(e.cfg.StatePath); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(e.cfg.StatePath, 0o700); err != nil {
		t.Fatal(err)
	}
	*now = reset
	e.runDue(ctx)
	e.runDue(ctx)
	if len(*logs) != 3 || (*logs)[1].level != "error" || (*logs)[1].event != "state_save_failed" || (*logs)[1].fields["operation"] != "remove_expired_exclusion" || (*logs)[1].fields["auth"] != a.ID || (*logs)[2].event != "exclusion_expired" || e.IsExcluded(a.ID, a.Provider, *now) {
		t.Fatalf("expiry should be independent of failed cleanup: %+v", *logs)
	}
}
