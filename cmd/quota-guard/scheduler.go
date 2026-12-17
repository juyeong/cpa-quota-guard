package main

import (
	"encoding/json"
	"time"
)

type schedulerPickRequest struct {
	Provider   string
	Candidates []struct {
		ID       string
		Provider string
	}
}

type schedulerPickResponse struct {
	Handled           bool     `json:"handled"`
	ExcludeCandidates []string `json:"exclude_candidates,omitempty"`
}

func (p *plugin) pick(raw []byte) ([]byte, *rpcError) {
	result := schedulerPickResponse{}
	engine := p.active.Load()
	if engine == nil {
		return okEnvelope(result)
	}
	var request schedulerPickRequest
	if err := json.Unmarshal(raw, &request); err != nil {
		return nil, &rpcError{"invalid_request", "Invalid Quota Guard scheduler request"}
	}
	now := time.Now()
	for _, candidate := range request.Candidates {
		provider := candidate.Provider
		if provider == "" {
			provider = request.Provider
		}
		if engine.IsExcluded(candidate.ID, provider, now) {
			result.ExcludeCandidates = append(result.ExcludeCandidates, candidate.ID)
		}
	}
	// Handled remains false: CPA chooses from the remaining candidates or
	// returns its normal no-auth error when every candidate was excluded.
	return okEnvelope(result)
}
