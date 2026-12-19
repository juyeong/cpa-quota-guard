package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/cpa"
	"github.com/juyeong/cpa-quota-guard/internal/guard"
)

const (
	// CPA v8.1.0 advertises schema 10 and implements the callbacks and
	// scheduler exclusion fields used by Quota Guard.
	minSchemaVersion uint32 = 10
	// The latest JSON schema checked against CPA v8.1.24.
	maxSchemaVersion uint32 = 13
)

// pluginVersion is overridden by release builds with -ldflags -X.
var pluginVersion = "0.2.1"

// Registration can run before CPA installs the runtime auth manager. Exclusions
// are restored synchronously; defer only the first inventory read.
const discoveryDelay = time.Second

const (
	methodRegister           = "plugin.register"
	methodReconfigure        = "plugin.reconfigure"
	methodQuiesce            = "plugin.quiesce"
	methodShutdown           = "plugin.shutdown"
	methodManagementRegister = "management.register"
	methodManagementHandle   = "management.handle"
	methodSchedulerPick      = "scheduler.pick"
	methodUsageHandle        = "usage.handle"
)

type plugin struct {
	mu          sync.Mutex
	host        cpa.Host
	cfg         pluginConfig
	configured  bool
	quiesced    bool
	closed      bool
	engine      *guard.Engine
	active      atomic.Pointer[guard.Engine]
	worker      *worker
	policy      *guard.PolicyStore
	policyError string
	configError string
}

type worker struct {
	cancel context.CancelFunc
	done   chan struct{}
	failed atomic.Bool
}

type envelope struct {
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func okEnvelope(value any) ([]byte, *rpcError) {
	raw, err := json.Marshal(value)
	if err != nil {
		return nil, &rpcError{"plugin_error", "Could not encode Quota Guard response"}
	}
	body, _ := json.Marshal(envelope{OK: true, Result: raw})
	return body, nil
}

func errorEnvelope(code, message string) []byte {
	body, _ := json.Marshal(envelope{Error: &rpcError{Code: code, Message: message}})
	return body
}

type lifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

type configField struct {
	Name        string
	Type        string
	Default     any
	Description string
}

type metadata struct {
	Name             string
	Version          string
	Author           string
	GitHubRepository string
	ConfigFields     []configField
}

type capabilities struct {
	ManagementAPI             bool `json:"management_api"`
	Scheduler                 bool `json:"scheduler"`
	SchedulerAcrossPriorities bool `json:"scheduler_across_priorities"`
	UsagePlugin               bool `json:"usage_plugin"`
}

type registration struct {
	SchemaVersion uint32       `json:"schema_version"`
	Metadata      metadata     `json:"metadata"`
	Capabilities  capabilities `json:"capabilities"`
}

func registrationInfo(schemaVersion uint32) registration {
	defaults := guard.DefaultConfig()
	return registration{
		SchemaVersion: schemaVersion,
		Metadata: metadata{
			Name:             "Quota Guard",
			Version:          pluginVersion,
			Author:           "juyeong",
			GitHubRepository: "https://github.com/juyeong/cpa-quota-guard",
			ConfigFields: []configField{
				{"threshold_percent", "integer", defaults.ThresholdPercent, fmt.Sprintf("Default: %d%%. Enter a whole number from 1 to 100. When no policy rule applies, only remaining quota below this threshold can trigger an exclusion. Scheduled releases stay unchanged.", defaults.ThresholdPercent)},
				{"poll_interval_seconds", "integer", defaults.PollInterval / time.Second, fmt.Sprintf("Default: %d seconds. Time between quota polls. Enter at least 60 seconds.", defaults.PollInterval/time.Second)},
				{"request_timeout_seconds", "integer", defaults.RequestTimeout / time.Second, fmt.Sprintf("Default: %d seconds. Time limit for account discovery and, separately, for each complete account quota check. Enter at least 1 second.", defaults.RequestTimeout/time.Second)},
			},
		},
		Capabilities: capabilities{ManagementAPI: true, Scheduler: true, SchedulerAcrossPriorities: true, UsagePlugin: true},
	}
}

func (p *plugin) call(method string, raw []byte) ([]byte, *rpcError) {
	switch method {
	case methodRegister, methodReconfigure:
		var req lifecycleRequest
		if len(raw) != 0 && json.Unmarshal(raw, &req) != nil {
			return nil, &rpcError{"invalid_request", "Invalid Quota Guard lifecycle request"}
		}
		// CPA advertises its maximum supported RPC schema in lifecycle requests.
		// Refuse older, unverified hosts before starting the filter or poller.
		if req.SchemaVersion < minSchemaVersion {
			message := fmt.Sprintf("Quota Guard requires CPA plugin schema %d or newer; host advertised %d", minSchemaVersion, req.SchemaVersion)
			return nil, &rpcError{"unsupported_schema", message}
		}
		cfg, err := parseConfig(req.ConfigYAML)
		if err != nil {
			return nil, &rpcError{"invalid_config", err.Error()}
		}
		if err := p.configure(cfg); err != nil {
			return nil, err
		}
		return okEnvelope(registrationInfo(min(req.SchemaVersion, maxSchemaVersion)))
	case methodQuiesce:
		p.quiesce()
		return okEnvelope(struct{}{})
	case methodShutdown:
		p.shutdown()
		return okEnvelope(struct{}{})
	case methodManagementRegister:
		return okEnvelope(managementRoutes())
	case methodManagementHandle:
		return p.handleManagement(raw)
	case methodSchedulerPick:
		return p.pick(raw)
	case methodUsageHandle:
		return p.handleUsage(raw)
	default:
		return nil, &rpcError{"unknown_method", "Unrecognized Quota Guard method"}
	}
}

func (p *plugin) configure(cfg pluginConfig) *rpcError {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return &rpcError{"plugin_closed", "Quota Guard is shut down"}
	}
	if p.configured && !p.quiesced && p.cfg.equal(cfg) && p.configError == "" && p.policyError == "" &&
		(p.worker == nil || !p.worker.failed.Load()) {
		return nil
	}
	logger := hostLogger(p.host)
	if !cfg.Guard.Enabled {
		p.active.Store(nil)
		p.stopWorkerLocked()
		p.cfg, p.configured, p.quiesced = cfg, true, false
		p.engine, p.policy, p.configError, p.policyError = nil, nil, "", ""
		return nil
	}

	// Join the old worker before reading its state file. Keep the old atomic
	// filter installed until there is a replacement or the plugin is disabled.
	previous, previousWorker := p.engine, p.worker
	p.stopWorkerLocked()
	reject := func(message string) *rpcError {
		logger("error", "configuration_not_applied", message, nil)
		p.configError = message
		if !p.quiesced && previousWorker != nil && !previousWorker.failed.Load() {
			p.startWorkerLocked(previous)
		}
		return &rpcError{"invalid_config", message}
	}
	policy, policyError := p.policy, p.policyError
	if policy == nil || p.cfg.Guard.StatePath != cfg.Guard.StatePath {
		var err error
		policy, err = guard.OpenPolicy(policyFile(cfg.Guard.StatePath))
		policyError = ""
		if err != nil {
			policyError = "Quota Guard could not load its policy. Make sure <state_path>.policy.json is readable by CPA and contains a valid Quota Guard policy, then restart CPA. Check the CPA logs for details."
			logger("error", "policy_load_failed", policyError, nil)
		}
	}
	client, err := cpa.New(p.host)
	var engine *guard.Engine
	var message string
	if err == nil {
		client = client.WithGoogleUltraMetadata(cfg.GoogleUltraVersion, cfg.GoogleUltraModels)
		engine, err = guard.NewWithPolicy(cfg.Guard, client, logger, policy)
		if errors.Is(err, guard.ErrLegacyState) {
			message = "Quota Guard found an older state file. In CPA, review and manually restore any accounts the earlier build disabled. Then archive the old state file and restart CPA."
		} else if err != nil {
			message = "Quota Guard could not load its state. Check that state_path points to a readable, valid Quota Guard state file, then restart CPA."
		}
	} else {
		message = "Quota Guard could not connect to CPA’s native plugin interface. Check that your CPA build supports native plugins."
	}
	if engine != nil && previous != nil && !engine.PreservesExclusions(previous, time.Now()) {
		return reject("The new state file would remove active exclusions. Keep using the current state file or migrate it while CPA is stopped.")
	}
	if engine != nil && policyError != "" {
		if previous != nil && p.policy != nil {
			message, engine = policyError, nil
		} else {
			// Restore known deadlines, but do not apply defaults in place of a
			// policy that could not be read. Filtering expires normally.
			p.cfg, p.configured, p.quiesced = cfg, true, false
			p.engine, p.policy, p.configError, p.policyError = engine, nil, "", policyError
			p.active.Store(engine)
			return nil
		}
	}
	if engine == nil {
		if previous != nil {
			// Keep the last working configuration and its in-memory exclusions.
			return reject(message)
		}
		logger("error", "configuration_not_applied", message, nil)
		p.cfg, p.configured, p.quiesced = cfg, true, false
		p.configError, p.policy, p.policyError = message, policy, policyError
		return nil
	}
	p.cfg, p.configured, p.quiesced = cfg, true, false
	p.engine, p.policy, p.configError, p.policyError = engine, policy, "", ""
	p.active.Store(engine)
	p.startWorkerLocked(engine)
	return nil
}

func (p *plugin) startWorkerLocked(engine *guard.Engine) {
	logger := hostLogger(p.host)
	ctx, cancel := context.WithCancel(context.Background())
	w := &worker{cancel: cancel, done: make(chan struct{})}
	p.worker = w
	go func() {
		defer close(w.done)
		// Never let a panic in the worker escape into the host
		// process or leak error text returned by a remote service.
		workerFailed := func() {
			w.failed.Store(true)
			logger("error", "worker_stopped", "The Quota Guard worker stopped unexpectedly. Existing exclusions keep their scheduled releases, but no new exclusions will be added.", nil)
		}
		defer func() {
			if recover() != nil {
				workerFailed()
			}
		}()
		start := time.NewTimer(discoveryDelay)
		defer start.Stop()
		select {
		case <-ctx.Done():
			return
		case <-start.C:
		}
		if err := engine.Run(ctx); err != nil && ctx.Err() == nil {
			workerFailed()
		}
	}()
}

func (p *plugin) stopWorkerLocked() {
	if w := p.worker; w != nil {
		w.cancel()
		<-w.done
		p.worker = nil
	}
}

func (p *plugin) quiesce() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.quiesced = true
	p.active.Store(nil)
	p.stopWorkerLocked()
}

func (p *plugin) shutdown() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.closed = true
	p.active.Store(nil)
	p.stopWorkerLocked()
	p.engine = nil
	p.policy = nil
	p.host = nil
}
