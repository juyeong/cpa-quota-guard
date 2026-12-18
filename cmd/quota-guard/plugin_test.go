package main

import (
	"bytes"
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

type fixtureHost struct{}

func (fixtureHost) Call(method string, _ json.RawMessage) (json.RawMessage, error) {
	if method != "host.auth.list" {
		return nil, fmt.Errorf("unexpected callback %s", method)
	}
	return json.RawMessage(`{"files":[]}`), nil
}

func invoke(t *testing.T, p *plugin, method string, request, result any) {
	t.Helper()
	payload, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	body, rpcErr := p.call(method, payload)
	if rpcErr != nil {
		t.Fatalf("%s: %+v", method, rpcErr)
	}
	var env envelope
	if err := json.Unmarshal(body, &env); err != nil || !env.OK {
		t.Fatalf("%s: invalid response %s (%v)", method, body, err)
	}
	if result != nil {
		if err := json.Unmarshal(env.Result, result); err != nil {
			t.Fatal(err)
		}
	}
}

func TestConfig(t *testing.T) {
	cfg, err := parseConfig([]byte("enabled: true\npriority: 1\n"))
	wantStatePath, pathErr := filepath.Abs("plugins/quota-guard-state.json")
	if pathErr != nil {
		t.Fatal(pathErr)
	}
	if err != nil || !cfg.Guard.Enabled || cfg.Guard.ThresholdPercent != 20 || cfg.Guard.PollInterval != 5*time.Minute || cfg.Guard.RequestTimeout != 20*time.Second || cfg.Guard.StatePath != wantStatePath {
		t.Fatalf("defaults: %+v, %v", cfg, err)
	}
	cfg, err = parseConfig(nil)
	if err != nil || cfg.Guard.Enabled {
		t.Fatalf("expected explicit opt-in: %+v, %v", cfg, err)
	}
	for raw, want := range map[string]int{"threshold_percent: 1": 1, "threshold_percent: 33": 33, "threshold_percent: 100": 100, "threshold_percent: null": 20} {
		cfg, err := parseConfig([]byte(raw))
		if err != nil || cfg.Guard.ThresholdPercent != want {
			t.Errorf("%q: threshold = %d, want %d (error: %v)", raw, cfg.Guard.ThresholdPercent, want, err)
		}
	}
	for _, raw := range []string{"state_path: ' '", "poll_interval_seconds: 59", "poll_interval_seconds: 60.5", "poll_interval_seconds: 9223372036854775807", "request_timeout_seconds: -1", "request_timeout_seconds: 1.5",
		"threshold_percent: 0", "threshold_percent: -1", "threshold_percent: 101", "threshold_percent: 20.5", "threshold_percent: '20'", "threshold_percent: false"} {
		if _, err := parseConfig([]byte(raw)); err == nil || strings.Contains(err.Error(), raw) {
			t.Errorf("expected safe validation error for %q, got %v", raw, err)
		}
	}
}

func TestLifecycleNegotiatesHostSchema(t *testing.T) {
	for _, tc := range []struct{ host, want uint32 }{
		{0, 0}, {9, 0}, {10, 10}, {11, 11}, {12, 12}, {13, 13}, {14, 13},
	} {
		t.Run(fmt.Sprint(tc.host), func(t *testing.T) {
			p := &plugin{host: fixtureHost{}}
			t.Cleanup(p.shutdown)
			req := lifecycleRequest{SchemaVersion: tc.host}
			if tc.want == 0 {
				// A valid enabled config must not start a worker on an unverified host.
				req.ConfigYAML = []byte(fmt.Sprintf("enabled: true\nstate_path: %q\n", filepath.Join(t.TempDir(), "state.json")))
				raw, _ := json.Marshal(req)
				if _, err := p.call(methodRegister, raw); err == nil || err.Code != "unsupported_schema" || p.configured || p.active.Load() != nil {
					t.Fatalf("unsupported host accepted: %v", err)
				}
				return
			}
			for _, method := range []string{methodRegister, methodReconfigure} {
				var reg registration
				invoke(t, p, method, req, &reg)
				if reg.SchemaVersion != tc.want || reg.Capabilities != (capabilities{ManagementAPI: true, Scheduler: true, SchedulerAcrossPriorities: true, UsagePlugin: true}) || len(reg.Metadata.ConfigFields) != 3 {
					t.Fatalf("%s: wrong registration: %+v", method, reg)
				}
			}
		})
	}
}

func TestLifecycleAndManagementRoutes(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	req := lifecycleRequest{SchemaVersion: 13, ConfigYAML: []byte(fmt.Sprintf("enabled: true\nstate_path: %q\n", state))}
	p := &plugin{host: fixtureHost{}}
	t.Cleanup(p.shutdown)
	var reg registration
	invoke(t, p, methodRegister, req, &reg)
	if reg.SchemaVersion != 13 || !reg.Capabilities.ManagementAPI || !reg.Capabilities.Scheduler || !reg.Capabilities.SchedulerAcrossPriorities || !reg.Capabilities.UsagePlugin || reg.Metadata.Name == "" || reg.Metadata.Version == "" || reg.Metadata.Author == "" || reg.Metadata.GitHubRepository == "" {
		t.Fatalf("invalid registration: %+v", reg)
	}
	fields := make(map[string]configField)
	for _, field := range reg.Metadata.ConfigFields {
		if strings.HasPrefix(field.Name, "management_") {
			t.Fatalf("unexpected credential option: %s", field.Name)
		}
		fields[field.Name] = field
	}
	wantFields := map[string]struct {
		value float64
		hints []string
	}{
		"threshold_percent":       {20, []string{"Default: 20%.", "whole number from 1 to 100", "Scheduled releases stay unchanged."}},
		"poll_interval_seconds":   {300, []string{"Default: 300 seconds.", "at least 60 seconds"}},
		"request_timeout_seconds": {20, []string{"Default: 20 seconds.", "account discovery", "each complete account quota check", "at least 1 second"}},
	}
	if len(fields) != len(wantFields) {
		t.Fatalf("unexpected visual settings: %+v", fields)
	}
	for name, want := range wantFields {
		f := fields[name]
		if f.Type != "integer" || f.Default != want.value || !strings.HasPrefix(f.Description, want.hints[0]) {
			t.Fatalf("unexpected %s setting: %+v", name, f)
		}
		for _, hint := range want.hints[1:] {
			if !strings.Contains(f.Description, hint) {
				t.Errorf("%s description missing %q: %s", name, hint, f.Description)
			}
		}
	}
	w := p.worker
	if w == nil || p.active.Load() == nil {
		t.Fatal("worker should start without management registration or authentication")
	}
	var routeData struct {
		Routes    []json.RawMessage
		Resources []resourceRoute
	}
	invoke(t, p, methodManagementRegister, struct{}{}, &routeData)
	wantRoutes := []managementRoute{
		{http.MethodGet, dashboardPath}, {http.MethodGet, statusPath}, {http.MethodGet, policyPath},
		{http.MethodPut, policyPath}, {http.MethodPost, evaluatePath},
	}
	if len(routeData.Routes) != len(wantRoutes) {
		t.Fatalf("unexpected authenticated routes: %s", routeData.Routes)
	}
	for i, want := range wantRoutes {
		var route map[string]string
		if err := json.Unmarshal(routeData.Routes[i], &route); err != nil || len(route) != 2 || route["Method"] != want.Method || route["Path"] != want.Path {
			t.Fatalf("route %s must stay private: %s", want.Path, routeData.Routes[i])
		}
	}
	wantAssets := []string{pagePath, pageScriptPath}
	if pageBundle != nil {
		wantAssets = []string{pagePath, pageAppPath, pageStylePath}
	}
	if len(routeData.Resources) != len(wantAssets) || routeData.Resources[0].Menu != "Quota Guard" {
		t.Fatalf("unexpected resource list: %+v", routeData.Resources)
	}
	for i, path := range wantAssets {
		if r := routeData.Resources[i]; r.Path != path || (i > 0 && r.Menu != "") {
			t.Fatalf("only the shell and static assets should be public: %+v", routeData.Resources)
		}
	}
	invoke(t, p, methodReconfigure, req, nil)
	if p.worker != w {
		t.Fatal("unchanged configuration restarted worker")
	}
	bad, _ := json.Marshal(lifecycleRequest{SchemaVersion: 13, ConfigYAML: []byte("poll_interval_seconds: 10\n")})
	if _, err := p.call(methodReconfigure, bad); err == nil || p.worker != w {
		t.Fatal("invalid config replaced the worker")
	}
	var resp managementResponse
	invoke(t, p, methodManagementHandle, managementRequest{Method: http.MethodGet, Path: managementPrefix + statusPath}, &resp)
	if resp.StatusCode != http.StatusOK || !json.Valid(resp.Body) || resp.Headers.Get("Cache-Control") != "no-store" || strings.Contains(string(resp.Body), "management_base_url") {
		t.Fatalf("unexpected status: %d %s", resp.StatusCode, resp.Body)
	}
	for _, path := range []string{"/status", "/dashboard", "/policy", "/evaluate"} {
		invoke(t, p, methodManagementHandle, managementRequest{Method: http.MethodGet, Path: resourcePrefix + path}, &resp)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("%s exposed as a public resource", path)
		}
	}
	invoke(t, p, methodQuiesce, struct{}{}, nil)
	select {
	case <-w.done:
	default:
		t.Fatal("quiesce did not join worker")
	}
	invoke(t, p, methodManagementRegister, struct{}{}, nil)
	if p.worker != nil || p.active.Load() != nil {
		t.Fatal("management registration restarted quiesced worker")
	}
	invoke(t, p, methodReconfigure, req, nil)
	if p.worker == nil || p.worker == w || p.active.Load() == nil {
		t.Fatal("reconfigure did not resume the worker")
	}
	invoke(t, p, methodShutdown, struct{}{}, nil)
	if p.worker != nil || p.engine != nil || p.active.Load() != nil {
		t.Fatal("shutdown left active state")
	}
	payload, _ := json.Marshal(req)
	if _, err := p.call(methodReconfigure, payload); err == nil {
		t.Fatal("plugin restarted after shutdown")
	}
}

func TestEmbeddedPluginPagesBundle(t *testing.T) {
	if pageBundle == nil {
		if os.Getenv("REQUIRE_PLUGIN_PAGES_BUNDLE") != "1" {
			t.Skip("Plugin Pages bundle is not built in this checkout")
		}
		t.Fatal("Plugin Pages bundle is missing; run npm --prefix web run build before packaging")
	}
	for name, content := range map[string][]byte{
		"index.html": pageBundle.html,
		"app.js":     pageBundle.script,
		"app.css":    pageBundle.style,
	} {
		if len(content) == 0 {
			t.Errorf("embedded Plugin Pages asset %s is empty", name)
		}
	}
	if !bytes.Contains(pageBundle.script, []byte("Policy")) || !bytes.Contains(pageBundle.script, []byte("Diagnostics")) {
		t.Fatal("embedded Plugin Pages script does not contain the Policy and Diagnostics tabs")
	}
}

func TestDashboardAccountStatusLabels(t *testing.T) {
	for _, tc := range []struct{ status, issue, label string }{
		{"active", "", "Not excluded"},
		{"excluded", "lookup_failed", "Excluded"},
		{"manual_disabled", "", "Disabled in CPA"},
		{"error", "lookup_failed", "Lookup failed"},
		{"error", "no_quota_reading", "No quota reading"},
		{"unmeasured", "no_quota_reading", "No quota reading"},
		{"error", "", "Quota error"},
	} {
		if got := accountStatusLabel(guard.AccountStatus{Status: tc.status, QuotaCheckIssue: tc.issue}); got != tc.label {
			t.Errorf("status %q with issue %q: got %q, want %q", tc.status, tc.issue, got, tc.label)
		}
	}
}

func TestSchedulerOnlyReturnsCandidateExclusions(t *testing.T) {
	state := filepath.Join(t.TempDir(), "state.json")
	at := time.Now().UTC()
	err := os.WriteFile(state, []byte(fmt.Sprintf(`{"version":2,"protections":{"codex:protected:index":{"id":"protected","auth_index":"index","provider":"codex","name":"<unsafe>","excluded_at":%q,"release_at":%q,"last_checked":%q,"reasons":["short"]},"codex:expired:index2":{"id":"expired","auth_index":"index2","provider":"codex","name":"expired","excluded_at":%q,"release_at":%q}}}`, at.Add(-time.Minute).Format(time.RFC3339), at.Add(time.Hour).Format(time.RFC3339), at.Format(time.RFC3339), at.Add(-time.Hour).Format(time.RFC3339), at.Add(-time.Minute).Format(time.RFC3339))), 0600)
	if err != nil {
		t.Fatal(err)
	}
	p := &plugin{host: fixtureHost{}}
	t.Cleanup(p.shutdown)
	invoke(t, p, methodRegister, lifecycleRequest{SchemaVersion: 13, ConfigYAML: []byte(fmt.Sprintf("enabled: true\nstate_path: %q\n", state))}, nil)
	var result schedulerPickResponse
	invoke(t, p, methodSchedulerPick, json.RawMessage(`{"Candidates":[{"ID":"protected","Provider":"codex","Priority":20},{"ID":"healthy","Provider":"codex","Priority":1},{"ID":"expired","Provider":"codex","Priority":20},{"ID":"protected","Provider":"claude"}]}`), &result)
	if result.Handled || len(result.ExcludeCandidates) != 1 || result.ExcludeCandidates[0] != "protected" {
		t.Fatalf("unexpected selection response: %+v", result)
	}
	invoke(t, p, methodSchedulerPick, json.RawMessage(`{"Candidates":[{"ID":"protected","Provider":"codex"}]}`), &result)
	if result.Handled || len(result.ExcludeCandidates) != 1 {
		t.Fatal("all protected candidates must still be excluded")
	}
	invoke(t, p, methodReconfigure, lifecycleRequest{SchemaVersion: 13, ConfigYAML: []byte(fmt.Sprintf("enabled: true\nstate_path: %q\nthreshold_percent: 10\n", state))}, nil)
	invoke(t, p, methodSchedulerPick, json.RawMessage(`{"Candidates":[{"ID":"protected","Provider":"codex"}]}`), &result)
	if result.Handled || len(result.ExcludeCandidates) != 1 || result.ExcludeCandidates[0] != "protected" {
		t.Fatal("changing the threshold removed an existing exclusion")
	}
	var resp managementResponse
	invoke(t, p, methodManagementHandle, managementRequest{Method: http.MethodGet, Path: managementPrefix + statusPath}, &resp)
	var status struct {
		Threshold int `json:"threshold_percent"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(resp.Body, &status) != nil || status.Threshold != 10 {
		t.Fatalf("wrong threshold in status: %s", resp.Body)
	}
	invoke(t, p, methodManagementHandle, managementRequest{Method: http.MethodGet, Path: managementPrefix + dashboardPath}, &resp)
	html := string(resp.Body)
	for _, text := range []string{"Last poll started", "Last checked", "Excluded at", "Scheduled release", "&lt;unsafe&gt;", "1 excluded", "0 disabled in CPA", "<dt>Default threshold</dt><dd>10%</dd>", "Auth ID: <code>protected</code>"} {
		if !strings.Contains(html, text) {
			t.Errorf("dashboard missing %q", text)
		}
	}
	if resp.Headers.Get("Content-Security-Policy") != privateCSP {
		t.Fatal("direct dashboard must not be embeddable")
	}
	type asset struct {
		path, contentType, policy string
		body                      []byte
	}
	assets := []asset{{pagePath, "text/html; charset=utf-8", pageCSP, pageHTML}, {pageScriptPath, "text/javascript; charset=utf-8", privateCSP, pageScript}}
	if pageBundle != nil {
		assets = []asset{
			{pagePath, "text/html; charset=utf-8", pageCSP, pageBundle.html},
			{pageAppPath, "text/javascript; charset=utf-8", privateCSP, pageBundle.script},
			{pageStylePath, "text/css; charset=utf-8", privateCSP, pageBundle.style},
		}
	}
	for _, tc := range assets {
		invoke(t, p, methodManagementHandle, managementRequest{Method: http.MethodGet, Path: resourcePrefix + tc.path}, &resp)
		if tc.path == pagePath && !strings.Contains(resp.Headers.Get("Content-Security-Policy"), "style-src 'self' ") {
			t.Fatal("the Plugin Pages CSP must allow the bundled same-origin stylesheet")
		}
		if resp.StatusCode != http.StatusOK || string(resp.Body) != string(tc.body) ||
			resp.Headers.Get("Cache-Control") != "no-store" || resp.Headers.Get("Content-Type") != tc.contentType ||
			resp.Headers.Get("Content-Security-Policy") != tc.policy {
			t.Fatalf("unexpected resource response for %s: %d %v", tc.path, resp.StatusCode, resp.Headers)
		}
		for _, secret := range []string{"<unsafe>", "&lt;unsafe&gt;", "codex:protected:index", state} {
			if strings.Contains(string(resp.Body), secret) {
				t.Errorf("resource %s exposed live state %q", tc.path, secret)
			}
		}
		invoke(t, p, methodManagementHandle, managementRequest{Method: http.MethodPost, Path: resourcePrefix + tc.path}, &resp)
		if resp.StatusCode != http.StatusNotFound {
			t.Fatalf("resource %s accepted POST", tc.path)
		}
	}
}
