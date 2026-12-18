package quota

import (
	"context"
	"testing"
	"time"
)

func TestProviderFallbacksRespectRetryDeadline(t *testing.T) {
	retry := UpstreamHTTPError{StatusCode: 429, RetryAt: fixtureNow.Add(72 * time.Hour)}
	for _, tc := range []struct {
		provider, method, endpoint string
	}{
		{"antigravity", "POST", antigravityURLs[0]},
		{"google_ultra", "GET", googleUltraQuotaURL + "first:getUsagePerUserQuota"},
		{"xai", "GET", xaiWeeklyURL},
	} {
		t.Run(tc.provider, func(t *testing.T) {
			c := &fixtureCaller{t: t, credential: `{}`, version: "1.0", models: []string{"first", "second"},
				requests: []requestFixture{{method: tc.method, url: tc.endpoint, err: retry}}}
			a := fixtureAccount(tc.provider)
			a.ProjectID = "fixture-project"
			windows, err := Fetch(context.Background(), c, a, fixtureNow)
			if len(windows) != 0 || len(c.requests) != 0 || !RetryDeadline(err).Equal(retry.RetryAt) {
				t.Fatalf("got %v, %v; want rate limit without another quota call", windows, err)
			}
		})
	}
}
