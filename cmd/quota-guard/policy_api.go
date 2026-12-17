package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/guard"
)

const (
	policyPath    = "/plugins/" + pluginID + "/policy"
	evaluatePath  = "/plugins/" + pluginID + "/evaluate"
	maxPolicyBody = 512 << 10
)

// Derive a unique sibling per configured state file, including in installations
// that run multiple CPA instances in the same directory.
func policyFile(statePath string) string { return statePath + ".policy.json" }

type policyTarget struct {
	Provider  string   `json:"provider"`
	AccountID string   `json:"account_id"`
	Name      string   `json:"name"`
	WindowIDs []string `json:"window_ids"`

	// windowKinds carries semantic classes for defaults without exposing
	// provider-specific metadata in the Plugin Pages API.
	windowKinds map[string]string
}

type policyView struct {
	Revision              string                    `json:"revision"`
	Threshold             int                       `json:"threshold_percent"`
	MinThreshold          int                       `json:"min_threshold_percent"`
	MaxThreshold          int                       `json:"max_threshold_percent"`
	MinReleaseMinutes     int                       `json:"min_release_before_reset_minutes"`
	MaxReleaseMinutes     int                       `json:"max_release_before_reset_minutes"`
	ReleaseDefaults       map[string]int            `json:"release_defaults"`
	WindowReleaseDefaults map[string]map[string]int `json:"window_release_defaults"`
	Rules                 []guard.Rule              `json:"rules"`
	Targets               []policyTarget            `json:"targets"`
}

// Include defaults for saved windows even if they are no longer discoverable.
func policyWindowDefaults(targets []policyTarget, rules []guard.Rule) map[string]map[string]int {
	defaults := make(map[string]map[string]int)
	add := func(provider, window, kind string) {
		if window == "" {
			return
		}
		windows := defaults[provider]
		if windows == nil {
			windows = make(map[string]int)
			defaults[provider] = windows
		}
		if _, exists := windows[window]; !exists {
			minutes := guard.DefaultReleaseMinutes(provider, window)
			if kind != "" {
				minutes = guard.DefaultReleaseMinutes(provider, kind)
			}
			windows[window] = minutes
		}
	}
	for _, t := range targets {
		for _, window := range t.WindowIDs {
			add(t.Provider, window, t.windowKinds[window])
		}
	}
	for _, r := range rules {
		add(r.Provider, r.WindowID, "")
	}
	return defaults
}

func policyTargets(snapshot guard.Snapshot) []policyTarget {
	type key struct{ provider, account string }
	targets := make([]policyTarget, 0, len(snapshot.Accounts))
	index := make(map[key]int)
	for _, a := range snapshot.Accounts {
		if !a.Discovered {
			continue // A restored record alone does not prove the account is connected.
		}
		provider := strings.ToLower(strings.TrimSpace(a.Provider))
		k := key{provider, a.ID}
		i, exists := index[k]
		if !exists {
			i = len(targets)
			index[k] = i
			targets = append(targets, policyTarget{Provider: provider, AccountID: a.ID, Name: a.Name, WindowIDs: []string{}, windowKinds: map[string]string{}})
		}
		for _, window := range a.Windows {
			if guard.StablePolicyWindow(provider, window.ID, window.Kind) && !slices.Contains(targets[i].WindowIDs, window.ID) {
				targets[i].WindowIDs = append(targets[i].WindowIDs, window.ID)
				if window.Kind != "" {
					targets[i].windowKinds[window.ID] = window.Kind
				}
			}
		}
	}
	for i := range targets {
		slices.Sort(targets[i].WindowIDs)
	}
	return targets
}

var errPolicyTarget = errors.New("For a new or edited rule, choose a quota window Quota Guard has measured for that provider or account. You can keep or remove a rule whose window is no longer available.")

func validateRuleTargets(targets []policyTarget, current, next guard.Policy) error {
	type selector struct{ provider, account, window string }
	existing := make(map[selector]guard.Rule, len(current.Rules))
	for _, r := range current.Rules {
		existing[selector{r.Provider, r.AccountID, r.WindowID}] = r
	}
	for _, r := range next.Rules {
		if previous, ok := existing[selector{r.Provider, r.AccountID, r.WindowID}]; ok && r.Equal(previous) {
			continue
		}
		if !slices.ContainsFunc(targets, func(t policyTarget) bool {
			return t.Provider == r.Provider && (r.AccountID == "" || r.AccountID == t.AccountID) &&
				slices.Contains(t.WindowIDs, r.WindowID)
		}) {
			return errPolicyTarget
		}
	}
	return nil
}

func decodePolicyBody(body []byte, dst any) bool {
	if len(body) == 0 || len(body) > maxPolicyBody {
		return false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	return decoder.Decode(dst) == nil && decoder.Decode(new(any)) == io.EOF
}

func jsonResponse(status int, value any) ([]byte, *rpcError) {
	body, err := json.Marshal(value)
	if err != nil {
		return nil, &rpcError{"plugin_error", "Could not encode Quota Guard response"}
	}
	return response(status, "application/json; charset=utf-8", body)
}

func policyProblem(status int, message string) ([]byte, *rpcError) {
	return jsonResponse(status, struct {
		Error string `json:"error"`
	}{message})
}

func (p *plugin) handlePolicy(req managementRequest) ([]byte, *rpcError) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.policy == nil || p.engine == nil || p.closed || p.quiesced {
		return policyProblem(http.StatusServiceUnavailable, "Quota policy is unavailable. Check that Quota Guard is enabled, then check its status and the CPA logs for errors.")
	}
	snapshot := p.engine.Snapshot()
	targets := policyTargets(snapshot)
	view := func(policy guard.Policy) ([]byte, *rpcError) {
		return jsonResponse(http.StatusOK, policyView{
			Revision: policy.Revision, Threshold: snapshot.ThresholdPercent, MinThreshold: guard.MinThresholdPercent, MaxThreshold: guard.MaxThresholdPercent,
			MinReleaseMinutes: guard.MinReleaseBeforeResetMinutes, MaxReleaseMinutes: guard.MaxReleaseBeforeResetMinutes,
			ReleaseDefaults:       map[string]int{"five_hour": guard.FiveHourReleaseMinutes, "weekly": guard.WeeklyReleaseMinutes, "other": guard.OtherReleaseMinutes},
			WindowReleaseDefaults: policyWindowDefaults(targets, policy.Rules),
			Rules:                 append([]guard.Rule{}, policy.Rules...), Targets: targets,
		})
	}
	validate := func(current, next guard.Policy) error { return validateRuleTargets(targets, current, next) }
	current := p.policy.Current()
	switch {
	case req.Path == managementPrefix+policyPath && req.Method == http.MethodGet:
		return view(current)
	case req.Path == managementPrefix+policyPath && req.Method == http.MethodPut:
		var form struct {
			Revision string       `json:"revision"`
			Rules    []guard.Rule `json:"rules"`
		}
		if !decodePolicyBody(req.Body, &form) || form.Revision == "" || form.Rules == nil {
			return policyProblem(http.StatusBadRequest, "Send valid JSON with the current revision and a rules array. Use an empty array to clear all rules.")
		}
		if current.Revision != form.Revision {
			return policyProblem(http.StatusConflict, "The policy changed since you loaded it. Reload the policy before saving again.")
		}
		if _, err := guard.NewPolicy(form.Rules); err != nil {
			return policyProblem(http.StatusBadRequest, err.Error())
		}
		updated, err := p.policy.Save(form.Revision, form.Rules, validate)
		switch {
		case errors.Is(err, guard.ErrPolicyConflict):
			return policyProblem(http.StatusConflict, "The policy changed since you loaded it. Reload the policy before saving again.")
		case errors.Is(err, errPolicyTarget):
			return policyProblem(http.StatusBadRequest, errPolicyTarget.Error())
		case err != nil:
			hostLogger(p.host)("error", "policy_save_failed", "Could not save the quota policy. The previous policy remains active.", nil)
			return policyProblem(http.StatusInternalServerError, "Could not save the quota policy. The previous policy remains active. Make sure CPA can write to <state_path>.policy.json and its directory, then try again.")
		}
		if updated.Revision != current.Revision {
			hostLogger(p.host)("info", "policy_saved", "Quota policy saved. It applies to new measurements. Scheduled releases are unchanged.", nil)
		}
		return view(updated)
	case req.Path == managementPrefix+evaluatePath && req.Method == http.MethodPost:
		var form struct {
			Provider  string       `json:"provider"`
			AccountID string       `json:"account_id"`
			Rules     []guard.Rule `json:"rules"`
		}
		if !decodePolicyBody(req.Body, &form) || form.Rules == nil || form.Provider == "" || form.AccountID == "" {
			return policyProblem(http.StatusBadRequest, "Send valid JSON with a provider, an account ID, and a rules array. The array can be empty.")
		}
		draft, err := guard.NewPolicy(form.Rules)
		if err != nil {
			return policyProblem(http.StatusBadRequest, err.Error())
		}
		if err := validate(current, draft); err != nil {
			return policyProblem(http.StatusBadRequest, errPolicyTarget.Error())
		}
		i := slices.IndexFunc(snapshot.Accounts, func(a guard.AccountStatus) bool {
			return a.ID == form.AccountID && strings.EqualFold(a.Provider, form.Provider)
		})
		if i < 0 {
			return policyProblem(http.StatusNotFound, "Quota Guard could not find that account in its latest status. Refresh status and select an account again.")
		}
		return jsonResponse(http.StatusOK, guard.EvaluateCached(snapshot, snapshot.Accounts[i], draft, time.Now().UTC()))
	default:
		return policyProblem(http.StatusNotFound, "Quota Guard does not support this method for the requested endpoint.")
	}
}
