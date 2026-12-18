package guard

import (
	"context"
	"errors"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

const (
	DefaultThresholdPercent = 20
	pollConcurrency         = 3
	observationQueue        = 128
	// Relative countdowns are reconstructed from request timing, so two
	// observations of one provider reset can differ by request latency and
	// integer-second rounding. Keep this tolerance bounded and independent of
	// the much longer quota windows it protects.
	minResetMatchTolerance = time.Minute
)

type Config struct {
	Enabled          bool
	ThresholdPercent int
	PollInterval     time.Duration
	RequestTimeout   time.Duration
	StatePath        string
}

func DefaultConfig() Config {
	return Config{Enabled: true, ThresholdPercent: DefaultThresholdPercent, PollInterval: 5 * time.Minute, RequestTimeout: 20 * time.Second, StatePath: "plugins/quota-guard-state.json"}
}

func (c Config) Validate() error {
	if c.ThresholdPercent < MinThresholdPercent || c.ThresholdPercent > MaxThresholdPercent {
		return errors.New("threshold_percent must be a whole number between 1 and 100")
	}
	if c.PollInterval < time.Minute {
		return errors.New("poll interval must be at least 60 seconds")
	}
	if c.RequestTimeout <= 0 {
		return errors.New("request timeout must be positive")
	}
	if strings.TrimSpace(c.StatePath) == "" {
		return errors.New("state path is required")
	}
	return nil
}

type Backend interface {
	List(context.Context) ([]quota.Account, error)
	Fetch(context.Context, quota.Account, time.Time) ([]quota.Window, error)
}

type WindowStatus struct {
	ID                        string    `json:"id"`
	Kind                      string    `json:"kind,omitempty"`
	RemainingPercent          float64   `json:"remaining_percent"`
	ResetAt                   time.Time `json:"reset_at,omitzero"`
	ReleaseAt                 time.Time `json:"release_at,omitzero"`
	ReleaseBeforeResetMinutes *int      `json:"release_before_reset_minutes,omitempty"`
	Source                    string    `json:"source,omitempty"`
	ObservedAt                time.Time `json:"observed_at,omitzero"`
	ThresholdPercent          int       `json:"threshold_percent,omitempty"`
	ThresholdSource           string    `json:"threshold_source,omitempty"`
	Decision                  string    `json:"decision,omitempty"`
}

const (
	issueLookupFailed   = "lookup_failed"
	issueNoQuotaReading = "no_quota_reading"
)

type AccountStatus struct {
	ID              string         `json:"id"`
	Name            string         `json:"name"`
	Provider        string         `json:"provider"`
	Status          string         `json:"status"`
	Disabled        bool           `json:"disabled"`
	Discovered      bool           `json:"discovered"`
	Windows         []WindowStatus `json:"windows,omitempty"`
	Reasons         []string       `json:"reasons,omitempty"`
	TriggerWindows  []WindowStatus `json:"trigger_windows,omitempty"`
	ExcludedAt      time.Time      `json:"excluded_at,omitzero"`
	ReleaseAt       time.Time      `json:"release_at,omitzero"`
	LastChecked     time.Time      `json:"last_checked,omitzero"`
	QuotaCheckIssue string         `json:"quota_check_issue,omitempty"`
	RetryAt         time.Time      `json:"retry_at,omitzero"`
	Error           string         `json:"error,omitempty"`

	// previousStatus preserves the last live status while CPA disables an
	// account, so re-enabling it does not resurrect a stale manual_disabled
	// label when a historical error is still present.
	previousStatus string
}

type Snapshot struct {
	Enabled          bool            `json:"enabled"`
	Running          bool            `json:"running"`
	ThresholdPercent int             `json:"threshold_percent"`
	LastPoll         time.Time       `json:"last_poll,omitzero"`
	NextRelease      time.Time       `json:"next_release,omitzero"`
	Error            string          `json:"error,omitempty"`
	Accounts         []AccountStatus `json:"accounts"`

	released            map[string][]releasedWindow
	resetMatchTolerance time.Duration
}

type quotaResult struct {
	account     quota.Account
	windows     []quota.Window
	checked     time.Time
	failure     error
	passive     bool
	trace       string
	requestedAt time.Time
	successful  bool
	elapsed     time.Duration
	pollID      string
}

type pollEvent struct {
	started  time.Time
	accounts []quota.Account
	result   *quotaResult
	skipped  *pollSkip
	listed   bool
	failure  error
	pollID   string
}

type Engine struct {
	cfg          Config
	backend      Backend
	logger       LogFunc
	decisionLogs map[string]time.Time
	// pendingReleases tracks the effective per-candidate deadlines, separate
	// from persisted records so an expiry is logged even if cleanup fails.
	pendingReleases map[string]protection
	state           diskState
	rows            map[string]AccountStatus
	inventory       map[string]quota.Account
	lookupFailures  map[string]string
	lastPoll        time.Time
	policy          *PolicyStore
	listError       string
	saveError       string
	now             func() time.Time
	releaseAt       map[string]time.Time
	observations    chan quotaResult
	started         atomic.Bool
	snapshot        atomic.Pointer[Snapshot]
	exclusions      atomic.Pointer[map[string]time.Time]
	retries         pollRetries
}

func New(cfg Config, backend Backend, logger LogFunc) (*Engine, error) {
	return NewWithPolicy(cfg, backend, logger, nil)
}

func NewWithPolicy(cfg Config, backend Backend, logger LogFunc, policy *PolicyStore) (*Engine, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	if backend == nil && cfg.Enabled {
		return nil, errors.New("CPA backend is required")
	}
	stored, err := loadState(cfg.StatePath)
	if err != nil {
		return nil, err
	}
	e := &Engine{cfg: cfg, backend: backend, state: stored, rows: make(map[string]AccountStatus), now: time.Now,
		releaseAt: map[string]time.Time{}, observations: make(chan quotaResult, observationQueue), logger: logger, policy: policy}
	now := e.now().UTC()
	for key, at := range stored.ReleaseWatermarks {
		if now.Before(at.Add(quota.PassiveMaxAge)) {
			e.releaseAt[key] = at
		} else {
			delete(e.state.ReleaseWatermarks, key)
		}
	}
	if logger != nil {
		e.decisionLogs = make(map[string]time.Time)
		e.lookupFailures = make(map[string]string)
		e.pendingReleases = make(map[string]protection)
		for _, record := range stored.Protections {
			if record.ReleaseAt.After(now) {
				e.trackRelease(record)
			}
		}
	}
	if e.state.PollRetries == nil {
		e.state.PollRetries = make(map[string]pollRetry)
	}
	e.retries.entries = make(map[string]retryEntry)
	e.retries.traces = make(map[string]time.Time)
	e.publishExclusions()
	e.syncPollRetries()
	e.publish(false)
	return e, nil
}

func accountKey(a quota.Account) string {
	if a.ID == "" || a.Provider == "" {
		return ""
	}
	return candidateKey(a.Provider, a.ID)
}

func (e *Engine) Snapshot() Snapshot {
	s := *e.snapshot.Load()
	s.Accounts = append(make([]AccountStatus, 0, len(s.Accounts)), s.Accounts...)
	for i := range s.Accounts {
		s.Accounts[i].Windows = cloneWindows(s.Accounts[i].Windows)
		s.Accounts[i].TriggerWindows = cloneWindows(s.Accounts[i].TriggerWindows)
		s.Accounts[i].Reasons = slices.Clone(s.Accounts[i].Reasons)
	}
	s.released = cloneReleasedWindows(s.released)
	return s
}

// IsExcluded checks an immutable in-memory snapshot. The deadline applies even
// if the worker is delayed or cannot clean up the state file.
func (e *Engine) IsExcluded(id, provider string, at time.Time) bool {
	return at.Before((*e.exclusions.Load())[candidateKey(provider, id)])
}

// PreservesExclusions compares immutable deadlines before replacing an engine.
func (e *Engine) PreservesExclusions(previous *Engine, at time.Time) bool {
	next := *e.exclusions.Load()
	for key, deadline := range *previous.exclusions.Load() {
		if deadline.After(at) && next[key].Before(deadline) {
			return false
		}
	}
	return true
}

func candidateKey(provider, id string) string {
	return strings.ToLower(provider) + "\x00" + id
}

func (e *Engine) resetMatchTolerance() time.Duration {
	// A relative countdown is read at some point during the request. Two
	// observations can therefore differ by roughly twice the request timeout,
	// plus integer-second rounding. Bound the tolerance so a genuinely later
	// provider reset remains eligible, and avoid overflow on extreme configs.
	if e.cfg.RequestTimeout > time.Hour {
		return 2 * time.Hour
	}
	tolerance := 2*e.cfg.RequestTimeout + time.Second
	if tolerance < minResetMatchTolerance {
		return minResetMatchTolerance
	}
	return tolerance
}

func (e *Engine) publishExclusions() {
	next := make(map[string]time.Time, len(e.state.Protections))
	if e.cfg.Enabled {
		for _, record := range e.state.Protections {
			key := candidateKey(record.Provider, record.ID)
			if record.ReleaseAt.After(next[key]) {
				next[key] = record.ReleaseAt
			}
		}
	}
	e.exclusions.Store(&next)
}

func (e *Engine) publish(running bool) {
	s := Snapshot{
		Enabled: e.cfg.Enabled, Running: running, ThresholdPercent: e.cfg.ThresholdPercent,
		LastPoll: e.lastPoll, Error: e.saveError, Accounts: make([]AccountStatus, 0, len(e.rows)),
		released: cloneReleasedWindows(e.state.ReleasedWindows), resetMatchTolerance: e.resetMatchTolerance(),
	}
	if s.Error == "" {
		s.Error = e.listError
	}
	for key, row := range e.rows {
		if _, owned := e.state.Protections[key]; !owned {
			s.Accounts = append(s.Accounts, row)
		}
	}
	now := e.now()
	for key, record := range e.state.Protections {
		row := e.rows[key]
		row.ID, row.Provider = record.ID, record.Provider
		if row.Name == "" {
			row.Name = record.Name
		}
		if len(row.Windows) == 0 {
			row.Windows = record.Windows
			row.LastChecked = record.LastChecked
		}
		if e.cfg.Enabled && record.ReleaseAt.After(now) {
			// The live measurements can change while a record's reasons remain
			// fixed. Expose its original trigger readings separately, without
			// windows whose provider reset has already passed.
			row.Reasons = currentReasons(record, now)
			for _, w := range record.Windows {
				if slices.Contains(row.Reasons, w.ID) {
					row.TriggerWindows = append(row.TriggerWindows, w)
				}
			}
			if !row.Disabled {
				row.Status = "excluded"
			}
			row.ExcludedAt, row.ReleaseAt = record.ExcludedAt, record.ReleaseAt
			if s.NextRelease.IsZero() || record.ReleaseAt.Before(s.NextRelease) {
				s.NextRelease = record.ReleaseAt
			}
		} else if row.Status == "" {
			row.Status = "active"
		}
		s.Accounts = append(s.Accounts, row)
	}
	for i := range s.Accounts {
		row := &s.Accounts[i]
		key := candidateKey(row.Provider, row.ID)
		if r := e.state.PollRetries[key]; !row.Disabled && r.AuthIndex == e.inventory[key].AuthIndex && r.Until.After(now) {
			row.RetryAt = r.Until
		}
	}
	sort.Slice(s.Accounts, func(i, j int) bool {
		a, b := s.Accounts[i], s.Accounts[j]
		if a.Provider != b.Provider {
			return a.Provider < b.Provider
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.ID < b.ID
	})
	e.snapshot.Store(&s)
}

func (e *Engine) update(key string, p *protection, pollID string) bool {
	if e.saveError != "" {
		return false
	}
	next := diskState{
		Version: stateVersion, Protections: make(map[string]protection, len(e.state.Protections)+1),
		ReleasedWindows: cloneReleasedWindows(e.state.ReleasedWindows), ReleaseWatermarks: cloneReleaseWatermarks(e.state.ReleaseWatermarks),
		PollRetries: e.state.PollRetries,
	}
	for id, existing := range e.state.Protections {
		next.Protections[id] = existing
	}
	var previousDeadline time.Time
	if p == nil {
		delete(next.Protections, key)
	} else {
		previousDeadline = (*e.exclusions.Load())[candidateKey(p.Provider, p.ID)]
		next.Protections[key] = *p
	}
	if err := saveState(e.cfg.StatePath, next); err != nil {
		e.saveError = "Quota Guard could not save its state. No new exclusions will be added. Existing exclusions keep their scheduled releases. Make sure CPA can write to the configured state path, then restart CPA."
		fields := map[string]string{"operation": "remove_expired_exclusion"}
		if p != nil {
			fields = accountLogFields(p.account())
			fields["operation"] = "save_exclusion"
		} else if previous, exists := e.state.Protections[key]; exists {
			if next.ReleaseWatermarks[key].Before(previous.ReleaseAt) {
				fields["operation"] = "remove_recovered_exclusion"
			}
			for name, value := range accountLogFields(previous.account()) {
				fields[name] = value
			}
		}
		if pollID != "" {
			fields["poll_id"] = pollID
		}
		e.log("error", "state_save_failed", "Could not save Quota Guard state. Existing exclusions keep their scheduled releases.", fields)
		return false
	}
	e.state = next
	e.syncPollRetries()
	e.publishExclusions()
	if p != nil && e.logger != nil && p.ReleaseAt.After(previousDeadline) && p.ReleaseAt.After(e.now()) {
		e.trackRelease(*p)
		if previousDeadline.After(p.ExcludedAt) {
			e.logProtection("exclusion_extended", "Quota exclusion extended; the scheduled release moved later.", *p, true, pollID)
		} else {
			e.logProtection("account_excluded", "Account excluded from CPA routing because remaining quota is below the threshold.", *p, true, pollID)
		}
	}
	return true
}

// Observe queues normalized usage measurements without blocking CPA's usage
// dispatcher on state writes. Periodic polling still runs if the queue fills.
func (e *Engine) Observe(account quota.Account, windows []quota.Window, at, requestedAt time.Time, trace string, successful bool) {
	if !e.cfg.Enabled || !quota.SupportsResponseHeaders(account.Provider) || accountKey(account) == "" || len(windows) == 0 || at.IsZero() {
		return
	}
	select {
	case e.observations <- quotaResult{account: account, windows: windows, checked: at, passive: true, trace: trace, requestedAt: requestedAt, successful: successful}:
	default:
	}
}

// Run owns the exclusion state; the scheduler only reads immutable snapshots.
func (e *Engine) Run(ctx context.Context) error {
	if !e.started.CompareAndSwap(false, true) {
		return errors.New("quota guard engine already running")
	}
	defer e.started.Store(false)
	if !e.cfg.Enabled {
		return nil
	}
	defer e.publish(false)
	pollCtx, cancel := context.WithCancel(ctx)
	var polls sync.WaitGroup
	defer func() { cancel(); polls.Wait() }()
	events := make(chan pollEvent)
	finished := make(chan struct{})
	var round *pollLog
	polling := false
	startPoll := func() {
		if polling || pollCtx.Err() != nil {
			return
		}
		polling = true
		polls.Go(func() {
			e.poll(pollCtx, events)
			select {
			case finished <- struct{}{}:
			case <-pollCtx.Done():
			}
		})
	}
	startPoll()
	tick := time.NewTicker(e.cfg.PollInterval)
	defer tick.Stop()
	for ctx.Err() == nil {
		e.runDue(ctx)
		e.publish(true)
		var timer *time.Timer
		var deadline <-chan time.Time
		if at := e.snapshot.Load().NextRelease; !at.IsZero() {
			timer = time.NewTimer(at.Sub(e.now()))
			deadline = timer.C
		}
		select {
		case <-ctx.Done():
		case <-tick.C:
			startPoll()
		case <-finished:
			if round != nil && ctx.Err() == nil {
				e.logPollCompleted(round)
			}
			round = nil
			polling = false
		case <-deadline:
		case observation := <-e.observations:
			if ctx.Err() == nil {
				e.runDue(ctx)
				e.applyQuota(ctx, observation)
			}
		case event := <-events:
			if ctx.Err() == nil {
				e.runDue(ctx)
				if event.listed {
					if e.logger != nil {
						round = newPollLog(event)
						event.pollID = round.id
					}
					e.applyAccounts(event)
				} else if event.skipped != nil {
					if round != nil {
						e.logQuotaSkip(round, *event.skipped)
					}
				} else if event.result != nil {
					result := *event.result
					if round != nil {
						result.pollID = round.id
					}
					decision := e.applyQuota(ctx, result)
					if round != nil {
						e.logQuotaCheck(round, result, decision)
					}
				}
			}
		}
		if timer != nil {
			timer.Stop()
		}
	}
	return nil
}

func (e *Engine) poll(ctx context.Context, out chan<- pollEvent) {
	send := func(event pollEvent) bool {
		select {
		case out <- event:
			return true
		case <-ctx.Done():
			return false
		}
	}
	started := e.now().UTC()
	request, cancel := context.WithTimeout(ctx, e.cfg.RequestTimeout)
	accounts, err := e.backend.List(request)
	cancel()
	if !send(pollEvent{listed: true, accounts: accounts, failure: err, started: started}) || err != nil {
		return
	}
	var workers sync.WaitGroup
	limit := make(chan struct{}, pollConcurrency)
	for _, account := range accounts {
		reason := pollSkipReason(account)
		var retryAt time.Time
		if reason == "" {
			retryAt = e.retryAt(account, e.now())
			if !retryAt.IsZero() {
				reason = skipRetryAfter
			}
		}
		if reason != "" {
			if e.logger != nil && !send(pollEvent{skipped: &pollSkip{account: account, reason: reason, retryAt: retryAt}}) {
				workers.Wait()
				return
			}
			continue
		}
		select {
		case limit <- struct{}{}:
		case <-ctx.Done():
			workers.Wait()
			return
		}
		workers.Go(func() {
			defer func() { <-limit }()
			at := e.now().UTC()
			request, cancel := context.WithTimeout(ctx, e.cfg.RequestTimeout)
			started := time.Now()
			windows, err := e.backend.Fetch(request, account, at)
			elapsed := time.Since(started)
			cancel()
			send(pollEvent{result: &quotaResult{account: account, windows: windows, checked: at, failure: err, elapsed: elapsed}})
		})
	}
	workers.Wait()
}

func (e *Engine) applyAccounts(event pollEvent) {
	e.lastPoll = event.started
	for key, until := range e.decisionLogs {
		if !event.started.Before(until) {
			delete(e.decisionLogs, key)
		}
	}
	if event.failure != nil {
		if e.listError == "" {
			fields := failureLogFields(event.failure)
			if event.pollID != "" {
				fields["poll_id"] = event.pollID
			}
			e.log("warn", "account_discovery_failed", "Could not list CPA accounts. Quota Guard will retry on the next poll.", fields)
		}
		e.listError = "Quota Guard could not list CPA accounts and will retry on the next poll. Check the CPA logs if this keeps happening."
		return
	}
	e.listError = ""
	nextRows := make(map[string]AccountStatus, len(event.accounts))
	inventory := make(map[string]quota.Account, len(event.accounts))
	for _, account := range event.accounts {
		key := accountKey(account)
		if key == "" {
			continue
		}
		name := strings.TrimSpace(account.Label)
		if name == "" {
			name = account.Name
		}
		if _, owned := e.state.Protections[key]; !owned && !quota.Supports(account) {
			continue
		}
		row := e.rows[key]
		row.ID, row.Name, row.Provider, row.Disabled, row.Discovered = account.ID, name, account.Provider, account.Disabled, true
		if account.Disabled {
			if row.Status != "manual_disabled" {
				row.previousStatus = row.Status
			}
			row.Status = "manual_disabled"
		} else {
			if row.Status == "manual_disabled" {
				row.Status = row.previousStatus
				row.previousStatus = ""
				if row.Status == "" || row.Status == "manual_disabled" {
					row.Status = "active"
				}
			}
			if row.Error == "" {
				row.Status = "active"
			}
		}
		nextRows[key] = row
		inventory[key] = account
	}
	// The native list can be incomplete (for example during startup or for a
	// disabled runtime-only credential). Keep unmatched exclusions until their scheduled release.
	for key, at := range e.releaseAt {
		if !event.started.Before(at.Add(quota.PassiveMaxAge)) {
			delete(e.releaseAt, key)
			delete(e.state.ReleaseWatermarks, key)
		}
	}
	for key := range e.lookupFailures {
		if _, exists := inventory[key]; !exists {
			delete(e.lookupFailures, key)
		}
	}
	e.rows = nextRows
	e.inventory = inventory
	for key, retry := range e.state.PollRetries {
		if !retry.Until.After(event.started) || (inventory[key].AuthIndex != "" && inventory[key].AuthIndex != retry.AuthIndex) {
			delete(e.state.PollRetries, key)
		}
	}
	e.syncPollRetries()
}

func (e *Engine) runDue(ctx context.Context) {
	now := e.now().UTC()
	for key, record := range e.state.Protections {
		if record.ReleaseAt.After(now) || ctx.Err() != nil {
			continue
		}
		previousReleased := e.state.ReleasedWindows
		previousWatermarks := e.state.ReleaseWatermarks
		e.state.ReleasedWindows = e.withReleasedWindows(record)
		e.state.ReleaseWatermarks = cloneReleaseWatermarks(e.state.ReleaseWatermarks)
		e.state.ReleaseWatermarks[key] = record.ReleaseAt
		if !e.update(key, nil, "") {
			e.state.ReleasedWindows = previousReleased
			e.state.ReleaseWatermarks = previousWatermarks
			break
		}
		// Ignore samples started before this release, not later observations.
		// The released windows stay ineligible until their provider reset changes.
		e.releaseAt[key] = record.ReleaseAt
	}
	for key, record := range e.pendingReleases {
		if !record.ReleaseAt.After(now) && ctx.Err() == nil {
			delete(e.pendingReleases, key)
			e.logProtection("exclusion_expired", "Quota Guard released the account from its routing exclusion as scheduled.", record, false, "")
		}
	}
}

func (e *Engine) applyQuota(ctx context.Context, result quotaResult) string {
	key := accountKey(result.account)
	row, exists := e.rows[key]
	a := e.inventory[key]
	if !exists || a.Name == "" || row.Disabled {
		return "account_unavailable"
	}
	if a.AuthIndex != "" && a.AuthIndex != result.account.AuthIndex {
		return "older_credential"
	}
	now := e.now().UTC()
	// Backoff constrains the next network call, not the observation order.
	// A newer usage observation or a due release does not cancel a 429.
	e.recordPollRetry(ctx, a, result, now)
	source := sourcePoll
	if result.passive {
		source = sourceResponse
	}
	if !result.checked.After(e.releaseAt[key]) {
		if result.passive {
			e.decisionLog(a, source, "before_last_release", "")
		}
		return "before_last_release"
	}
	record, alreadyExcluded := e.state.Protections[key]
	if alreadyExcluded && !record.ReleaseAt.After(now) {
		return "already_excluded"
	}
	if result.passive && (result.checked.After(now) || now.Sub(result.checked) >= quota.PassiveMaxAge) {
		e.decisionLog(a, source, "outside_observation_age_limit", "")
		return "outside_observation_age_limit"
	}
	if result.failure != nil {
		if result.checked.Before(row.LastChecked) {
			return "older_than_current_observation"
		}
		row.LastChecked = result.checked
		row.QuotaCheckIssue = ""
		reason := "lookup_failed"
		if errors.Is(result.failure, quota.ErrNoWindows) || errors.Is(result.failure, quota.ErrUnsupported) {
			reason = failureLogFields(result.failure)["reason"]
			row.Status, row.Error = "unmeasured", "The quota check returned no usable reading."
			if errors.Is(result.failure, quota.ErrNoWindows) {
				row.QuotaCheckIssue = issueNoQuotaReading
			}
			switch reason {
			case "xai_api_key":
				row.Status, row.Error = "unsupported", "Subscription quota checks are skipped for xAI API keys."
			case "xai_no_weekly_quota":
				row.Error = "Grok billing did not report a measurable weekly quota."
			}
			if !quota.SupportsResponseHeaders(a.Provider) {
				row.Windows = nil
			}
		} else {
			e.logLookupFailure(key, a, result)
			row.Status, row.Error = "error", "The quota check failed. Check the CPA logs for details."
			row.QuotaCheckIssue = issueLookupFailed
		}
		e.rows[key] = row
		return reason
	}
	var policy Policy
	if e.policy != nil {
		policy = e.policy.Active()
	}
	if result.checked.Before(policy.ActivatedAt) {
		if result.passive {
			e.decisionLog(a, source, "before_policy_change", "")
		}
		return "before_policy_change"
	}
	// Prefer the fresh readings since discovery; restored readings still
	// establish ordering for a passive event that arrives before any poll.
	previous := row.Windows
	if alreadyExcluded && len(previous) == 0 {
		previous = record.Windows
	}
	windows, measured := mergeWindows(previous, result, now, e.releaseAt[key])
	if !measured && (result.passive || result.checked.Before(row.LastChecked)) {
		if result.checked.Before(row.LastChecked) {
			if result.passive {
				e.decisionLog(a, source, "older_than_current_observation", "")
			}
			return "older_than_current_observation"
		}
		if result.passive {
			e.decisionLog(a, source, "no_new_measurement", "")
		}
		return "no_new_measurement"
	}
	if measured && e.lookupFailures[key] != "" && (!result.passive || e.retryAt(a, now).IsZero()) {
		delete(e.lookupFailures, key)
		fields := accountLogFields(a)
		fields["source"] = source
		if result.pollID != "" {
			fields["poll_id"] = result.pollID
		}
		e.log("info", "quota_lookup_recovered", "Quota measurements resumed after a lookup failure.", fields)
	}
	latestCheck := !result.checked.Before(row.LastChecked)
	row.LastChecked = latest(row.LastChecked, result.checked)
	row.Status, row.Error, row.QuotaCheckIssue, row.Windows = "active", "", "", windows
	at, reasons, decision := evaluateWindows(windows, policy, a.Provider, a.ID, e.cfg.ThresholdPercent, now, record.Reasons, e.releasedWindows(a), e.resetMatchTolerance())
	if len(windows) == 0 {
		row.Status, row.Error = "error", "The quota check returned no usable reading."
		row.QuotaCheckIssue = issueNoQuotaReading
	} else if !alreadyExcluded {
		switch decision {
		case "missing_future_reset":
			row.Status, row.Error = "error", "The low-quota reading had no provider reset time. Quota Guard did not schedule an exclusion."
		case "reset_elapsed":
			row.Status, row.Error = "error", "The provider reset time for the low-quota reading has already passed. Quota Guard did not schedule an exclusion."
		}
	}
	e.rows[key] = row
	if alreadyExcluded && at.IsZero() && latestCheck && result.account.AuthIndex == a.AuthIndex &&
		result.checked.After(latest(record.ExcludedAt, record.LastChecked)) && !result.checked.After(now) &&
		(!result.passive || e.isRecoveryResponse(a, result)) && protectionRecovered(record, windows, result, source) {
		return e.recoverProtection(ctx, key, record, result, policy, source)
	}
	if alreadyExcluded && !at.After(record.ReleaseAt) {
		if record.AuthIndex != a.AuthIndex {
			record.AuthIndex = a.AuthIndex
			if !e.update(key, &record, result.pollID) {
				return "state_save_failed"
			}
		}
		if result.passive {
			e.decisionLog(a, source, "already_excluded", "")
		}
		return "already_excluded"
	}
	if at.IsZero() {
		if result.passive && decision == "early_release_window" {
			e.decisionLog(a, source, decision, "")
		}
		return decision
	}
	if ctx.Err() != nil {
		return "canceled"
	}
	if e.saveError != "" {
		return "state_save_failed"
	}
	if alreadyExcluded {
		// Keep the measurements that established earlier reasons. A window
		// that was merely measured before but triggers for the first time now
		// must replace that old non-trigger snapshot.
		causes := slices.Clone(record.Windows)
		previousReasons := record.Reasons
		record.Reasons = append(slices.Clone(previousReasons), reasons...)
		for _, w := range windows {
			if !slices.Contains(reasons, w.ID) {
				continue
			}
			i := slices.IndexFunc(causes, func(c WindowStatus) bool { return c.ID == w.ID })
			switch {
			case i < 0:
				causes = append(causes, w)
			case !slices.Contains(previousReasons, w.ID),
				causes[i].Decision != "" && causes[i].Decision != "below_threshold":
				// Replace a non-trigger snapshot from this evaluation, and
				// repair records written by the old extension logic.
				causes[i] = w
			}
		}
		record.Windows, record.ReleaseAt, record.LastChecked = causes, at, latest(record.LastChecked, result.checked)
	} else {
		record = protection{ID: a.ID, AuthIndex: a.AuthIndex, Name: a.Name, Provider: a.Provider,
			ExcludedAt: now, ReleaseAt: at, Reasons: reasons, LastChecked: result.checked, Windows: windows}
	}
	// Order a durable exclusion against any concurrent authenticated save.
	// Neither operation can publish a decision under the other's revision.
	var committed bool
	commit := func() { committed = ctx.Err() == nil && e.update(key, &record, result.pollID) }
	if e.policy == nil {
		commit()
	} else if !e.policy.withRevision(policy.Revision, commit) {
		return "before_policy_change"
	}
	if !committed {
		if ctx.Err() != nil {
			return "canceled"
		}
		return "state_save_failed"
	}
	if finished := e.now(); !e.IsExcluded(a.ID, a.Provider, finished) {
		for _, w := range record.Windows {
			if slices.Contains(record.Reasons, w.ID) && w.ReleaseAt.Equal(at) && w.ResetAt.After(finished) {
				return "early_release_window"
			}
		}
		return "reset_elapsed"
	}
	if alreadyExcluded {
		return "exclusion_extended"
	}
	return "excluded"
}

func validPercent(percent float64) bool {
	return !math.IsNaN(percent) && percent >= 0 && percent <= 100
}

func currentReasons(record protection, now time.Time) []string {
	return slices.DeleteFunc(slices.Clone(record.Reasons), func(id string) bool {
		for _, w := range record.Windows {
			if w.ID == id && !w.ResetAt.IsZero() && !w.ResetAt.After(now) {
				return true
			}
		}
		return false
	})
}

func cloneReleasedWindows(released map[string][]releasedWindow) map[string][]releasedWindow {
	next := make(map[string][]releasedWindow, len(released))
	for key, windows := range released {
		next[key] = slices.Clone(windows)
	}
	return next
}

func (e *Engine) releasedWindows(a quota.Account) []releasedWindow {
	return e.state.ReleasedWindows[candidateKey(a.Provider, a.ID)]
}

// withReleasedWindows keeps each triggering window ineligible only for the
// provider reset that established its cutoff. A later reset can exclude again.
func (e *Engine) withReleasedWindows(record protection) map[string][]releasedWindow {
	key := candidateKey(record.Provider, record.ID)
	released := cloneReleasedWindows(e.state.ReleasedWindows)
	windows := slices.Clone(released[key])
	for _, window := range record.Windows {
		if !slices.Contains(record.Reasons, window.ID) || window.ResetAt.IsZero() {
			continue
		}
		replaced := false
		for i := range windows {
			if windows[i].WindowID == window.ID {
				windows[i].ResetAt = window.ResetAt
				replaced = true
				break
			}
		}
		if !replaced {
			windows = append(windows, releasedWindow{Provider: record.Provider, ID: record.ID, WindowID: window.ID, ResetAt: window.ResetAt})
		}
	}
	now := e.now().UTC()
	windows = slices.DeleteFunc(windows, func(window releasedWindow) bool { return !window.ResetAt.After(now) })
	if len(windows) == 0 {
		delete(released, key)
	} else {
		released[key] = windows
	}
	return released
}
