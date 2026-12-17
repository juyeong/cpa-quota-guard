package guard

import (
	"slices"
	"strings"
	"time"
)

const (
	MinReleaseBeforeResetMinutes = 0
	MaxReleaseBeforeResetMinutes = 7 * 24 * 60
	FiveHourReleaseMinutes       = 15
	WeeklyReleaseMinutes         = 120
	OtherReleaseMinutes          = 0
)

func trimNumericSuffix(id string) string {
	if i := strings.LastIndexByte(id, '-'); i >= 0 && i+1 < len(id) && strings.Trim(id[i+1:], "0123456789") == "" {
		return id[:i]
	}
	return id
}

// DefaultReleaseMinutes returns the built-in lead time for a provider's window.
// The adapters use semantic IDs for known durations; time left is not a duration.
func DefaultReleaseMinutes(provider, window string) int {
	id := strings.ReplaceAll(strings.ToLower(strings.TrimSpace(window)), "_", "-")
	switch normalizePolicyProvider(provider) {
	case "codex":
		// Code-review and additional limits also use normalized duration
		// suffixes, with an optional numeric collision suffix.
		if strings.HasPrefix(id, "code-review-") || strings.HasPrefix(id, "additional-") {
			id = trimNumericSuffix(id)
			switch {
			case strings.HasSuffix(id, "-five-hour"):
				return FiveHourReleaseMinutes
			case strings.HasSuffix(id, "-weekly"):
				return WeeklyReleaseMinutes
			}
		}
	case "antigravity":
		// Grouped provider buckets use IDs such as gemini-weekly. Semantic
		// window fields may add a collision suffix, but not change the default.
		id = trimNumericSuffix(id)
		switch {
		case id == "five-hour", id == "5h", strings.HasSuffix(id, "-five-hour"), strings.HasSuffix(id, "-5h"):
			return FiveHourReleaseMinutes
		case id == "weekly", id == "seven-day", id == "7d", strings.HasSuffix(id, "-weekly"), strings.HasSuffix(id, "-seven-day"), strings.HasSuffix(id, "-7d"):
			return WeeklyReleaseMinutes
		}
	case "claude":
		switch id {
		case "seven-day", "seven-day-oauth-apps", "seven-day-opus", "seven-day-sonnet", "seven-day-cowork", "seven-day-fable":
			return WeeklyReleaseMinutes
		}
	}
	switch id {
	case "five-hour", "5h":
		return FiveHourReleaseMinutes
	case "weekly", "seven-day", "7d":
		return WeeklyReleaseMinutes
	default:
		return OtherReleaseMinutes
	}
}

func resolveWindow(policy Policy, provider, account string, w *WindowStatus, fallback int) {
	selector := w.ID
	if !StablePolicyWindow(provider, selector, w.Kind) {
		selector = ""
	}
	settings, source := policy.resolveSettings(provider, account, selector, fallback)
	minutes := settings.overrideMinutes
	if minutes < 0 {
		minutes = DefaultReleaseMinutes(provider, w.ID)
		if w.Kind != "" {
			minutes = DefaultReleaseMinutes(provider, w.Kind)
		}
	}
	w.ThresholdPercent, w.ThresholdSource, w.ReleaseBeforeResetMinutes = settings.threshold, source, &minutes
	w.ReleaseAt = time.Time{}
	if !w.ResetAt.IsZero() {
		w.ReleaseAt = w.ResetAt.Add(-time.Duration(minutes) * time.Minute).UTC()
	}
}

func cloneWindows(windows []WindowStatus) []WindowStatus {
	out := slices.Clone(windows)
	for i := range out {
		if minutes := out[i].ReleaseBeforeResetMinutes; minutes != nil {
			value := *minutes
			out[i].ReleaseBeforeResetMinutes = &value
		}
	}
	return out
}
