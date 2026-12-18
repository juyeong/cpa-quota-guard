package quota

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var antigravityURLs = [...]string{
	"https://daily-cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary",
	"https://daily-cloudcode-pa.sandbox.googleapis.com/v1internal:retrieveUserQuotaSummary",
	"https://cloudcode-pa.googleapis.com/v1internal:retrieveUserQuotaSummary",
}

var routeID = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)

func fetchAntigravity(ctx context.Context, c Caller, a Account, _ time.Time) ([]Window, error) {
	project := strings.TrimSpace(a.ProjectID)
	if project == "" && !a.RuntimeOnly && strings.TrimSpace(a.Name) != "" {
		credential, err := readAuth(ctx, c, a)
		if err != nil {
			return nil, err
		}
		for _, value := range []object{credential, record(credential["installed"]), record(credential["web"])} {
			if project = text(field(value, "project_id", "projectId")); project != "" {
				break
			}
		}
	}
	if project == "" || strings.Contains(project, "$TOKEN$") {
		return nil, errors.New("Antigravity quota requires a project ID")
	}
	body, _ := json.Marshal(map[string]string{"project": project})

	// The daily hosts sometimes return only Claude/GPT pools. Merge in
	// missing buckets until a Gemini pool is present, like the CPA UI.
	var windows []Window
	seen := make(map[string]int)
	var lastErr error
	for _, endpoint := range antigravityURLs {
		payload, err := call(ctx, c, a, http.MethodPost, endpoint, map[string]string{
			"Authorization": bearerToken,
			"Content-Type":  "application/json",
			"User-Agent":    "antigravity/hub/2.23.0 darwin/arm64",
		}, string(body))
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if !RetryDeadline(err).IsZero() {
				return nil, err // Do not bypass a quota backoff via another host or model.
			}
			lastErr = err
			continue
		}
		hasGemini := false
		for _, window := range antigravityGroupWindows(payload) {
			if index, exists := seen[window.ID]; !exists {
				seen[window.ID] = len(windows)
				windows = append(windows, window)
			} else if windows[index].ResetAt.IsZero() && !window.ResetAt.IsZero() {
				// Do not pair an earlier observation's percentage with a
				// potentially different observation's reset.
				windows[index] = window
			}
			if strings.HasPrefix(window.ID, "gemini-") && !window.ResetAt.IsZero() {
				hasGemini = true
			}
		}
		if hasGemini {
			break
		}
	}
	if len(windows) > 0 {
		return windows, nil
	}
	return nil, lastErr
}

const googleUltraQuotaURL = "https://generativelanguage.googleapis.com/v1alpha/models/"

func fetchGoogleUltra(ctx context.Context, c Caller, a Account, _ time.Time) ([]Window, error) {
	metadata, ok := c.(GoogleUltraMetadataCaller)
	if !ok {
		return nil, errors.New("Google Ultra quota requires CPA client-version and model metadata")
	}
	version, models, err := metadata.GoogleUltraMetadata(ctx)
	if err != nil {
		return nil, safeError(ctx, err, "could not read Google Ultra quota metadata")
	}
	version = strings.TrimSpace(version)
	if version == "" || !validHeaderValue(version) || strings.Contains(version, "$TOKEN$") {
		return nil, errors.New("Google Ultra quota requires a valid configured client version")
	}

	var windows []Window
	seen := make(map[string]bool)
	var lastErr error
	for _, model := range models {
		// The only variable URL segment is an allowlisted model ID.
		if !routeID.MatchString(model) || model == "." || model == ".." || seen[model] {
			continue
		}
		seen[model] = true
		payload, err := call(ctx, c, a, http.MethodGet, googleUltraQuotaURL+model+":getUsagePerUserQuota", map[string]string{
			"Authorization":     bearerToken,
			"Accept":            "application/json",
			"User-Agent":        version,
			"x-goog-api-client": version,
		}, "")
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if !RetryDeadline(err).IsZero() {
				return nil, err // Do not bypass a quota backoff via another host or model.
			}
			lastErr = err
			continue
		}
		windows = append(windows, googleUltraWindows(model, payload)...)
	}
	if len(seen) == 0 {
		return nil, errors.New("Google Ultra quota requires CPA model definitions")
	}
	if len(windows) > 0 {
		return windows, nil
	}
	return nil, lastErr
}

func googleUltraWindows(model string, payload object) []Window {
	var windows []Window
	for i, entry := range array(payload["quotaItems"]) {
		item := record(entry)
		kind := slug(text(item["type"]))
		if kind == "" {
			return nil
		}
		var percent float64
		if value, exists := item["remainingPercentage"]; exists {
			// Unlike most providers, Google Ultra's proto3 scalar can be
			// absent because it is zero; an explicit null is invalid.
			if _, ok := value.(json.Number); !ok {
				return nil
			}
			var ok bool
			percent, ok = number(value)
			if !ok || percent < 0 || percent > 100 {
				return nil
			}
		}
		windows = append(windows, Window{
			ID:               model + ":" + kind + ":" + strconv.Itoa(i),
			RemainingPercent: percent,
			ResetAt:          absoluteReset(item["resetTime"]),
		})
	}
	return windows
}

func validHeaderValue(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < ' ' || s[i] == 0x7f {
			return false
		}
	}
	return true
}
