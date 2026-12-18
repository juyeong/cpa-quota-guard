// Package quota reads measured quota windows from CLIProxyAPI's management API
// and upstream response headers.
package quota

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// Account contains only the fields needed from CPA's credential listing. In
// particular, CPA's "account" field can contain an API key and must not be stored here.
type Account struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	AuthIndex   string `json:"auth_index"`
	Provider    string `json:"provider"`
	Label       string `json:"label"`
	Disabled    bool   `json:"disabled"`
	RuntimeOnly bool   `json:"runtime_only"`

	QuotaPluginID string `json:"quota_plugin_id,omitempty"`
	SupportsQuota bool   `json:"supports_quota,omitempty"`
	QuotaProvider string `json:"quota_provider,omitempty"`

	ProjectID        string              `json:"project_id,omitempty"`
	ChatGPTAccountID string              `json:"chatgpt_account_id,omitempty"`
	CodexIDToken     *CodexIDTokenClaims `json:"id_token,omitempty"`
	AccountType      string              `json:"account_type,omitempty"`
}

// CodexIDTokenClaims is CPA's projected, non-secret id_token object, not a JWT.
type CodexIDTokenClaims struct {
	ChatGPTAccountID string `json:"chatgpt_account_id,omitempty"`
}

// Window describes a measured remaining percentage. ResetAt is UTC when
// reported and zero when unknown. A zero percentage is measured exhaustion,
// not a placeholder: windows without a measurement are omitted.
type Window struct {
	ID string
	// Kind is an optional semantic window class such as "five-hour" or
	// "weekly". ID remains the stable provider/bucket identity.
	Kind             string
	RemainingPercent float64
	ResetAt          time.Time
}

// ErrUnsupported lets a Caller report that CPA has no registered quota route
// for an account (rather than a route that failed or returned no quota).
var ErrUnsupported = errors.New("quota source unsupported")

// ErrNoWindows means the source returned no measured quota percentages.
var ErrNoWindows = errors.New("no measured quota windows")

// Fixed classifications may cross the caller boundary without raw error text.
var (
	ErrCredentialUnreadable = errors.New("could not read credential for quota request")
	ErrMissingToken         = errors.New("CPA credential contains no usable quota token")
	ErrInvalidResponse      = errors.New("invalid quota response")
	ErrHostCallback         = errors.New("CPA native callback failed")
)

// Caller mediates all CPA requests. Call returns the upstream body, unwrapped
// from the API-call envelope, and errors on non-2xx upstream statuses. ReadAuth
// returns the credential corresponding to the exact auth index, not an arbitrary
// file, and must not cache or log its contents. RegisteredQuota returns the
// normalized body and may return ErrUnsupported for an absent registered route.
type Caller interface {
	Call(ctx context.Context, authIndex, method, url string, headers map[string]string, body string) (json.RawMessage, error)
	ReadAuth(ctx context.Context, authIndex string) (json.RawMessage, error)
	RegisteredQuota(ctx context.Context, account Account) (json.RawMessage, error)
}

// GoogleUltraMetadataCaller is an optional Caller capability for the built-in
// Google Ultra source. The version is the configured Google Ultra client
// version and modelIDs are from CPA's Google Ultra model definitions.
type GoogleUltraMetadataCaller interface {
	GoogleUltraMetadata(ctx context.Context) (version string, modelIDs []string, err error)
}

type fetcher func(context.Context, Caller, Account, time.Time) ([]Window, error)

func providerKey(provider string) string {
	key := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(provider)), "_", "-")
	switch key {
	case "x-ai", "grok":
		return "xai"
	case "kimi-ai", "kimi.ai", "kimi.com":
		return "kimi"
	default:
		return key
	}
}

func builtin(provider string) fetcher {
	switch providerKey(provider) {
	case "codex":
		return fetchCodex
	case "claude":
		return fetchClaude
	case "antigravity":
		return fetchAntigravity
	case "kimi":
		return fetchKimi
	case "meta":
		return fetchMeta
	case "google-ultra":
		return fetchGoogleUltra
	case "copilot":
		return fetchCopilot
	case "xai":
		return fetchXAI
	default:
		return nil
	}
}

func advertisesRegisteredQuota(account Account) bool {
	return account.SupportsQuota || strings.TrimSpace(account.QuotaPluginID) != ""
}

// Supports reports active polling adapter availability, not whether the account
// is enabled, downloadable or certain to return a measurable window.
func Supports(account Account) bool {
	return advertisesRegisteredQuota(account) || builtin(account.Provider) != nil
}

// Fetch looks up measured quota, preferring CPA's advertised registered source.
// Fall back only when the registered route is explicitly unsupported; a failed
// or incomplete read must not be silently replaced with a different measurement.
func Fetch(ctx context.Context, c Caller, account Account, now time.Time) ([]Window, error) {
	account.AuthIndex = strings.TrimSpace(account.AuthIndex)
	if account.AuthIndex == "" {
		return nil, errors.New("quota read requires an auth index")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if advertisesRegisteredQuota(account) {
		// In the pinned v8 API the authoritative plugin ID is in the
		// management credential list. Only older registries need the
		// caller to resolve a route from its quota_provider hint.
		account.QuotaPluginID = strings.TrimSpace(account.QuotaPluginID)
		raw, err := c.RegisteredQuota(ctx, account)
		if ctxErr := ctx.Err(); ctxErr != nil {
			return nil, ctxErr
		}
		if err == nil {
			payload, err := decodeObject(raw)
			if err != nil {
				return nil, err
			}
			parser := groupWindows
			if providerKey(account.Provider) == "antigravity" {
				parser = antigravityGroupWindows
			}
			return requireWindows(parser(payload), nil)
		}
		if !errors.Is(err, ErrUnsupported) {
			return nil, safeError(ctx, err, "registered quota request failed")
		}
	}
	if f := builtin(account.Provider); f != nil {
		return requireWindows(f(ctx, c, account, now))
	}
	return nil, ErrUnsupported
}

func requireWindows(windows []Window, err error) ([]Window, error) {
	if err != nil {
		return nil, err
	}
	if len(windows) == 0 {
		return nil, ErrNoWindows
	}
	return windows, nil
}

// UpstreamHTTPError carries only a validated status and an optional retry
// deadline, never raw response headers or body.
type UpstreamHTTPError struct {
	StatusCode int
	RetryAt    time.Time
}

func (e UpstreamHTTPError) Error() string { return fmt.Sprintf("quota upstream HTTP %d", e.StatusCode) }

// RetryDeadline returns the validated Retry-After deadline of a quota 429.
func RetryDeadline(err error) time.Time {
	var upstream UpstreamHTTPError
	if errors.As(err, &upstream) && upstream.StatusCode == http.StatusTooManyRequests {
		return upstream.RetryAt
	}
	return time.Time{}
}

// Never wrap raw caller errors: they may contain upstream bodies, URL query
// strings or headers with credentials. Preserve only safe classifications.
func safeError(ctx context.Context, err error, message string) error {
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	var status UpstreamHTTPError
	switch {
	case errors.Is(err, context.Canceled):
		return context.Canceled
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded
	case errors.As(err, &status) && status.StatusCode >= 100 && status.StatusCode <= 599:
		return status
	case errors.Is(err, ErrCredentialUnreadable):
		return ErrCredentialUnreadable
	case errors.Is(err, ErrMissingToken):
		return ErrMissingToken
	case errors.Is(err, ErrInvalidResponse):
		return ErrInvalidResponse
	case errors.Is(err, ErrHostCallback):
		return ErrHostCallback
	default:
		return errors.New(message)
	}
}
