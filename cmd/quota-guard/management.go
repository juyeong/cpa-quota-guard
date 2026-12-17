package main

import (
	"bytes"
	"embed"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"time"
	_ "time/tzdata"

	"github.com/juyeong/cpa-quota-guard/internal/guard"
)

const (
	managementPrefix = "/v0/management"
	dashboardPath    = "/plugins/" + pluginID + "/dashboard"
	statusPath       = "/plugins/" + pluginID + "/status"
	resourcePrefix   = "/v0/resource/plugins/" + pluginID
	pagePath         = "/overview"
	pageScriptPath   = "/overview.js" // Unbundled fallback for Go-only development.
	pageAppPath      = "/app.js"
	pageStylePath    = "/app.css"

	privateCSP = "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"
	// Vite serves app.css from the same origin. The fallback and Radix UI
	// also use inline styles; other origins remain blocked.
	pageCSP = "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'"
)

type managementRoute struct {
	Method string
	Path   string
}

type resourceRoute struct {
	Path        string
	Menu        string `json:",omitempty"`
	Description string `json:",omitempty"`
}

type managementRegistration struct {
	Routes    []managementRoute `json:"routes"`
	Resources []resourceRoute   `json:"resources"`
}

func managementRoutes() managementRegistration {
	// Only static assets are public. A Menu on a private GET route would
	// cause CPA to register it as an unauthenticated resource instead.
	resources := []resourceRoute{{Path: pagePath, Menu: "Quota Guard", Description: "Account quota and scheduled releases"}}
	if pageBundle != nil {
		resources = append(resources, resourceRoute{Path: pageAppPath}, resourceRoute{Path: pageStylePath})
	} else {
		resources = append(resources, resourceRoute{Path: pageScriptPath})
	}
	return managementRegistration{
		Routes: []managementRoute{
			{http.MethodGet, dashboardPath}, {http.MethodGet, statusPath}, {http.MethodGet, policyPath},
			{http.MethodPut, policyPath}, {http.MethodPost, evaluatePath},
		},
		Resources: resources,
	}
}

type managementRequest struct {
	Method string
	Path   string
	Body   []byte
}

type managementResponse struct {
	StatusCode int
	Headers    http.Header
	Body       []byte // CPA's RPC decodes this from Base64.
}

func response(status int, contentType string, body []byte) ([]byte, *rpcError) {
	return responseWithPolicy(status, contentType, body, privateCSP)
}

func responseWithPolicy(status int, contentType string, body []byte, policy string) ([]byte, *rpcError) {
	return okEnvelope(managementResponse{StatusCode: status, Body: body, Headers: http.Header{
		"Content-Type":            {contentType},
		"Cache-Control":           {"no-store"},
		"X-Content-Type-Options":  {"nosniff"},
		"Referrer-Policy":         {"no-referrer"},
		"Content-Security-Policy": {policy},
	}})
}

type settings struct {
	StatePath             string   `json:"state_path"`
	PollIntervalSeconds   int64    `json:"poll_interval_seconds"`
	RequestTimeoutSeconds int64    `json:"request_timeout_seconds"`
	GoogleUltraVersion    string   `json:"google_ultra_client_version,omitempty"`
	GoogleUltraModels     []string `json:"google_ultra_model_ids,omitempty"`
}

type dashboard struct {
	guard.Snapshot
	Settings         settings `json:"settings"`
	DisabledAccounts int      `json:"-"`
	ExcludedAccounts int      `json:"-"`
}

func (p *plugin) dashboard() dashboard {
	p.mu.Lock()
	defer p.mu.Unlock()
	cfg := p.cfg
	snap := guard.Snapshot{
		Enabled: cfg.Guard.Enabled, ThresholdPercent: cfg.Guard.ThresholdPercent, Accounts: []guard.AccountStatus{},
	}
	if p.engine != nil {
		snap = p.engine.Snapshot()
	}
	if p.configError != "" {
		snap.Error = p.configError
	} else if p.policyError != "" {
		snap.Error = p.policyError
	} else if p.worker != nil && p.worker.failed.Load() {
		snap.Error = "The Quota Guard worker stopped unexpectedly. Check the CPA logs, then restart CPA to resume checks."
	}
	disabledAccounts, excludedAccounts := 0, 0
	snap.LastPoll, snap.NextRelease = snap.LastPoll.UTC(), snap.NextRelease.UTC()
	for i := range snap.Accounts {
		account := &snap.Accounts[i]
		if account.Disabled {
			disabledAccounts++
		}
		if account.Status == "excluded" {
			excludedAccounts++
		}
		account.LastChecked = account.LastChecked.UTC()
		account.ExcludedAt = account.ExcludedAt.UTC()
		account.ReleaseAt = account.ReleaseAt.UTC()
		for j := range account.Windows {
			account.Windows[j].ResetAt = account.Windows[j].ResetAt.UTC()
		}
	}
	return dashboard{Snapshot: snap, DisabledAccounts: disabledAccounts, ExcludedAccounts: excludedAccounts, Settings: settings{
		StatePath:             cfg.Guard.StatePath,
		PollIntervalSeconds:   int64(cfg.Guard.PollInterval / time.Second),
		RequestTimeoutSeconds: int64(cfg.Guard.RequestTimeout / time.Second),
		GoogleUltraVersion:    cfg.GoogleUltraVersion,
		GoogleUltraModels:     cfg.GoogleUltraModels,
	}}
}

func (p *plugin) handleManagement(raw []byte) ([]byte, *rpcError) {
	var req managementRequest
	if json.Unmarshal(raw, &req) != nil {
		return nil, &rpcError{"invalid_request", "Invalid Quota Guard management request"}
	}
	if req.Path == managementPrefix+policyPath || req.Path == managementPrefix+evaluatePath {
		return p.handlePolicy(req)
	}
	if req.Method == http.MethodGet {
		switch req.Path {
		case resourcePrefix + pagePath:
			if pageBundle != nil {
				return responseWithPolicy(http.StatusOK, "text/html; charset=utf-8", pageBundle.html, pageCSP)
			}
			return responseWithPolicy(http.StatusOK, "text/html; charset=utf-8", pageHTML, pageCSP)
		case resourcePrefix + pageAppPath:
			if pageBundle != nil {
				return response(http.StatusOK, "text/javascript; charset=utf-8", pageBundle.script)
			}
		case resourcePrefix + pageStylePath:
			if pageBundle != nil {
				return response(http.StatusOK, "text/css; charset=utf-8", pageBundle.style)
			}
		case resourcePrefix + pageScriptPath:
			if pageBundle == nil {
				return response(http.StatusOK, "text/javascript; charset=utf-8", pageScript)
			}
		case managementPrefix + statusPath:
			return jsonResponse(http.StatusOK, p.dashboard())
		case managementPrefix + dashboardPath:
			var body bytes.Buffer
			if err := dashboardTemplate.Execute(&body, p.dashboard()); err != nil {
				return nil, &rpcError{"plugin_error", "Could not render Quota Guard dashboard"}
			}
			return response(http.StatusOK, "text/html; charset=utf-8", body.Bytes())
		}
	}
	return response(http.StatusNotFound, "text/plain; charset=utf-8", []byte("Quota Guard endpoint not found. Check the URL and HTTP method.\n"))
}

//go:embed dashboard.html
var dashboardHTML string

//go:embed overview.html
var pageHTML []byte

//go:embed overview.js
var pageScript []byte

//go:embed all:webdist
var pageFiles embed.FS

type webBundle struct{ html, script, style []byte }

var pageBundle = loadWebBundle()

func loadWebBundle() *webBundle {
	html, _ := pageFiles.ReadFile("webdist/index.html")
	script, _ := pageFiles.ReadFile("webdist" + pageAppPath)
	style, _ := pageFiles.ReadFile("webdist" + pageStylePath)
	if len(html) == 0 || len(script) == 0 || len(style) == 0 {
		return nil
	}
	return &webBundle{html, script, style}
}

var seoul, _ = time.LoadLocation("Asia/Seoul") // available via embedded tzdata

func accountStatusLabel(account guard.AccountStatus) string {
	switch account.Status {
	case "active":
		return "Not excluded"
	case "excluded":
		return "Excluded"
	case "manual_disabled":
		return "Disabled in CPA"
	case "unsupported":
		return "Unsupported"
	case "unmeasured":
		if account.QuotaCheckIssue == "no_quota_reading" {
			return "No quota reading"
		}
		return "Unmeasured"
	case "error":
		switch account.QuotaCheckIssue {
		case "lookup_failed":
			return "Lookup failed"
		case "no_quota_reading":
			return "No quota reading"
		default:
			return "Quota error"
		}
	default:
		return account.Status
	}
}

var dashboardTemplate = template.Must(template.New("dashboard").Funcs(template.FuncMap{
	"statusLabel": accountStatusLabel,
	"localTime": func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return t.In(seoul).Format("2006-01-02 15:04:05 MST")
	},
	"percent": func(value float64) string { return fmt.Sprintf("%g%%", value) },
}).Parse(dashboardHTML))
