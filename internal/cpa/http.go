package cpa

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

const (
	bodyLimit        = 8 << 20
	tokenPlaceholder = "$TOKEN$"
	codexUsageURL    = "https://chatgpt.com/backend-api/wham/usage"
)

// The native HTTP bridge's wire type serializes []byte as base64. Unlike the
// Management API, the response is a pluginapi.HTTPResponse with Go field names.
type httpRequest struct {
	Method      string      `json:"method"`
	URL         string      `json:"url"`
	Headers     http.Header `json:"headers,omitempty"`
	Body        []byte      `json:"body,omitempty"`
	OperationID string      `json:"operation_id,omitempty"`
}

type httpResponse struct {
	StatusCode int
	Headers    http.Header
	Body       []byte
}

// Call sends a request to a fixed quota endpoint selected by a quota adapter.
// The native bridge doesn't resolve tokens itself or bind an auth index to a
// request. Read the credential only when a placeholder is used, and use the
// credential only for the current request. Neither the bridge's raw errors nor
// upstream headers or body belong in errors returned to the guard.
func (c *Client) Call(ctx context.Context, authIndex, method, upstream string, headers map[string]string, body string) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if strings.TrimSpace(authIndex) == "" {
		return nil, errors.New("CPA credential index is required")
	}
	u, err := url.Parse(upstream)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.Port() != "" || u.User != nil || u.Opaque != "" || u.Fragment != "" || strings.Contains(upstream, tokenPlaceholder) {
		return nil, errors.New("invalid quota upstream URL")
	}
	if method != http.MethodGet && method != http.MethodPost {
		return nil, errors.New("invalid quota upstream method")
	}

	httpHeaders := make(http.Header, len(headers))
	// CPA v8.1.24 follows redirects and strips credential headers on
	// cross-origin hops, but 307/308 responses preserve the request body.
	// Never place a credential in a body that the native bridge may replay.
	if strings.Contains(body, tokenPlaceholder) {
		return nil, errors.New("credential-bearing quota request bodies are not supported")
	}
	needsToken := false
	for key, value := range headers {
		httpHeaders.Set(key, value)
		needsToken = needsToken || strings.Contains(value, tokenPlaceholder)
	}
	var token string
	if needsToken {
		credential, err := c.ReadAuth(ctx, authIndex)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, quota.ErrCredentialUnreadable
		}
		var codexID string
		token, codexID = credentialValues(credential, upstream == codexUsageURL && httpHeaders.Get("Chatgpt-Account-Id") == "")
		if token == "" || strings.Contains(token, tokenPlaceholder) {
			return nil, quota.ErrMissingToken
		}
		if codexID != "" {
			httpHeaders.Set("Chatgpt-Account-Id", codexID)
		}
	}
	for key, values := range httpHeaders {
		value := strings.ReplaceAll(values[0], tokenPlaceholder, token)
		if !validHeaderValue(value) {
			return nil, errors.New("invalid quota request header")
		}
		httpHeaders.Set(key, value)
	}

	res, err := c.doHTTP(ctx, httpRequest{Method: method, URL: upstream, Headers: httpHeaders, Body: []byte(body)})
	if err != nil {
		return nil, err
	}
	if res.StatusCode < 100 || res.StatusCode > 599 {
		return nil, fmt.Errorf("%w status", quota.ErrInvalidResponse)
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		failure := quota.UpstreamHTTPError{StatusCode: res.StatusCode}
		if res.StatusCode == http.StatusTooManyRequests {
			failure.RetryAt = quotaRetryAt(res.Headers, time.Now().UTC())
		}
		return nil, failure
	}
	if len(res.Body) > bodyLimit || !json.Valid(res.Body) {
		return nil, fmt.Errorf("%w body", quota.ErrInvalidResponse)
	}
	return json.RawMessage(res.Body), nil
}

// Accept only the two Retry-After wire formats and never return raw headers.
func quotaRetryAt(headers http.Header, now time.Time) time.Time {
	var values []string
	for key, entries := range headers {
		if strings.EqualFold(key, "Retry-After") {
			values = append(values, entries...)
		}
	}
	if len(values) != 1 {
		return time.Time{}
	}
	value := strings.TrimSpace(values[0])
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		if seconds > 0 && seconds <= math.MaxInt64/uint64(time.Second) {
			return now.Add(time.Duration(seconds) * time.Second)
		}
		return time.Time{}
	}
	if at, err := http.ParseTime(value); err == nil && at.After(now) {
		return at.UTC()
	}
	return time.Time{}
}

func (c *Client) doHTTP(ctx context.Context, request httpRequest) (httpResponse, error) {
	var response httpResponse
	if err := ctx.Err(); err != nil {
		return response, err
	}
	if ctx.Done() != nil {
		var operation struct {
			ID string `json:"operation_id"`
		}
		// Decode the ID even if ctx is canceled during the open callback so
		// we can release the opened operation in that case as well.
		if err := c.hostRequest(context.WithoutCancel(ctx), "host.http.operation_open", json.RawMessage(`{}`), &operation); err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return response, ctxErr
			}
			return response, err
		}
		if operation.ID == "" {
			return response, errors.New("CPA native HTTP operation ID was missing")
		}
		request.OperationID = operation.ID
		cancelInput, _ := json.Marshal(struct {
			ID string `json:"operation_id"`
		}{operation.ID})
		canceled := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(canceled)
			_, _ = c.host.Call("host.http.cancel", cancelInput)
		})
		defer func() {
			if !stop() {
				// Do not let a native call outlive the worker on unload.
				<-canceled
			} else if ctx.Err() != nil {
				// Cancellation won the race with stop, before the callback ran.
				_, _ = c.host.Call("host.http.cancel", cancelInput)
			}
		}()
	}
	input, _ := json.Marshal(request)
	// Background quota polls use no host_callback_id, so request logging cannot
	// inherit an incoming client's capture context. CPA uses its global/default
	// HTTP proxy here; the native HTTP wire has no per-credential proxy field.
	err := c.hostRequest(ctx, "host.http.do", input, &response)
	return response, err
}

func credentialValues(raw json.RawMessage, wantCodexID bool) (token, codexID string) {
	var credential map[string]json.RawMessage
	if json.Unmarshal(raw, &credential) != nil {
		return "", ""
	}
	var nested map[string]json.RawMessage
	_ = json.Unmarshal(credential["token"], &nested)
	// Prefer the stored access token. The native quota adapters do not need
	// refresh or ID tokens as bearer credentials. Some provider files use
	// api_key (and session_token) instead of an OAuth access token.
	for _, value := range []json.RawMessage{
		credential["accessToken"], credential["access_token"],
		credential["token"], nested["access_token"], nested["accessToken"],
		credential["api_key"], credential["session_token"],
	} {
		if token = jsonString(value); token != "" {
			break
		}
	}
	if !wantCodexID {
		return token, ""
	}
	for _, key := range []string{"chatgpt_account_id", "account_id"} {
		if id := jsonString(credential[key]); validAccountID(id) {
			return token, id
		}
	}
	parts := strings.SplitN(jsonString(credential["id_token"]), ".", 3)
	if len(parts) == 3 {
		payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
		var claims struct {
			Auth struct {
				AccountID string `json:"chatgpt_account_id"`
			} `json:"https://api.openai.com/auth"`
		}
		if json.Unmarshal(payload, &claims) == nil && validAccountID(claims.Auth.AccountID) {
			return token, claims.Auth.AccountID
		}
	}
	return token, ""
}

func jsonString(data json.RawMessage) string {
	var s string
	if json.Unmarshal(data, &s) != nil {
		return ""
	}
	return strings.TrimSpace(s)
}

func validAccountID(id string) bool {
	return id != "" && strings.IndexFunc(id, func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '-' || r == '_' || r == '.')
	}) == -1
}

func validHeaderValue(value string) bool {
	return strings.IndexFunc(value, func(r rune) bool { return r < ' ' || r == 0x7f }) == -1
}
