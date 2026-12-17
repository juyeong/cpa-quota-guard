// Package cpa reads quota through CLIProxyAPI's native plugin host.
package cpa

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

// Host calls the native ABI and returns the unwrapped result. Calls may run
// concurrently so an in-flight HTTP operation can be canceled.
type Host interface {
	Call(method string, payload json.RawMessage) (json.RawMessage, error)
}

type Client struct {
	host                Host
	googleUltraVersion  string
	googleUltraModelIDs []string
}

func New(host Host) (*Client, error) {
	if host == nil {
		return nil, errors.New("CPA native host is unavailable")
	}
	return &Client{host: host}, nil
}

func (c *Client) List(ctx context.Context) ([]quota.Account, error) {
	var result struct {
		Files []quota.Account `json:"files"`
	}
	if err := c.hostRequest(ctx, "host.auth.list", json.RawMessage(`{}`), &result); err != nil {
		return nil, err
	}
	if result.Files == nil {
		return nil, errors.New("CPA native credential list was missing")
	}
	return result.Files, nil
}

func (c *Client) Fetch(ctx context.Context, account quota.Account, now time.Time) ([]quota.Window, error) {
	return quota.Fetch(ctx, c, account, now)
}

func (c *Client) ReadAuth(ctx context.Context, authIndex string) (json.RawMessage, error) {
	authIndex = strings.TrimSpace(authIndex)
	if authIndex == "" {
		return nil, errors.New("CPA credential index is required")
	}
	input, _ := json.Marshal(struct {
		AuthIndex string `json:"auth_index"`
	}{authIndex})
	var result struct {
		JSON      json.RawMessage `json:"json"`
		AuthIndex string          `json:"auth_index"`
	}
	if err := c.hostRequest(ctx, "host.auth.get", input, &result); err != nil {
		return nil, err
	}
	if data := bytes.TrimSpace(result.JSON); result.AuthIndex != authIndex || len(data) == 0 || data[0] != '{' {
		return nil, errors.New("CPA native credential response was invalid")
	}
	return result.JSON, nil
}

func (c *Client) hostRequest(ctx context.Context, method string, input json.RawMessage, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	data, err := c.host.Call(method, input)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return ctxErr
	}
	if err != nil {
		return quota.ErrHostCallback
	}
	if json.Unmarshal(data, out) != nil {
		return quota.ErrInvalidResponse
	}
	return nil
}

func (c *Client) RegisteredQuota(ctx context.Context, _ quota.Account) (json.RawMessage, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// v8.1.24 does not expose registered quota routes to native callbacks.
	return nil, quota.ErrUnsupported
}

// WithGoogleUltraMetadata returns a copy configured with non-secret Google
// Ultra settings. Use the same client version as CPA's OAuth provider. An
// empty model list uses the static model IDs from the pinned CPA v8.1.24.
func (c *Client) WithGoogleUltraMetadata(version string, modelIDs []string) *Client {
	configured := *c
	configured.googleUltraVersion = strings.TrimSpace(version)
	configured.googleUltraModelIDs = append([]string(nil), modelIDs...)
	return &configured
}

func (c *Client) GoogleUltraMetadata(ctx context.Context) (string, []string, error) {
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	models := c.googleUltraModelIDs
	if len(models) == 0 {
		models = []string{
			"gemini-4-hydrogen",
			"gemini-4-neon",
			"gemini-4-carbon",
			"gemini-3.5-flash-lite",
			"gemini-flash-lite-latest",
		}
	}
	return c.googleUltraVersion, append([]string(nil), models...), nil
}
