package main

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/quota"
)

func (p *plugin) handleUsage(raw []byte) ([]byte, *rpcError) {
	engine := p.active.Load()
	if engine == nil {
		return okEnvelope(struct{}{})
	}
	// Ignore client, billing and model data. Only normalized windows leave this callback.
	var usage struct {
		AuthID, AuthIndex, Provider string
		TraceID                     string
		RequestedAt                 time.Time
		Failed                      bool
		ResponseHeaders             http.Header
	}
	if err := json.Unmarshal(raw, &usage); err != nil {
		return nil, &rpcError{"invalid_request", "Invalid Quota Guard usage record"}
	}
	if usage.AuthID != "" && usage.AuthIndex != "" {
		windows, at := quota.FromResponseHeaders(usage.Provider, usage.ResponseHeaders, usage.RequestedAt, time.Now())
		if len(windows) != 0 {
			engine.Observe(quota.Account{ID: usage.AuthID, AuthIndex: usage.AuthIndex, Provider: usage.Provider}, windows, at, usage.RequestedAt, usage.TraceID, !usage.Failed)
		}
	}
	return okEnvelope(struct{}{})
}
