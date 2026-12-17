package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/guard"
)

func TestPolicyAPIValidationAndAtomicSave(t *testing.T) {
	p := &plugin{host: fixtureHost{}}
	t.Cleanup(p.shutdown)
	state := filepath.Join(t.TempDir(), "state.json")
	invoke(t, p, methodRegister, lifecycleRequest{SchemaVersion: 13, ConfigYAML: []byte(fmt.Sprintf("enabled: true\nstate_path: %q\n", state))}, nil)
	request := func(method, path, body string, want int) []byte {
		t.Helper()
		var resp managementResponse
		invoke(t, p, methodManagementHandle, managementRequest{Method: method, Path: managementPrefix + path, Body: []byte(body)}, &resp)
		if resp.StatusCode != want || resp.Headers.Get("Cache-Control") != "no-store" {
			t.Fatalf("%s %s: %d %s", method, path, resp.StatusCode, resp.Body)
		}
		return resp.Body
	}
	var start policyView
	if err := json.Unmarshal(request(http.MethodGet, policyPath, "", 200), &start); err != nil || start.Threshold != 20 || start.Revision == "" || start.Rules == nil || start.Targets == nil ||
		start.MinReleaseMinutes != 0 || start.MaxReleaseMinutes != 10080 || start.ReleaseDefaults["five_hour"] != 15 || start.ReleaseDefaults["weekly"] != 120 || start.WindowReleaseDefaults == nil {
		t.Fatalf("unexpected initial policy: %+v (%v)", start, err)
	}
	for _, rules := range []string{`null`, `[{}]`, `[{"provider":"codex","window_id":"weekly","threshold_percent":2.5}]`,
		`[{"provider":"codex","window_id":"weekly","threshold_percent":2,"typo":1}]`,
		`[{"provider":"codex","threshold_percent":2}]`, `[{"provider":"codex","account_id":"actual","threshold_percent":2}]`,
		`[{"provider":"codex","window_id":"weekly","threshold_percent":2}]`} {
		request(http.MethodPut, policyPath, fmt.Sprintf(`{"revision":%q,"rules":%s}`, start.Revision, rules), 400)
	}
	request(http.MethodPut, policyPath, `{"revision":"stale","rules":[]}`, 409)
	request(http.MethodPost, evaluatePath, `{"provider":"codex","account_id":"unknown","rules":[{"provider":"codex","threshold_percent":25}]}`, 400)
	request(http.MethodPost, evaluatePath, `{"provider":"codex","account_id":"unknown","rules":[]}`, 404)
	if _, err := os.Stat(policyFile(state)); !os.IsNotExist(err) {
		t.Fatal("invalid requests must not create a policy")
	}
	request(http.MethodPut, policyPath, fmt.Sprintf(`{"revision":%q,"rules":[]}`, start.Revision), 200)
}

func TestPolicyAPIRecoveryMessages(t *testing.T) {
	p := &plugin{host: fixtureHost{}}
	t.Cleanup(p.shutdown)
	state := filepath.Join(t.TempDir(), "state.json")
	config := lifecycleRequest{SchemaVersion: 13, ConfigYAML: []byte(fmt.Sprintf("enabled: true\nstate_path: %q\n", state))}
	policyPathOnDisk := policyFile(state)
	// Clearing a previously saved rule must commit to disk before it takes effect.
	const revision = "11111111111111111111111111111111"
	if err := os.WriteFile(policyPathOnDisk, []byte(`{"version":1,"revision":"`+revision+`","rules":[{"provider":"codex","window_id":"weekly","threshold_percent":20}]}`), 0600); err != nil {
		t.Fatal(err)
	}
	invoke(t, p, methodRegister, config, nil)
	if err := os.Remove(policyPathOnDisk); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(policyPathOnDisk, 0700); err != nil {
		t.Fatal(err)
	}
	var resp managementResponse
	invoke(t, p, methodManagementHandle, managementRequest{Method: http.MethodPut, Path: managementPrefix + policyPath,
		Body: []byte(`{"revision":"` + revision + `","rules":[]}`)}, &resp)
	var problem struct {
		Error string `json:"error"`
	}
	if resp.StatusCode != http.StatusInternalServerError || json.Unmarshal(resp.Body, &problem) != nil ||
		!strings.Contains(problem.Error, "The previous policy remains active.") || !strings.Contains(problem.Error, "<state_path>.policy.json") || p.policy.Current().Revision != revision {
		t.Fatalf("wrong save failure response: %d %s", resp.StatusCode, resp.Body)
	}

	// Restarting with that unreadable policy should expose the relevant path and recovery step.
	restarted := &plugin{host: fixtureHost{}}
	t.Cleanup(restarted.shutdown)
	invoke(t, restarted, methodRegister, config, nil)
	status := restarted.dashboard()
	if status.Running || !strings.Contains(status.Error, "<state_path>.policy.json is readable by CPA") || !strings.Contains(status.Error, "valid Quota Guard policy") {
		t.Fatalf("wrong load failure status: %+v", status.Snapshot)
	}
}

func TestPolicyTargetsPreserveUnavailableRules(t *testing.T) {
	accounts := []guard.AccountStatus{
		{ID: "restored", Provider: "codex", Windows: []guard.WindowStatus{{ID: "weekly"}}},
		{ID: "actual", Provider: "CODEx", Discovered: true, Windows: []guard.WindowStatus{{ID: "monthly"}, {ID: "primary"}, {ID: "weekly"}}},
	}
	targets := policyTargets(guard.Snapshot{Accounts: accounts})
	if len(targets) != 1 || targets[0].AccountID != "actual" || fmt.Sprint(targets[0].WindowIDs) != "[monthly weekly]" {
		t.Fatalf("unexpected targets: %+v", targets)
	}
	off, otherOff := 0, 0
	old := guard.Rule{Provider: "codex", AccountID: "restored", WindowID: "weekly", ThresholdPercent: 25, ReleaseBeforeResetMinutes: &off}
	current := guard.Policy{Rules: []guard.Rule{old}}
	old.ReleaseBeforeResetMinutes = &otherOff // Equal values, different JSON allocations.
	newRule := guard.Rule{Provider: "codex", AccountID: "actual", WindowID: "monthly", ThresholdPercent: 30}
	if err := validateRuleTargets(targets, current, guard.Policy{Rules: []guard.Rule{old, newRule}}); err != nil {
		t.Fatal(err)
	}
	otherOff = 30
	if err := validateRuleTargets(targets, current, guard.Policy{Rules: []guard.Rule{old}}); err == nil {
		t.Fatal("disconnected rules cannot be edited")
	}
	if err := validateRuleTargets(targets, current, guard.Policy{}); err != nil {
		t.Fatal("disconnected rules can be removed")
	}
}

func TestPolicyWindowReleaseDefaults(t *testing.T) {
	targets := []policyTarget{
		{Provider: "codex", AccountID: "a", WindowIDs: []string{"five-hour", "weekly", "monthly"}},
		{Provider: "codex", AccountID: "b", WindowIDs: []string{"weekly"}},
		{Provider: "xai", AccountID: "x", WindowIDs: []string{"weekly"}},
		{Provider: "antigravity", AccountID: "g", WindowIDs: []string{"b1"}, windowKinds: map[string]string{"b1": "weekly"}},
	}
	rules := []guard.Rule{{Provider: "claude", AccountID: "disconnected", WindowID: "seven-day-opus", ThresholdPercent: 25}}
	defaults := policyWindowDefaults(targets, rules)
	for _, tc := range []struct {
		provider, window string
		minutes          int
	}{
		{"codex", "five-hour", 15}, {"codex", "weekly", 120}, {"codex", "monthly", 0},
		{"xai", "weekly", 120}, {"claude", "seven-day-opus", 120}, {"antigravity", "b1", 120},
	} {
		if got, ok := defaults[tc.provider][tc.window]; !ok || got != tc.minutes {
			t.Errorf("default for %s/%s = %d (present: %t), want %d", tc.provider, tc.window, got, ok, tc.minutes)
		}
	}
}

func TestCorruptReloadDoesNotRemoveActiveProtection(t *testing.T) {
	p := &plugin{host: fixtureHost{}}
	t.Cleanup(p.shutdown)
	state := filepath.Join(t.TempDir(), "state.json")
	now := time.Now().UTC()
	until := now.Add(time.Hour)
	stored := fmt.Sprintf(`{"version":2,"protections":{"codex:protected:index":{"id":"protected","name":"protected","auth_index":"index","provider":"codex","excluded_at":%q,"release_at":%q}}}`, now.Format(time.RFC3339Nano), until.Format(time.RFC3339Nano))
	if err := os.WriteFile(state, []byte(stored), 0600); err != nil {
		t.Fatal(err)
	}
	config := func(threshold int) lifecycleRequest {
		return lifecycleRequest{SchemaVersion: 13, ConfigYAML: []byte(fmt.Sprintf("enabled: true\nstate_path: %q\nthreshold_percent: %d\n", state, threshold))}
	}
	invoke(t, p, methodRegister, config(20), nil)
	oldEngine := p.active.Load()
	for _, contents := range []string{"corrupt", `{"version":2,"protections":{}}`} {
		if err := os.WriteFile(state, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(config(30))
		if err != nil {
			t.Fatal(err)
		}
		if _, fail := p.call(methodReconfigure, wire); fail == nil || p.active.Load() != oldEngine || p.dashboard().ThresholdPercent != 20 {
			t.Fatal("bad state reload swapped out the existing filter")
		}
		if !oldEngine.IsExcluded("protected", "codex", until.Add(-time.Nanosecond)) || oldEngine.IsExcluded("protected", "codex", until) {
			t.Fatal("bad state reload disturbed the exclusion deadline")
		}
	}
}
