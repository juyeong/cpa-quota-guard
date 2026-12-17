package cpa

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

type hostFunc func(string, json.RawMessage) (json.RawMessage, error)

func (f hostFunc) Call(method string, data json.RawMessage) (json.RawMessage, error) {
	return f(method, data)
}

func newTestClient(t *testing.T, host hostFunc) *Client {
	t.Helper()
	c, err := New(host)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func hostHTTPResponse(status int, body string) json.RawMessage {
	// CPA v8.1.24 marshals pluginapi.HTTPResponse, not the Management API
	// envelope (Go field names, and a base64 []byte Body).
	data, _ := json.Marshal(struct {
		StatusCode int
		Headers    http.Header
		Body       []byte
	}{status, http.Header{"X-Test": {"header-not-exposed"}}, []byte(body)})
	return data
}

func TestNativeAuthCallbacks(t *testing.T) {
	t.Parallel()
	c := newTestClient(t, func(method string, data json.RawMessage) (json.RawMessage, error) {
		switch method {
		case "host.auth.list":
			if string(data) != `{}` {
				t.Fatal("unexpected native list request")
			}
			return json.RawMessage(`{"files":[{"id":"file.json","name":"file.json","auth_index":"abc","provider":"claude","project_id":"project-1","account_type":"oauth","account":"must-not-be-copied","disabled":true},{"id":"memory","name":"memory","auth_index":"def","provider":"kimi-ai","runtime_only":true}]}`), nil
		case "host.auth.get":
			if string(data) != `{"auth_index":"abc"}` {
				t.Fatal("credential request was not scoped to the auth index")
			}
			return json.RawMessage(`{"auth_index":"abc","json":{"type":"claude"},"path":"unused"}`), nil
		default:
			t.Fatalf("unexpected native callback %s", method)
			return nil, nil
		}
	})
	ctx := context.Background()
	accounts, err := c.List(ctx)
	want := []quota.Account{
		{ID: "file.json", Name: "file.json", AuthIndex: "abc", Provider: "claude", ProjectID: "project-1", AccountType: "oauth", Disabled: true},
		{ID: "memory", Name: "memory", AuthIndex: "def", Provider: "kimi-ai", RuntimeOnly: true},
	}
	if err != nil || !reflect.DeepEqual(accounts, want) {
		t.Fatalf("accounts = %v, error = %v", accounts, err)
	}
	if body, err := c.ReadAuth(ctx, "abc"); err != nil || string(body) != `{"type":"claude"}` {
		t.Fatalf("unexpected native read response, error = %v", err)
	}
	if _, err := c.RegisteredQuota(ctx, accounts[0]); !errors.Is(err, quota.ErrUnsupported) {
		t.Fatalf("registered quota error = %v", err)
	}
}

func TestListWithoutNativeHost(t *testing.T) {
	t.Parallel()
	if _, err := New(nil); err == nil {
		t.Fatal("nil host accepted")
	}
	for _, tt := range []struct {
		name string
		data json.RawMessage
		err  error
		ok   bool
	}{
		{"missing files", json.RawMessage(`{}`), nil, false},
		{"null files", json.RawMessage(`{"files":null}`), nil, false},
		{"empty files", json.RawMessage(`{"files":[]}`), nil, true},
		{"native failure", nil, errors.New("secret host error"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
				if method != "host.auth.list" {
					t.Fatalf("unexpected native callback %s", method)
				}
				return tt.data, tt.err
			})
			accounts, err := c.List(context.Background())
			if (err == nil) != tt.ok || len(accounts) != 0 || err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatalf("unexpected account result, error = %v", err)
			}
		})
	}
}

func TestListAndReadRespectCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	c := newTestClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
		if method != "host.auth.list" || ctx.Err() != nil {
			t.Fatalf("unexpected native callback %s", method)
		}
		cancel()
		return json.RawMessage(`{"files":[]}`), nil
	})
	if _, err := c.List(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("list error = %v", err)
	}
	if _, err := c.ReadAuth(ctx, "abc"); !errors.Is(err, context.Canceled) {
		t.Fatalf("read error = %v", err)
	}
}

func TestReadAuthRejectsUnscopedResponse(t *testing.T) {
	t.Parallel()
	for _, result := range []string{`{"auth_index":"other","json":{"access_token":"token"}}`, `{"auth_index":"abc","json":null}`, `{"auth_index":"abc","json":[]}`} {
		c := newTestClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
			if method != "host.auth.get" {
				t.Fatalf("unexpected native callback %s", method)
			}
			return json.RawMessage(result), nil
		})
		if _, err := c.ReadAuth(context.Background(), "abc"); err == nil {
			t.Fatal("invalid auth response accepted")
		}
	}
}

func TestFetchNativeCodex(t *testing.T) {
	t.Parallel()
	var calls int
	c := newTestClient(t, func(method string, data json.RawMessage) (json.RawMessage, error) {
		calls++
		switch method {
		case "host.auth.get":
			if string(data) != `{"auth_index":"abc"}` {
				t.Fatal("credential request was not scoped to the auth index")
			}
			claims := base64.RawURLEncoding.EncodeToString([]byte(`{"https://api.openai.com/auth":{"chatgpt_account_id":"acc-1"}}`))
			return json.RawMessage(`{"auth_index":"abc","json":{"access_token":"stored-access","id_token":"header.` + claims + `.signature"}}`), nil
		case "host.http.do":
			var req httpRequest
			if err := json.Unmarshal(data, &req); err != nil || req.Method != http.MethodGet || req.URL != codexUsageURL || len(req.Body) != 0 {
				t.Fatal("incorrect native HTTP request")
			}
			if req.Headers.Get("Authorization") != "Bearer stored-access" || req.Headers.Get("Chatgpt-Account-Id") != "acc-1" {
				t.Fatal("incorrect Codex quota headers")
			}
			return hostHTTPResponse(200, `{"rate_limit":{"primary_window":{"used_percent":82,"limit_window_seconds":18000}}}`), nil
		default:
			t.Fatalf("unexpected native callback %s", method)
			return nil, nil
		}
	})
	// Native host cannot serve advertised registered sources; quota.Fetch
	// must still reach the built-in provider while the list schema migrates.
	a := quota.Account{Provider: "codex", AuthIndex: "abc", SupportsQuota: true, QuotaPluginID: "registered"}
	windows, err := c.Fetch(context.Background(), a, time.Now())
	if err != nil || calls != 2 || len(windows) != 1 || windows[0].ID != "five-hour" || windows[0].RemainingPercent != 18 {
		t.Fatalf("windows = %v, calls = %d, error = %v", windows, calls, err)
	}
}

func TestRegisteredOnlyQuotaIsUnsupported(t *testing.T) {
	t.Parallel()
	c := newTestClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
		t.Fatalf("registered quota invoked a native callback: %s", method)
		return nil, nil
	})
	a := quota.Account{Provider: "custom", AuthIndex: "abc", SupportsQuota: true, QuotaPluginID: "other-plugin"}
	if _, err := c.Fetch(context.Background(), a, time.Now()); !errors.Is(err, quota.ErrUnsupported) {
		t.Fatalf("want unsupported registered quota, got %v", err)
	}
}

func TestCallRejectsCredentialBearingBody(t *testing.T) {
	t.Parallel()
	c := newTestClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
		t.Fatalf("credential-bearing body made an unexpected callback %s", method)
		return nil, nil
	})
	_, err := c.Call(context.Background(), "abc", http.MethodPost,
		"https://server.codeium.com/exa.seat_management_pb.SeatManagementService/GetUserStatus",
		map[string]string{"Content-Type": "application/json"}, `{"metadata":{"apiKey":"$TOKEN$"}}`)
	if err == nil || !strings.Contains(err.Error(), "credential-bearing") {
		t.Fatalf("expected a body-credential rejection, got %v", err)
	}
}

func TestCallRejectsUnsafeRequestsAndUnusableCredentials(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, url, method, credential, body string
	}{
		{"non-https", "http://api.anthropic.com/api/oauth/usage", "GET", "", ""},
		{"user info", "https://secret@api.anthropic.com/api/oauth/usage", "GET", "", ""},
		{"invalid port", "https://api.anthropic.com:8443/api/oauth/usage", "GET", "", ""},
		{"placeholder in URL", "https://api.anthropic.com/api/oauth/usage?q=$TOKEN$", "GET", "", ""},
		{"invalid method", "https://api.anthropic.com/api/oauth/usage", "PUT", "", ""},
		{"missing access token", "https://api.anthropic.com/api/oauth/usage", "GET", `{"refresh_token":"secret","id_token":"secret"}`, ""},
		{"control characters in header token", "https://api.anthropic.com/api/oauth/usage", "GET", `{"access_token":"abc\r\nsecret"}`, ""},
		{"invalid JSON body", "https://api.anthropic.com/api/oauth/usage", "POST", "", `{"data":$TOKEN$}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestClient(t, func(method string, _ json.RawMessage) (json.RawMessage, error) {
				if method != "host.auth.get" || tt.credential == "" {
					t.Fatalf("unsafe request made callback %s", method)
				}
				return json.RawMessage(`{"auth_index":"abc","json":` + tt.credential + `}`), nil
			})
			if _, err := c.Call(context.Background(), "abc", tt.method, tt.url, map[string]string{"Authorization": "Bearer $TOKEN$"}, tt.body); err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("unexpected request error %v", err)
			}
		})
	}
}

func TestCallNativeResponses(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, want, wantErr string
		result              json.RawMessage
		err                 error
	}{
		{name: "object", want: `{"ok":true}`, result: hostHTTPResponse(200, `{"ok":true}`)},
		{name: "JSON string", want: `"{\"ok\":true}"`, result: hostHTTPResponse(200, `"{\"ok\":true}"`)},
		{name: "upstream error", wantErr: "quota upstream HTTP 401", result: hostHTTPResponse(401, "secret")},
		{name: "callback error", wantErr: "CPA native callback failed", err: errors.New("secret")},
		{name: "invalid status", wantErr: "invalid quota response status", result: hostHTTPResponse(0, `null`)},
		{name: "invalid body", wantErr: "invalid quota response body", result: hostHTTPResponse(200, "secret")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := newTestClient(t, func(method string, data json.RawMessage) (json.RawMessage, error) {
				if method != "host.http.do" {
					t.Fatalf("tokenless callback should not read credentials, got %s", method)
				}
				return tt.result, tt.err
			})
			result, err := c.Call(context.Background(), "abc", "GET", "https://api.github.com/copilot_internal/user", nil, "")
			if tt.wantErr == "" {
				if err != nil || string(result) != tt.want {
					t.Fatalf("unexpected native HTTP response, error %v", err)
				}
			} else if err == nil || err.Error() != tt.wantErr || result != nil {
				t.Fatalf("expected sanitized error %q, got %v", tt.wantErr, err)
			}
		})
	}
}

func TestNativeHTTPCancellation(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	inFlight := make(chan struct{})
	hostCanceled := make(chan struct{})
	c := newTestClient(t, func(method string, data json.RawMessage) (json.RawMessage, error) {
		switch method {
		case "host.http.operation_open":
			if string(data) != `{}` {
				t.Error("unexpected operation open request")
			}
			return json.RawMessage(`{"operation_id":"op-1"}`), nil
		case "host.http.do":
			var req httpRequest
			if json.Unmarshal(data, &req) != nil || req.OperationID != "op-1" {
				t.Error("operation ID was not attached to the request")
			}
			close(inFlight)
			<-hostCanceled
			return nil, errors.New("raw host error")
		case "host.http.cancel":
			if string(data) != `{"operation_id":"op-1"}` {
				t.Error("operation cancellation did not include the correct ID")
			}
			close(hostCanceled)
			return json.RawMessage(`{}`), nil
		default:
			t.Errorf("unexpected native callback %s", method)
			return nil, nil
		}
	})
	finished := make(chan error, 1)
	go func() {
		_, err := c.Call(ctx, "abc", "GET", "https://api.github.com/copilot_internal/user", nil, "")
		finished <- err
	}()
	select {
	case <-inFlight:
	case <-time.After(time.Second):
		t.Fatal("native HTTP operation did not start")
	}
	cancel()
	select {
	case err := <-finished:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected cancellation, got %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("native HTTP operation did not cancel")
	}
}

func TestNativeHTTPReleasesOperationCanceledDuringOpen(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	closed := make(chan struct{})
	c := newTestClient(t, func(method string, data json.RawMessage) (json.RawMessage, error) {
		switch method {
		case "host.http.operation_open":
			cancel()
			return json.RawMessage(`{"operation_id":"op-1"}`), nil
		case "host.http.cancel":
			if string(data) != `{"operation_id":"op-1"}` {
				t.Error("operation cancellation did not include the correct ID")
			}
			close(closed)
			return json.RawMessage(`{}`), nil
		default:
			t.Errorf("unexpected native callback %s", method)
			return nil, nil
		}
	})
	if _, err := c.Call(ctx, "abc", "GET", "https://api.github.com/copilot_internal/user", nil, ""); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	select {
	case <-closed:
	default:
		t.Fatal("canceled operation was not released")
	}
}

func TestGoogleUltraFromPluginMetadata(t *testing.T) {
	t.Parallel()
	models := []string{"gemini-example"}
	base := newTestClient(t, func(method string, data json.RawMessage) (json.RawMessage, error) {
		switch method {
		case "host.auth.get":
			return json.RawMessage(`{"auth_index":"abc","json":{"access_token":"stored-access"}}`), nil
		case "host.http.do":
			var req httpRequest
			if json.Unmarshal(data, &req) != nil || req.URL != "https://generativelanguage.googleapis.com/v1alpha/models/gemini-example:getUsagePerUserQuota" || req.Headers.Get("X-Goog-Api-Client") != "test/1.0" || req.Headers.Get("Authorization") != "Bearer stored-access" {
				t.Fatal("incorrect Google Ultra request")
			}
			return hostHTTPResponse(200, `{"quotaItems":[{"type":"TOKENS","remainingPercentage":12}]}`), nil
		default:
			t.Fatalf("unexpected native callback %s", method)
			return nil, nil
		}
	})
	ctx := context.Background()
	a := quota.Account{Provider: "google-ultra", AuthIndex: "abc"}
	if _, err := base.Fetch(ctx, a, time.Now()); err == nil || !strings.Contains(err.Error(), "client version") {
		t.Fatalf("unconfigured Google Ultra must explain missing version; got %v", err)
	}
	_, defaults, err := base.GoogleUltraMetadata(ctx)
	if err != nil || len(defaults) != 5 || defaults[0] != "gemini-4-hydrogen" {
		t.Fatalf("incorrect pinned model definitions: %v, error %v", defaults, err)
	}
	c := base.WithGoogleUltraMetadata("test/1.0", models)
	models[0] = "ignored"
	windows, err := c.Fetch(ctx, a, time.Now())
	if err != nil || len(windows) != 1 || windows[0].ID != "gemini-example:tokens:0" || windows[0].RemainingPercent != 12 {
		t.Fatalf("windows = %v, error = %v", windows, err)
	}
}
