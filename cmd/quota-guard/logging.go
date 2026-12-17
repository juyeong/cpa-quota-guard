package main

import (
	"encoding/json"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/juyeong/cpa-quota-guard/internal/cpa"
	"github.com/juyeong/cpa-quota-guard/internal/guard"
)

func formatLogMessage(event, message string, fields map[string]string) string {
	var line strings.Builder
	line.WriteString(pluginID + ": " + strings.TrimSuffix(message, ".") + " |")
	writeField := func(key, value string) {
		if value == "" || strings.ContainsAny(value, `"\|`) || strings.ContainsFunc(value, func(r rune) bool {
			return unicode.IsSpace(r) || !unicode.IsPrint(r)
		}) {
			value = strconv.Quote(value)
		}
		line.WriteString(" " + key + "=" + value)
	}
	for _, key := range []string{"auth", "provider"} {
		if value, ok := fields[key]; ok {
			writeField(key, value)
		}
	}
	writeField("event", event)
	priority := []string{"poll_id", "operation", "reason", "http_status", "outcome", "decision", "source",
		"discovered", "checked", "skipped", "skipped_disabled", "skipped_missing_identity", "skipped_unsupported", "skipped_excluded",
		"measured", "unmeasured", "unsupported", "failed", "new_exclusions", "elapsed_ms",
		"threshold_percent", "release_at", "window", "window_count", "windows"}
	for _, key := range priority {
		if value, ok := fields[key]; ok {
			writeField(key, value)
		}
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		if key != "auth" && key != "provider" && key != "event" && !slices.Contains(priority, key) {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	for _, key := range keys {
		writeField(key, fields[key])
	}
	return line.String()
}

func hostLogger(host cpa.Host) guard.LogFunc {
	return func(level, event, message string, fields map[string]string) {
		// CPA's text formatter ignores arbitrary structured fields. Include
		// sanitized details in the message to make them visible in Logs Viewer.
		message = formatLogMessage(event, message, fields)
		if host != nil {
			body, _ := json.Marshal(struct {
				Level   string            `json:"level"`
				Message string            `json:"message"`
				Fields  map[string]string `json:"fields"`
			}{level, message, map[string]string{"plugin_id": pluginID}})
			if _, err := host.Call("host.log", body); err == nil {
				return
			}
		}
		// Keep important diagnostics available if the callback itself fails.
		// Don't emit info/debug to stderr outside the host's log-level policy.
		switch level {
		case "warn":
			slog.Warn(message, "plugin_id", pluginID)
		case "error":
			slog.Error(message, "plugin_id", pluginID)
		}
	}
}
