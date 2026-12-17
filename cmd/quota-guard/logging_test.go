package main

import (
	"strings"
	"testing"
)

func TestFormatLogMessageUsesCPAAuthStyle(t *testing.T) {
	got := formatLogMessage("account_excluded", "Account excluded from CPA routing because remaining quota is below the threshold.", map[string]string{
		"auth": "codex-example@example.invalid-plus.json", "provider": "codex", "threshold_percent": "20",
	})
	want := "quota-guard: Account excluded from CPA routing because remaining quota is below the threshold | auth=codex-example@example.invalid-plus.json provider=codex event=account_excluded threshold_percent=20"
	if got != want {
		t.Fatalf("log = %q, want %q", got, want)
	}
}

func TestFormatLogMessageOrdersOtherEvents(t *testing.T) {
	for _, tc := range []struct {
		event, message, want string
		fields               map[string]string
	}{
		{"quota_lookup_failed", "Quota lookup failed.", "quota-guard: Quota lookup failed | auth=late.json provider=codex event=quota_lookup_failed poll_id=abc reason=upstream_http http_status=429",
			map[string]string{"http_status": "429", "auth": "late.json", "reason": "upstream_http", "provider": "codex", "poll_id": "abc"}},
		{"poll_completed", "Quota poll completed.", "quota-guard: Quota poll completed | event=poll_completed poll_id=abc outcome=completed checked=4 measured=3 failed=1 elapsed_ms=220",
			map[string]string{"elapsed_ms": "220", "failed": "1", "checked": "4", "poll_id": "abc", "measured": "3", "outcome": "completed"}},
		{"state_load_failed", "Protection could not start.", "quota-guard: Protection could not start | event=state_load_failed", nil},
	} {
		if got := formatLogMessage(tc.event, tc.message, tc.fields); got != tc.want {
			t.Errorf("%s: log = %q, want %q", tc.event, got, tc.want)
		}
	}
}

func TestFormatLogMessageQuotesUnusualAuthIDs(t *testing.T) {
	got := formatLogMessage("quota_lookup_failed", "Quota lookup failed.", map[string]string{
		"auth": "an account\nforged=event\r\t\x1b.json", "provider": "codex",
	})
	if strings.ContainsAny(got, "\n\r\t\x1b") || !strings.Contains(got, `auth="an account\nforged=event\r\t\x1b.json" provider=codex`) {
		t.Fatalf("auth ID was not escaped: %q", got)
	}
}
