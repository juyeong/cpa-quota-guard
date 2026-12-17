package quota

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

var fixtureNow = time.Date(2026, 12, 12, 10, 10, 23, 0, time.FixedZone("Fixture", 9*3600))

const fixtureIndex = "fixture-index"

type requestFixture struct {
	method, url string
	body        string
	check       func(*testing.T, map[string]string, string)
	err         error
}

type fixtureCaller struct {
	t          *testing.T
	requests   []requestFixture
	credential string
	authError  error
	authReads  int
	registered string
	quotaError error
	quotaReads int
	pluginID   string
	version    string
	models     []string
}

func (c *fixtureCaller) Call(_ context.Context, index, method, endpoint string, headers map[string]string, body string) (json.RawMessage, error) {
	c.t.Helper()
	if index != fixtureIndex || len(c.requests) == 0 {
		c.t.Fatalf("unexpected quota request: %s %s", method, endpoint)
	}
	r := c.requests[0]
	c.requests = c.requests[1:]
	if method != r.method || endpoint != r.url {
		c.t.Fatalf("got request %s %s; want %s %s", method, endpoint, r.method, r.url)
	}
	if r.check != nil {
		r.check(c.t, headers, body)
	}
	return json.RawMessage(r.body), r.err
}

func (c *fixtureCaller) ReadAuth(_ context.Context, index string) (json.RawMessage, error) {
	c.t.Helper()
	if index != fixtureIndex {
		c.t.Fatal("wrong auth index for credential read")
	}
	c.authReads++
	return json.RawMessage(c.credential), c.authError
}

func (c *fixtureCaller) RegisteredQuota(_ context.Context, a Account) (json.RawMessage, error) {
	c.t.Helper()
	if a.AuthIndex != fixtureIndex || a.QuotaPluginID != c.pluginID {
		c.t.Fatal("wrong registered quota identity")
	}
	c.quotaReads++
	return json.RawMessage(c.registered), c.quotaError
}

func (c *fixtureCaller) GoogleUltraMetadata(context.Context) (string, []string, error) {
	return c.version, c.models, nil
}

func fixtureAccount(provider string) Account {
	return Account{ID: "fixture.json", Name: "fixture.json", AuthIndex: fixtureIndex, Provider: provider}
}

func checkWindows(t *testing.T, got []Window, want []Window) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("got %+v; want %+v", got, want)
	}
	for i, w := range got {
		if w.ID != want[i].ID || math.Abs(w.RemainingPercent-want[i].RemainingPercent) > 1e-9 || !w.ResetAt.Equal(want[i].ResetAt) || w.ResetAt.Location() != time.UTC {
			t.Fatalf("window %d: got %+v; want %+v (UTC)", i, w, want[i])
		}
	}
}

func ts(text string) time.Time {
	instant, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		panic(err)
	}
	return instant.UTC()
}

func assertBearer(t *testing.T, headers map[string]string, _ string) {
	t.Helper()
	if headers["Authorization"] != "Bearer $TOKEN$" {
		t.Fatal("expected CPA token substitution")
	}
}

func TestBuiltinFixtures(t *testing.T) {
	const reset = "2026-12-13T10:00:00+09:00"
	at := ts(reset)
	cases := []struct {
		name      string
		account   Account
		caller    fixtureCaller
		want      []Window
		authReads int
	}{
		{
			name:    "Codex reversals, code review, additional limits and no used inference",
			account: Account{AuthIndex: fixtureIndex, Provider: "codex", CodexIDToken: &CodexIDTokenClaims{ChatGPTAccountID: "account-fixture"}},
			caller: fixtureCaller{requests: []requestFixture{{
				method: "GET", url: "https://chatgpt.com/backend-api/wham/usage",
				body: `{
					"rate_limit":{"limit_reached":true,"primary_window":{"limit_window_seconds":604800,"used_percent":100,"reset_at":1797123600},"secondary_window":{"limitWindowSeconds":18000,"usedPercent":"12.5","resetAfterSeconds":60}},
					"codeReviewRateLimit":{"primaryWindow":{"usedPercent":0,"resetAt":"` + reset + `"},"secondaryWindow":{"resetAt":"` + reset + `"}},
					"additional_rate_limits":[{"limit_name":"Example Feature","rate_limit":{"primary_window":{"limit_window_seconds":2592000,"used_percent":22}}}]
				}`,
				check: func(t *testing.T, headers map[string]string, body string) {
					assertBearer(t, headers, body)
					if headers["Chatgpt-Account-Id"] != "account-fixture" || body != "" {
						t.Fatal("wrong Codex request")
					}
				},
			}}},
			want: []Window{
				{ID: "weekly", RemainingPercent: 0, ResetAt: time.Unix(1797123600, 0).UTC()},
				{ID: "five-hour", RemainingPercent: 87.5, ResetAt: fixtureNow.Add(time.Minute).UTC()},
				{ID: "code-review-five-hour", RemainingPercent: 100, ResetAt: at},
				{ID: "additional-example-feature-monthly", RemainingPercent: 78, ResetAt: time.Time{}},
			},
		},
		{
			name:    "Claude usage and scoped Fable, no spending placeholder",
			account: fixtureAccount("claude"),
			caller: fixtureCaller{requests: []requestFixture{{
				method: "GET", url: "https://api.anthropic.com/api/oauth/usage",
				body: `{"five_hour":{"utilization":100,"resets_at":"` + reset + `"},"seven_day":{"utilization":"8.5"},
					"seven_day_sonnet":{"utilization":null,"resets_at":"` + reset + `"},"extra_usage":{"is_enabled":true,"utilization":100},
					"iguana_necktie":{"utilization":33,"limit_dollars":20,"remaining_dollars":13.4,"resets_at":"` + reset + `"},"limits":[
					{"kind":"weekly_scoped","scope":{"model":{"display_name":"Fable"}},"percent":22},
					{"kind":"weekly_scoped","scope":{"model":{"display_name":"Fable 5"}},"percent":76,"is_active":true,"resets_at":"` + reset + `"}]}`,
				check: func(t *testing.T, headers map[string]string, body string) {
					assertBearer(t, headers, body)
					if headers["anthropic-beta"] != "oauth-2025-04-20" {
						t.Fatal("wrong Claude OAuth headers")
					}
				},
			}}},
			want: []Window{{ID: "five-hour", RemainingPercent: 0, ResetAt: at}, {ID: "seven-day", RemainingPercent: 91.5, ResetAt: time.Time{}}, {ID: "seven-day-fable", RemainingPercent: 24, ResetAt: at}, {ID: "cloud-session-credits", RemainingPercent: 67, ResetAt: at}},
		},
		{
			name:    "Kimi domain override, counts, countdown, monthly ratio",
			account: fixtureAccount("kimi"),
			caller: fixtureCaller{
				credential: `{"type":"kimi","domain":"kimi.ai","base_url":"https://not-an-upstream.invalid","access_token":"fixture-token"}`,
				requests: []requestFixture{{method: "GET", url: "https://api.kimi.ai/coding/v1/usages", check: assertBearer,
					body: `{"limits":[{"detail":{"limit":"100","used":"5","resetIn":30}},{"detail":{"limit":"100","remaining":"0","resetTime":"` + reset + `"}},{"limit":30},{"used":10}],
						"usage":{"limit":"200","used":"97","resetTime":"` + reset + `"},
						"usages":{"limit_month_total":{"used_ratio":0.2529,"reset_time":"2026-12-13T10:00:00.12345678902+09:00"}}}`,
				}},
			},
			want:      []Window{{ID: "limit-0", RemainingPercent: 95, ResetAt: fixtureNow.Add(30 * time.Second).UTC()}, {ID: "limit-1", RemainingPercent: 0, ResetAt: at}, {ID: "summary", RemainingPercent: 51.5, ResetAt: at}, {ID: "monthly", RemainingPercent: 74.71, ResetAt: at.Add(123456789 * time.Nanosecond)}},
			authReads: 1,
		},

		{
			name:    "Meta Muse DCA secret and provider window",
			account: fixtureAccount("meta"),
			caller: fixtureCaller{credential: `{"type":"meta","dca_token":"dca:fixture-only","api_key":"not-the-dca-token"}`, requests: []requestFixture{{
				method: "POST", url: "https://api.meta.ai/muse-code/key",
				body: `{"api_key":"not-quota-data","subs_usage":{"window":{"used_percent":"100","window_duration_mins":300,"resets_at":1789678120},"weekly":{"used_percent":null,"resets_at":1789948800}}}`,
				check: func(t *testing.T, headers map[string]string, body string) {
					if headers["Authorization"] != "Bearer dca:fixture-only" || headers["x-api-version"] != "1.0.0" || body != "{}" {
						t.Fatal("wrong Muse request")
					}
				},
			}}},
			want: []Window{{ID: "window", RemainingPercent: 0, ResetAt: time.Unix(1789678120, 0).UTC()}}, authReads: 1,
		},
		{
			name:    "Copilot OAuth refresh secret and premium reset",
			account: fixtureAccount("copilot"),
			caller: fixtureCaller{credential: `{"type":"copilot","refresh_token":"fixture-oauth","access_token":"fixture-inference"}`, requests: []requestFixture{{
				method: "GET", url: "https://api.github.com/copilot_internal/user",
				body: `{"quota_snapshots":{"premium_interactions":{"percent_remaining":"0.5","entitlement":20000,"quota_reset_at":0}},"quota_reset_date_utc":"` + reset + `"}`,
				check: func(t *testing.T, headers map[string]string, body string) {
					if headers["Authorization"] != "Bearer fixture-oauth" || headers["User-Agent"] != "copilot/1.0.114" || body != "" {
						t.Fatal("wrong Copilot request")
					}
				},
			}}},
			want: []Window{{ID: "premium-interactions", RemainingPercent: 0.5, ResetAt: at}}, authReads: 1,
		},
		{
			name:    "Google Ultra valid model, fractional and omitted proto3 values",
			account: fixtureAccount("google_ultra"),
			caller: fixtureCaller{version: "fixture-client/1.0", models: []string{"bad/host", "model-1", "model-1", "model-2"}, requests: []requestFixture{{
				method: "GET", url: "https://generativelanguage.googleapis.com/v1alpha/models/model-1:getUsagePerUserQuota",
				body: `{"quotaItems":[{"type":"TOKENS","remainingPercentage":99.9,"resetTime":"` + reset + `"},{"type":"REQUESTS"}]}`,
				check: func(t *testing.T, headers map[string]string, body string) {
					assertBearer(t, headers, body)
					if headers["User-Agent"] != "fixture-client/1.0" || headers["x-goog-api-client"] != "fixture-client/1.0" {
						t.Fatal("wrong Google Ultra client headers")
					}
				},
			}, {method: "GET", url: "https://generativelanguage.googleapis.com/v1alpha/models/model-2:getUsagePerUserQuota", body: `{"quotaItems":[{"type":"TOKENS","remainingPercentage":null}]}`}}},
			want: []Window{{ID: "model-1:tokens:0", RemainingPercent: 99.9, ResetAt: at}, {ID: "model-1:requests:1", RemainingPercent: 0, ResetAt: time.Time{}}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := &tc.caller
			c.t = t
			if !Supports(tc.account) {
				t.Fatal("fixture provider is unsupported")
			}
			got, err := Fetch(context.Background(), c, tc.account, fixtureNow)
			if err != nil {
				t.Fatal(err)
			}
			checkWindows(t, got, tc.want)
			if len(c.requests) != 0 || c.authReads != tc.authReads || c.quotaReads != 0 {
				t.Fatal("wrong number of management requests")
			}
		})
	}
}

func TestKimiDoesNotRoundAnExactThresholdDown(t *testing.T) {
	payload, err := decodeObject(json.RawMessage(`{"usage":{"limit":100,"used":80},"usages":{"limit_month_total":{"used_ratio":"0.8"}}}`))
	if err != nil {
		t.Fatal(err)
	}
	windows := kimiWindows(payload, fixtureNow)
	if len(windows) != 2 || windows[0].RemainingPercent != 20 || windows[1].RemainingPercent != 20 {
		t.Fatalf("expected two windows exactly at the threshold: %+v", windows)
	}
}

func TestDevinAdapterIsDisabled(t *testing.T) {
	a := fixtureAccount("devin")
	if Supports(a) {
		t.Fatal("Devin must stay disabled until native HTTP can suppress redirect body replay")
	}
	c := &fixtureCaller{t: t}
	if _, err := Fetch(context.Background(), c, a, fixtureNow); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("expected unsupported Devin adapter, got %v", err)
	}
	if len(c.requests) != 0 || c.authReads != 0 {
		t.Fatal("disabled Devin adapter made a native request")
	}
}

func TestDerivedPercentagesKeepIntegerThresholds(t *testing.T) {
	if got, ok := fracPercent(json.Number("0.29")); !ok || got != 29 {
		t.Fatalf("0.29 as a percentage = %v, %v; want exactly 29", got, ok)
	}
	payload, err := decodeObject(json.RawMessage(`{"usage":{"limit":100,"used":71},"usages":{"limit_month_total":{"used_ratio":0.55}}}`))
	if err != nil {
		t.Fatal(err)
	}
	windows := kimiWindows(payload, fixtureNow)
	if len(windows) != 2 || windows[0].RemainingPercent != 29 || windows[1].RemainingPercent != 45 {
		t.Fatalf("Kimi integer thresholds were not preserved: %+v", windows)
	}
	claudePayload, err := decodeObject(json.RawMessage(`{"iguana_necktie":{"limit_dollars":100,"remaining_dollars":29}}`))
	if err != nil {
		t.Fatal(err)
	}
	claude := claudeWindows(claudePayload)
	if len(claude) != 1 || claude[0].RemainingPercent != 29 {
		t.Fatalf("Claude balance threshold was not preserved: %+v", claude)
	}
}

func TestRegisteredQuotaPrecedence(t *testing.T) {
	a := fixtureAccount("copilot")
	a.QuotaPluginID = "registered-fixture"
	c := &fixtureCaller{t: t, pluginID: a.QuotaPluginID, registered: `{
		"subscription":{"plan":"irrelevant"},"summary":[{"key":"fixture","value":0}],
		"groups":[{"display_name":"Group A","buckets":[
			{"window":"weekly","remaining_fraction":0,"reset_time":"2026-12-13T00:00:00Z"},
			{"window":"weekly","resetTime":"2026-12-13T00:00:00Z"},
			{"window":"weekly","remainingFraction":"2.5%"},
			{"bucket_id":"bad","remainingFraction":"NaN"}
		]}]}`}
	got, err := Fetch(context.Background(), c, a, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	checkWindows(t, got, []Window{{ID: "group-a-weekly", RemainingPercent: 0, ResetAt: ts("2026-12-13T00:00:00Z")}, {ID: "group-a-weekly-3", RemainingPercent: 2.5, ResetAt: time.Time{}}})
	if c.quotaReads != 1 || c.authReads != 0 {
		t.Fatal("registered source did not win")
	}

	c.registered = `{"summary":[{"key":"fixture","value":0}]}`
	if _, err := Fetch(context.Background(), c, a, fixtureNow); !errors.Is(err, ErrNoWindows) {
		t.Fatalf("summary-only source should not yield guard windows: %v", err)
	}
	c.quotaError = fmt.Errorf("wrapped unsupported: %w", ErrUnsupported)
	c.credential = `{"type":"copilot","refresh_token":"fixture"}`
	c.requests = []requestFixture{{method: "GET", url: copilotQuotaURL, body: `{"quota_snapshots":{"premium_interactions":{"percent_remaining":0}}}`}}
	got, err = Fetch(context.Background(), c, a, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	checkWindows(t, got, []Window{{ID: "premium-interactions", RemainingPercent: 0, ResetAt: time.Time{}}})
}

func TestAntigravityPoolsFallback(t *testing.T) {
	a := fixtureAccount("antigravity")
	a.ProjectID = "fixture-project"
	check := func(t *testing.T, headers map[string]string, body string) {
		assertBearer(t, headers, body)
		if body != `{"project":"fixture-project"}` || headers["User-Agent"] != "antigravity/hub/2.23.0 darwin/arm64" {
			t.Fatal("wrong Antigravity project request")
		}
	}
	c := &fixtureCaller{t: t, requests: []requestFixture{
		{method: "POST", url: "https://daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary", check: check, body: `{"groups":[{"displayName":"Claude","buckets":[{"bucketId":"claude-weekly","remainingFraction":0.5,"resetTime":"2026-12-14T01:20:30Z"}]}]}`},
		{method: "POST", url: "https://daily-cloudcode-pa.sandbox.googleapis.com/v1internal:retrieveUserQuotaSummary", check: check, err: errors.New("temporary fixture failure")},
		{method: "POST", url: "https://cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary", check: check, body: `{"groups":[{"displayName":"Claude","buckets":[{"bucketId":"claude-weekly","remainingFraction":0.1}]},{"displayName":"Gemini","buckets":[{"bucketId":"gemini-weekly","remainingFraction":0,"resetTime":"2026-12-13T10:20:30+09:00"}]}]}`},
	}}
	got, err := Fetch(context.Background(), c, a, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	checkWindows(t, got, []Window{{ID: "claude-weekly", RemainingPercent: 50, ResetAt: ts("2026-12-14T01:20:30Z")}, {ID: "gemini-weekly", RemainingPercent: 0, ResetAt: ts("2026-12-13T01:20:30Z")}})
	if c.authReads != 0 || len(c.requests) != 0 {
		t.Fatal("wrong number of Antigravity requests")
	}
}

func TestAntigravityWindowIdentityUsesSemanticWindow(t *testing.T) {
	root := object{"groups": []any{
		map[string]any{"displayName": "Gemini Models", "buckets": []any{
			map[string]any{"bucketId": "b1", "window": "weekly", "remainingFraction": json.Number("0.5")},
			map[string]any{"bucketId": "b2", "window": "5h", "remainingFraction": json.Number("0.5")},
			map[string]any{"bucketId": "gemini-weekly", "window": "weekly", "remainingFraction": json.Number("0.5")},
			map[string]any{"displayName": "Weekly Limit Remaining", "remainingFraction": json.Number("0.5")},
			map[string]any{"bucketId": "b3", "window": "5h", "displayName": "Weekly Label Must Not Win", "remainingFraction": json.Number("0.5")},
		}},
	}}
	got := antigravityGroupWindows(root)
	want := []struct{ id, kind string }{
		{"b1", "weekly"},
		{"b2", "five-hour"},
		{"gemini-weekly", "weekly"},
		{"gemini-models-weekly", "weekly"},
		{"b3", "five-hour"},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v; want %+v", got, want)
	}
	for i := range want {
		if got[i].ID != want[i].id || got[i].Kind != want[i].kind {
			t.Fatalf("window %d = %q/%q, want %q/%q (%+v)", i, got[i].ID, got[i].Kind, want[i].id, want[i].kind, got)
		}
	}
}

func TestXAIBillingOnly(t *testing.T) {
	a := fixtureAccount("grok")
	check := func(t *testing.T, headers map[string]string, body string) {
		assertBearer(t, headers, body)
		if body != "" || headers["x-userid"] != "fixture-subject" ||
			headers["x-grok-client-version"] != "1.0.70" || headers["x-grok-client-mode"] != "headless" ||
			headers["x-xai-token-auth"] != "xai-grok-cli" || headers["Accept"] != "application/json" {
			t.Fatal("wrong xAI billing request")
		}
	}
	c := &fixtureCaller{t: t, credential: `{"type":"xai","using_api":true,"sub":"fixture-subject"}`, requests: []requestFixture{
		{method: "GET", url: "https://cli-chat-proxy.grok.com/v1/billing?format=credits", check: check, body: `{"config":{"currentPeriod":{"type":"USAGE_PERIOD_TYPE_WEEKLY"},"creditUsagePercent":100,"monthlyLimit":{"val":10000},"billingPeriodEnd":"2026-12-30T00:00:00Z","productUsage":[{"product":"fixture","usagePercent":25}]}}`},
		{method: "GET", url: "https://cli-chat-proxy.grok.com/v1/billing", check: check, body: `{"config":{"monthlyLimit":{"val":10000},"used":{"val":2500},"billingPeriodEnd":"2026-12-30T00:00:00Z"}}`},
	}}
	got, err := Fetch(context.Background(), c, a, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	checkWindows(t, got, []Window{{ID: "weekly", RemainingPercent: 0, ResetAt: time.Time{}}})
	if len(c.requests) != 0 {
		t.Fatal("did not check fallback billing for a weekly reset")
	}

	c.requests = []requestFixture{{method: "GET", url: xaiWeeklyURL, check: check, body: `{"config":{"credit_usage_percent":25,"current_period":{"type":"weekly","end":"2026-12-13T10:00:00+09:00"}}}`}}
	got, err = Fetch(context.Background(), c, a, fixtureNow)
	if err != nil {
		t.Fatal(err)
	}
	checkWindows(t, got, []Window{{ID: "weekly", RemainingPercent: 75, ResetAt: ts("2026-12-13T01:00:00Z")}})

	a.AccountType = "oauth"
	for _, tc := range []struct {
		name, credential string
	}{
		{
			name:       "paid JWT tier",
			credential: `{"type":"xai","access_token":"header.` + base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"fixture-subject","https://x.ai/tier":1}`)) + `.signature"}`,
		},
		{
			name:       "paid inference route",
			credential: `{"type":"xai","auth_kind":"oauth","using_api":true,"prefix":"paid","base_url":"https://api.x.ai/v1","sub":"fixture-subject"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &fixtureCaller{t: t, credential: tc.credential, requests: []requestFixture{{
				method: "GET", url: xaiWeeklyURL, check: check,
				body: `{"subscriptionTier":"SuperGrok Lite","onDemandEnabled":false,"config":{"creditUsagePercent":5,"currentPeriod":{"type":"USAGE_PERIOD_TYPE_WEEKLY","end":"2026-12-15T10:00:00Z"},"onDemandCap":{},"onDemandUsed":{}}}`,
			}}}
			got, err := Fetch(context.Background(), c, a, fixtureNow)
			if err != nil {
				t.Fatal(err)
			}
			checkWindows(t, got, []Window{{ID: "weekly", RemainingPercent: 95, ResetAt: ts("2026-12-15T10:00:00Z")}})
			if c.authReads != 1 || len(c.requests) != 0 {
				t.Fatal("wrong number of xAI requests")
			}
		})
	}
}

func TestXAIAPIKeySkipsBilling(t *testing.T) {
	a := fixtureAccount("xai")
	a.AccountType = "api_key"
	c := &fixtureCaller{t: t}
	got, err := Fetch(context.Background(), c, a, fixtureNow)
	if len(got) != 0 || !errors.Is(err, ErrXAIAPIKey) || !errors.Is(err, ErrUnsupported) {
		t.Fatalf("got %+v, %v; want xAI API key error and no quota", got, err)
	}
	if c.authReads != 0 || c.quotaReads != 0 {
		t.Fatal("read quota or credential for xAI API key")
	}
}

func TestXAIWeeklyQuotaCases(t *testing.T) {
	const (
		legacySpend = `{"config":{"monthlyLimit":{"val":10000},"used":{"val":2500},"billingPeriodEnd":"2026-12-30T00:00:00Z"}}`
		weekly      = `{"config":{"creditUsagePercent":5,"currentPeriod":{"type":"weekly","end":"2026-12-15T10:00:00Z"}}}`
		untyped     = `{"config":{"creditUsagePercent":5,"currentPeriod":{"end":"2026-12-15T10:00:00Z"}}}`
	)
	unauthorized := UpstreamHTTPError{StatusCode: 403}
	for _, tc := range []struct {
		name, credits, legacy string
		creditsErr, legacyErr error
		wantErr               error
	}{
		{
			name:    "explicit monthly and untyped legacy percentages are not weekly",
			credits: `{"config":{"creditUsagePercent":95,"currentPeriod":{"type":"USAGE_PERIOD_TYPE_MONTHLY","end":"2026-12-30T00:00:00Z"}}}`,
			legacy:  untyped, wantErr: ErrXAINoWeeklyQuota,
		},
		{
			name:    "explicit daily credits period is not weekly",
			credits: `{"config":{"creditUsagePercent":95,"currentPeriod":{"type":"daily","end":"2026-12-15T10:00:00Z"}}}`,
			legacy:  legacySpend, wantErr: ErrXAINoWeeklyQuota,
		},
		{
			name:    "no measured percentage in weekly period",
			credits: `{"config":{"currentPeriod":{"type":"weekly","end":"2026-12-15T10:00:00Z"},"productUsage":[{"usagePercent":95}],"onDemandUsed":{"val":95},"onDemandCap":{"val":100}}}`,
			legacy:  legacySpend, wantErr: ErrXAINoWeeklyQuota,
		},
		{
			name: "credits success is authoritative when legacy fails", credits: `{"config":null}`,
			legacyErr: unauthorized, wantErr: ErrXAINoWeeklyQuota,
		},
		{
			name: "credits failure not masked by legacy spending cap", creditsErr: unauthorized,
			legacy: legacySpend, wantErr: unauthorized,
		},
		{
			name: "both billing lookups fail", creditsErr: unauthorized,
			legacyErr: ErrCredentialUnreadable, wantErr: unauthorized,
		},
		{name: "credits endpoint may omit period type", credits: untyped},
		{name: "explicit weekly legacy response rescues credits failure", creditsErr: unauthorized, legacy: weekly},
		{name: "older weekly response reports reset at top level", credits: `{"config":{"creditUsagePercent":5,"currentPeriod":{"type":"weekly"},"monthlyLimit":{"val":0},"billingPeriodEnd":"2026-12-15T10:00:00Z"}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &fixtureCaller{t: t, requests: []requestFixture{{method: "GET", url: xaiWeeklyURL, body: tc.credits, err: tc.creditsErr}}}
			if tc.legacy != "" || tc.legacyErr != nil {
				c.requests = append(c.requests, requestFixture{method: "GET", url: xaiLegacyBillingURL, body: tc.legacy, err: tc.legacyErr})
			}
			got, err := Fetch(context.Background(), c, fixtureAccount("xai"), fixtureNow)
			if tc.wantErr != nil {
				if len(got) != 0 || !errors.Is(err, tc.wantErr) || errors.Is(err, ErrUnsupported) ||
					errors.Is(err, ErrNoWindows) != (tc.wantErr == ErrXAINoWeeklyQuota) {
					t.Fatalf("got %+v, %v; want no windows and %v", got, err, tc.wantErr)
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				checkWindows(t, got, []Window{{ID: "weekly", RemainingPercent: 95, ResetAt: ts("2026-12-15T10:00:00Z")}})
			}
			if len(c.requests) != 0 {
				t.Fatal("did not make expected xAI billing requests")
			}
		})
	}
}

func TestSafeErrorsAndCredentialMetadata(t *testing.T) {
	const secret = "fixture-secret-must-not-leak"
	for _, provider := range []string{"meta", "copilot", "registered"} {
		t.Run(provider, func(t *testing.T) {
			a := fixtureAccount(provider)
			c := &fixtureCaller{t: t}
			switch provider {
			case "meta":
				c.credential = `{"dca_token":"dca:` + secret + `"}`
				c.requests = []requestFixture{{method: "POST", url: metaQuotaURL, err: errors.New(secret)}}
			case "copilot":
				c.authError = errors.New(secret)
			case "registered":
				a.SupportsQuota = true
				c.quotaError = errors.New(secret)
			}
			wins, err := Fetch(context.Background(), c, a, fixtureNow)
			if len(wins) != 0 || err == nil || strings.Contains(err.Error(), secret) {
				t.Fatal("expected safe error and no windows")
			}
		})
	}
	var a Account
	if err := json.Unmarshal([]byte(`{"id":"fixture","auth_index":"fixture-index","provider":"codex","account":"`+secret+`","id_token":{"chatgpt_account_id":"fixture"}}`), &a); err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(a)
	if err != nil || strings.Contains(string(encoded), secret) || !reflect.DeepEqual(a.CodexIDToken, &CodexIDTokenClaims{ChatGPTAccountID: "fixture"}) {
		t.Fatal("account retains wrong management metadata")
	}
	if !Supports(Account{Provider: "other", QuotaPluginID: "fixture"}) || Supports(Account{Provider: "other"}) {
		t.Fatal("wrong quota capabilities")
	}
}
