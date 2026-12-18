package guard

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

const stateVersion = 2

var ErrLegacyState = errors.New("legacy disable-based state must be archived after manually reviewing CPA credentials")

type protection struct {
	ID          string         `json:"id"`
	AuthIndex   string         `json:"auth_index"`
	Provider    string         `json:"provider"`
	Name        string         `json:"name"`
	Reasons     []string       `json:"reasons"`
	ExcludedAt  time.Time      `json:"excluded_at"`
	ReleaseAt   time.Time      `json:"release_at"`
	LastChecked time.Time      `json:"last_checked,omitzero"`
	Windows     []WindowStatus `json:"windows,omitempty"`
}

type releasedWindow struct {
	Provider string    `json:"provider"`
	ID       string    `json:"id"`
	WindowID string    `json:"window_id"`
	ResetAt  time.Time `json:"reset_at"`
}

func (p protection) account() quota.Account {
	return quota.Account{ID: p.ID, AuthIndex: p.AuthIndex, Provider: p.Provider, Name: p.Name}
}

func compareTime(a, b time.Time) int {
	return a.Compare(b)
}

func compareOptionalInt(a, b *int) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	default:
		return cmp.Compare(*a, *b)
	}
}

func compareWindows(a, b []WindowStatus) int {
	for i := 0; i < min(len(a), len(b)); i++ {
		left, right := a[i], b[i]
		for _, compared := range []int{
			strings.Compare(left.ID, right.ID),
			strings.Compare(left.Kind, right.Kind),
			cmp.Compare(left.RemainingPercent, right.RemainingPercent),
			compareTime(left.ResetAt, right.ResetAt),
			compareTime(left.ReleaseAt, right.ReleaseAt),
			compareOptionalInt(left.ReleaseBeforeResetMinutes, right.ReleaseBeforeResetMinutes),
			strings.Compare(left.Source, right.Source),
			compareTime(left.ObservedAt, right.ObservedAt),
			cmp.Compare(left.ThresholdPercent, right.ThresholdPercent),
			strings.Compare(left.ThresholdSource, right.ThresholdSource),
			strings.Compare(left.Decision, right.Decision),
		} {
			if compared != 0 {
				return compared
			}
		}
	}
	return cmp.Compare(len(a), len(b))
}

// betterProtection resolves legacy duplicates without depending on Go map
// iteration order. Deadlines decide first; metadata only breaks exact ties.
func betterProtection(candidate, current protection) bool {
	if !candidate.ReleaseAt.Equal(current.ReleaseAt) {
		return candidate.ReleaseAt.After(current.ReleaseAt)
	}
	if !candidate.ExcludedAt.Equal(current.ExcludedAt) {
		return candidate.ExcludedAt.After(current.ExcludedAt)
	}
	if !candidate.LastChecked.Equal(current.LastChecked) {
		return candidate.LastChecked.After(current.LastChecked)
	}
	for _, compared := range []int{
		strings.Compare(candidate.AuthIndex, current.AuthIndex),
		strings.Compare(candidate.Name, current.Name),
		strings.Compare(candidate.Provider, current.Provider),
		strings.Compare(candidate.ID, current.ID),
		slices.Compare(candidate.Reasons, current.Reasons),
		compareWindows(candidate.Windows, current.Windows),
	} {
		if compared != 0 {
			return compared > 0
		}
	}
	return false
}

// dedupeProtections keeps one record per provider and credential ID. Older files
// included the CPA auth index in the key, so a credential refresh could leave
// two deadlines for the account the scheduler treats as one candidate.
func dedupeProtections(records map[string]protection) map[string]protection {
	next := make(map[string]protection, len(records))
	for _, record := range records {
		key := accountKey(record.account())
		current, exists := next[key]
		if !exists || betterProtection(record, current) {
			next[key] = record
		}
	}
	return next
}

type diskState struct {
	Version           int                         `json:"version"`
	Protections       map[string]protection       `json:"protections"`
	ReleasedWindows   map[string][]releasedWindow `json:"released_windows,omitempty"`
	ReleaseWatermarks map[string]time.Time        `json:"release_watermarks,omitempty"`
	PollRetries       map[string]pollRetry        `json:"poll_retries,omitempty"`
}

func cloneReleaseWatermarks(watermarks map[string]time.Time) map[string]time.Time {
	next := make(map[string]time.Time, len(watermarks))
	for key, at := range watermarks {
		next[key] = at
	}
	return next
}

func loadState(path string) (diskState, error) {
	initial := diskState{
		Version: stateVersion, Protections: map[string]protection{},
		ReleasedWindows: map[string][]releasedWindow{}, ReleaseWatermarks: map[string]time.Time{},
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return initial, nil
	}
	if err != nil {
		return diskState{}, err
	}
	var stored diskState
	if err := json.Unmarshal(data, &stored); err != nil {
		return diskState{}, fmt.Errorf("invalid quota guard state: %w", err)
	}
	if stored.Version == 1 && stored.Protections != nil {
		if len(stored.Protections) == 0 {
			return initial, nil
		}
		return diskState{}, ErrLegacyState
	}
	if stored.Version != stateVersion || stored.Protections == nil {
		return diskState{}, errors.New("unsupported quota guard state format")
	}
	for key, record := range stored.Protections {
		legacyKey := strings.ToLower(record.Provider) + ":" + record.ID + ":" + record.AuthIndex
		if key == "" || (key != accountKey(record.account()) && key != legacyKey) || record.Name == "" || record.ExcludedAt.IsZero() || !record.ReleaseAt.After(record.ExcludedAt) {
			return diskState{}, errors.New("invalid account in quota guard state")
		}
	}
	stored.Protections = dedupeProtections(stored.Protections)
	if stored.ReleasedWindows == nil {
		stored.ReleasedWindows = map[string][]releasedWindow{}
	}
	if stored.ReleaseWatermarks == nil {
		stored.ReleaseWatermarks = map[string]time.Time{}
	}
	for key, retry := range stored.PollRetries {
		if key == "" || retry.AuthIndex == "" || retry.Until.IsZero() {
			// Invalid optional backoff data must not prevent restoring exclusions.
			delete(stored.PollRetries, key)
		}
	}
	for key, at := range stored.ReleaseWatermarks {
		if key == "" || at.IsZero() {
			return diskState{}, errors.New("invalid release watermark in quota guard state")
		}
	}
	for key, windows := range stored.ReleasedWindows {
		if key == "" || len(windows) == 0 {
			return diskState{}, errors.New("invalid released window in quota guard state")
		}
		seen := make(map[string]struct{}, len(windows))
		for _, window := range windows {
			if candidateKey(window.Provider, window.ID) != key || window.WindowID == "" || window.ResetAt.IsZero() {
				return diskState{}, errors.New("invalid released window in quota guard state")
			}
			if _, exists := seen[window.WindowID]; exists {
				return diskState{}, errors.New("invalid released window in quota guard state")
			}
			seen[window.WindowID] = struct{}{}
		}
	}
	return stored, nil
}

func saveState(path string, stored diskState) error {
	data, err := json.MarshalIndent(stored, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	file, err := os.CreateTemp(dir, ".quota-guard-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err = file.Write(data); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	if err = os.Rename(file.Name(), path); err != nil {
		return err
	}
	// Rename is the commit. A directory sync can fail on some mounts after the
	// replacement is already visible, and reporting that as a save failure would
	// leave memory on the previous state.
	if parent, err := os.Open(dir); err == nil {
		_ = parent.Sync()
		_ = parent.Close()
	}
	return nil
}
