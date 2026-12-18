package cpa

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

func TestQuotaRetryAfter(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		header http.Header
		wait   time.Duration
	}{
		{"seconds", http.Header{"Retry-After": {" 259200 "}}, 72 * time.Hour},
		{"date", http.Header{"retry-after": {now.Add(time.Hour).Format(http.TimeFormat)}}, time.Hour},
		{"elapsed", http.Header{"Retry-After": {now.Format(http.TimeFormat)}}, 0},
		{"overflow", http.Header{"Retry-After": {"9999999999999999999"}}, 0},
		{"duplicate", http.Header{"Retry-After": {"60", "120"}}, 0},
		{"malformed", http.Header{"Retry-After": {"not a deadline"}}, 0},
		{"absent", nil, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var want time.Time
			if tc.wait > 0 {
				want = now.Add(tc.wait)
			}
			if got := quotaRetryAt(tc.header, now); !got.Equal(want) {
				t.Fatalf("retry time = %v, want %v", got, want)
			}
		})
	}
}

func TestNativeQuotaFetchCarriesOnlyRetryDeadline(t *testing.T) {
	for _, status := range []int{http.StatusTooManyRequests, http.StatusServiceUnavailable} {
		deadline := time.Now().Add(72 * time.Hour).UTC().Truncate(time.Second)
		c := newTestClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
			switch method {
			case "host.auth.get":
				return json.RawMessage(`{"auth_index":"abc","json":{"access_token":"dummy"}}`), nil
			case "host.http.do":
				return json.Marshal(httpResponse{StatusCode: status, Headers: http.Header{
					"Retry-After": {deadline.Format(http.TimeFormat)}, "X-Test": {"not exposed"},
				}, Body: []byte("not exposed")})
			default:
				t.Fatalf("unexpected host callback %s", method)
				return nil, nil
			}
		})
		_, err := c.Fetch(context.Background(), quota.Account{Provider: "codex", AuthIndex: "abc"}, time.Now())
		want := quota.UpstreamHTTPError{StatusCode: status}
		if status == http.StatusTooManyRequests {
			want.RetryAt = deadline
		}
		if err != want {
			t.Fatalf("quota failure = %#v, want %#v", err, want)
		}
	}
}
