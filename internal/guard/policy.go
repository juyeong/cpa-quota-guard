package guard

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	MinThresholdPercent = 1
	MaxThresholdPercent = 100

	policyVersion         = 1
	emptyPolicyRevision   = "0"
	policyRevisionBytes   = 16
	maxPolicyRules        = 512
	maxPolicySelectorSize = 256
	// Includes room for the escaped, indented representation of any valid policy.
	maxPolicyFileSize = 3 << 20
)

var ErrPolicyConflict = errors.New("quota policy revision conflict")

// Rule selects a threshold and optional release lead time for a provider and
// exact window ID, optionally limited to one account. The default threshold comes from CPA.
type Rule struct {
	Provider                  string `json:"provider"`
	AccountID                 string `json:"account_id,omitempty"`
	WindowID                  string `json:"window_id"`
	ThresholdPercent          int    `json:"threshold_percent"`
	ReleaseBeforeResetMinutes *int   `json:"release_before_reset_minutes,omitempty"`
}

func (r Rule) releaseOverride() int {
	if r.ReleaseBeforeResetMinutes == nil {
		return -1
	}
	return *r.ReleaseBeforeResetMinutes
}

func (r Rule) Equal(other Rule) bool {
	return r.Provider == other.Provider && r.AccountID == other.AccountID && r.WindowID == other.WindowID &&
		r.ThresholdPercent == other.ThresholdPercent && r.releaseOverride() == other.releaseOverride()
}

func (r Rule) clone() Rule {
	if r.ReleaseBeforeResetMinutes != nil {
		value := *r.ReleaseBeforeResetMinutes
		r.ReleaseBeforeResetMinutes = &value
	}
	return r
}

type policySettings struct {
	threshold       int
	overrideMinutes int // -1 uses the window default; zero explicitly disables early release.
}

type policySelector struct {
	provider  string
	accountID string
	windowID  string
}

// Policy is a point-in-time policy view. Resolve uses the immutable index built
// by NewPolicy or PolicyStore, independently of the exported Rules slice.
type Policy struct {
	Revision    string    `json:"revision"`
	Rules       []Rule    `json:"rules"`
	ActivatedAt time.Time `json:"-"`

	index map[policySelector]policySettings
}

// NewPolicy validates and indexes a set of rules without activating or saving it.
func NewPolicy(rules []Rule) (Policy, error) {
	if len(rules) > maxPolicyRules {
		return Policy{}, fmt.Errorf("the quota policy can contain at most %d rules", maxPolicyRules)
	}
	p := Policy{Rules: make([]Rule, len(rules))}
	if len(rules) > 0 {
		p.index = make(map[policySelector]policySettings, len(rules))
	}
	for i, rule := range rules {
		if err := validatePolicyRule(rule); err != nil {
			return Policy{}, fmt.Errorf("quota policy rule %d: %w", i+1, err)
		}
		rule.Provider = normalizePolicyProvider(rule.Provider)
		if len(rule.Provider) > maxPolicySelectorSize {
			return Policy{}, fmt.Errorf("quota policy rule %d: normalized provider exceeds %d bytes", i+1, maxPolicySelectorSize)
		}
		key := policySelector{rule.Provider, rule.AccountID, rule.WindowID}
		if _, exists := p.index[key]; exists {
			return Policy{}, fmt.Errorf("quota policy rule %d: another rule already uses this provider, window, and account combination", i+1)
		}
		p.Rules[i] = rule.clone()
		p.index[key] = policySettings{rule.ThresholdPercent, rule.releaseOverride()}
	}
	return p, nil
}

func validatePolicyRule(rule Rule) error {
	if rule.ThresholdPercent < MinThresholdPercent || rule.ThresholdPercent > MaxThresholdPercent {
		return fmt.Errorf("threshold_percent must be a whole number from %d to %d", MinThresholdPercent, MaxThresholdPercent)
	}
	if n := rule.ReleaseBeforeResetMinutes; n != nil && (*n < MinReleaseBeforeResetMinutes || *n > MaxReleaseBeforeResetMinutes) {
		return fmt.Errorf("release_before_reset_minutes must be a whole number from %d to %d", MinReleaseBeforeResetMinutes, MaxReleaseBeforeResetMinutes)
	}
	for _, selector := range [...]struct{ name, value string }{
		{"provider", rule.Provider}, {"account_id", rule.AccountID}, {"window_id", rule.WindowID},
	} {
		value := selector.value
		if len(value) > maxPolicySelectorSize || !utf8.ValidString(value) || strings.ContainsFunc(value, unicode.IsControl) {
			return fmt.Errorf("invalid %s selector (maximum %d bytes, valid text without control characters)", selector.name, maxPolicySelectorSize)
		}
		if strings.TrimSpace(value) == "" {
			if selector.name != "account_id" {
				return fmt.Errorf("%s is required", selector.name)
			}
			if value != "" {
				return errors.New("account_id selector cannot be blank")
			}
		}
	}
	return nil
}

func normalizePolicyProvider(provider string) string {
	return strings.ToLower(strings.TrimSpace(provider))
}

// Resolve returns the highest-priority matching threshold and its source.
// The source is "global" when no rule matches and the CPA fallback is used.
func (p Policy) Resolve(provider, accountID, windowID string, fallback int) (int, string) {
	settings, source := p.resolveSettings(provider, accountID, windowID, fallback)
	return settings.threshold, source
}

func (p Policy) resolveSettings(provider, accountID, windowID string, fallback int) (policySettings, string) {
	if windowID != "" && len(p.index) != 0 {
		provider = normalizePolicyProvider(provider)
		if accountID != "" {
			if settings, ok := p.index[policySelector{provider, accountID, windowID}]; ok {
				return settings, "account_window"
			}
		}
		if settings, ok := p.index[policySelector{provider: provider, windowID: windowID}]; ok {
			return settings, "provider_window"
		}
	}
	return policySettings{fallback, -1}, "global"
}

func (p Policy) clone() Policy {
	p.Rules = slices.Clone(p.Rules)
	for i := range p.Rules {
		p.Rules[i] = p.Rules[i].clone()
	}
	return p
}

type diskPolicy struct {
	Version  int    `json:"version"`
	Revision string `json:"revision"`
	Rules    []Rule `json:"rules"`
}

// PolicyStore owns one policy file. It loads only at open; a save publishes a
// new, immutable view only after replacing the file. Use one store per path.
type PolicyStore struct {
	path    string
	mu      sync.Mutex
	current atomic.Pointer[Policy]
}

// OpenPolicy loads a persisted policy. A missing file starts with zero rules.
func OpenPolicy(path string) (*PolicyStore, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("quota policy path is required")
	}
	p, err := loadPolicy(path)
	if err != nil {
		return nil, fmt.Errorf("open quota policy: %w", err)
	}
	s := &PolicyStore{path: path}
	s.current.Store(&p)
	return s, nil
}

// Current returns the active policy with a caller-owned copy of its rules.
func (s *PolicyStore) Current() Policy {
	return s.current.Load().clone()
}

// Active returns a zero-copy routing view; its Rules are omitted. Use Current
// to get a policy with a rules list for display or editing.
func (s *PolicyStore) Active() Policy {
	p := *s.current.Load()
	p.Rules = nil
	return p
}

// withRevision orders an exclusion commit against saves. The callback must
// not call back into the policy store. Holding this lock only for commits keeps
// the scheduler and ordinary observation reads lock-free.
func (s *PolicyStore) withRevision(revision string, commit func()) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.current.Load().Revision != revision {
		return false
	}
	commit()
	return true
}

// Save validates and atomically replaces a policy if baseRevision still
// matches. The callback runs under the save lock for changed policies only and
// receives isolated rules slices. It must not call Save on the same store.
// Errors return the still-active view. Identical rules, in any order, are a no-op.
func (s *PolicyStore) Save(baseRevision string, rules []Rule, validateTargets func(current Policy, next Policy) error) (Policy, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	current := s.current.Load()
	if baseRevision != current.Revision {
		return current.clone(), ErrPolicyConflict
	}
	next, err := NewPolicy(rules)
	if err != nil {
		return current.clone(), err
	}
	if maps.Equal(current.index, next.index) {
		return current.clone(), nil
	}
	var revision [policyRevisionBytes]byte
	rand.Read(revision[:])
	next.Revision = hex.EncodeToString(revision[:])
	if validateTargets != nil {
		if err := validateTargets(current.clone(), next.clone()); err != nil {
			return current.clone(), err
		}
	}
	if err := savePolicy(s.path, next); err != nil {
		return current.clone(), fmt.Errorf("save quota policy: %w", err)
	}
	next.ActivatedAt = time.Now()
	s.current.Store(&next)
	return next.clone(), nil
}

func loadPolicy(path string) (Policy, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return Policy{Revision: emptyPolicyRevision, Rules: []Rule{}}, nil
	}
	if err != nil {
		return Policy{}, err
	}
	if !info.Mode().IsRegular() {
		return Policy{}, errors.New("quota policy is not a regular file")
	}
	file, err := os.Open(path)
	if err != nil {
		return Policy{}, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxPolicyFileSize+1))
	if err != nil {
		return Policy{}, err
	}
	if len(data) > maxPolicyFileSize {
		return Policy{}, errors.New("quota policy file is too large")
	}
	if !utf8.Valid(data) {
		return Policy{}, errors.New("quota policy is not valid UTF-8")
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	var stored diskPolicy
	if err := decoder.Decode(&stored); err != nil {
		return Policy{}, fmt.Errorf("invalid quota policy JSON: %w", err)
	}
	if _, err := decoder.Token(); err != io.EOF {
		return Policy{}, errors.New("unexpected data after quota policy JSON")
	}
	if stored.Version != policyVersion || stored.Rules == nil || !validPolicyRevision(stored.Revision) {
		return Policy{}, errors.New("invalid quota policy version, revision, or rules")
	}
	p, err := NewPolicy(stored.Rules)
	if err != nil {
		return Policy{}, err
	}
	p.Revision = stored.Revision
	p.ActivatedAt = time.Now()
	return p, nil
}

func validPolicyRevision(revision string) bool {
	if len(revision) != 2*policyRevisionBytes {
		return false
	}
	var dst [policyRevisionBytes]byte
	_, err := hex.Decode(dst[:], []byte(revision))
	return err == nil
}

func savePolicy(path string, p Policy) error {
	data, err := json.MarshalIndent(diskPolicy{Version: policyVersion, Revision: p.Revision, Rules: p.Rules}, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	parent, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer parent.Close()
	file, err := os.CreateTemp(dir, ".quota-guard-policy-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if err := file.Chmod(0o600); err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return err
	}
	// The atomic rename is the commit point. Sync the directory where supported;
	// an error here cannot roll back the replacement and must not leave memory
	// on the older policy while disk already has the new one.
	_ = parent.Sync()
	return nil
}
