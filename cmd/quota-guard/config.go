package main

import (
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/guard"
	"gopkg.in/yaml.v3"
)

const pluginID = "quota-guard"

type pluginConfig struct {
	Guard              guard.Config
	GoogleUltraVersion string
	GoogleUltraModels  []string
}

func (cfg pluginConfig) equal(other pluginConfig) bool {
	return cfg.Guard == other.Guard && cfg.GoogleUltraVersion == other.GoogleUltraVersion && slices.Equal(cfg.GoogleUltraModels, other.GoogleUltraModels)
}

type yamlConfig struct {
	Enabled               *bool     `yaml:"enabled"`
	ThresholdPercent      yaml.Node `yaml:"threshold_percent"`
	StatePath             *string   `yaml:"state_path"`
	PollIntervalSeconds   yaml.Node `yaml:"poll_interval_seconds"`
	RequestTimeoutSeconds yaml.Node `yaml:"request_timeout_seconds"`
	GoogleUltraVersion    string    `yaml:"google_ultra_client_version"`
	GoogleUltraModels     []string  `yaml:"google_ultra_model_ids"`
}

func parseConfig(raw []byte) (pluginConfig, error) {
	cfg := pluginConfig{Guard: guard.DefaultConfig()}
	// CPA populates enabled for its native plugins. Without that explicit opt-in,
	// even a direct ABI caller must not start filtering routing candidates.
	cfg.Guard.Enabled = false
	var opts yamlConfig
	// Unknown keys include host-owned settings like priority and store.
	// Do not surface YAML parser errors, which can quote input values.
	if err := yaml.Unmarshal(raw, &opts); err != nil {
		return cfg, errors.New("Could not read the Quota Guard configuration. Check the YAML syntax and setting value types.")
	}
	if opts.Enabled != nil {
		cfg.Guard.Enabled = *opts.Enabled
	}
	// yaml.v3 coerces fractional numbers into int fields. Validate the YAML
	// type explicitly so the same whole-number rule applies in the UI and YAML.
	if node := &opts.ThresholdPercent; node.Kind != 0 && node.ShortTag() != "!!null" {
		if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!int" || node.Decode(&cfg.Guard.ThresholdPercent) != nil {
			return cfg, errors.New("threshold_percent must be a whole number between 1 and 100")
		}
	}
	var err error
	if opts.StatePath != nil {
		cfg.Guard.StatePath = strings.TrimSpace(*opts.StatePath)
	}
	if cfg.Guard.StatePath == "" || strings.ContainsRune(cfg.Guard.StatePath, 0) {
		return cfg, errors.New("state_path must be a valid path to a file CPA can write")
	}
	cfg.Guard.StatePath, err = filepath.Abs(cfg.Guard.StatePath)
	if err != nil {
		return cfg, errors.New("could not resolve state_path; try an absolute file path")
	}
	if value, present, err := wholeSeconds(&opts.PollIntervalSeconds, "poll_interval_seconds"); err != nil {
		return cfg, err
	} else if present {
		cfg.Guard.PollInterval, err = seconds("poll_interval_seconds", value, 60)
		if err != nil {
			return cfg, err
		}
	}
	if value, present, err := wholeSeconds(&opts.RequestTimeoutSeconds, "request_timeout_seconds"); err != nil {
		return cfg, err
	} else if present {
		cfg.Guard.RequestTimeout, err = seconds("request_timeout_seconds", value, 1)
		if err != nil {
			return cfg, err
		}
	}
	cfg.GoogleUltraVersion = strings.TrimSpace(opts.GoogleUltraVersion)
	for _, model := range opts.GoogleUltraModels {
		model = strings.TrimSpace(model)
		if model == "" || model == "." || model == ".." || strings.ContainsFunc(model, func(c rune) bool {
			return !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-')
		}) {
			return cfg, errors.New("google_ultra_model_ids must contain valid CPA model IDs")
		}
		cfg.GoogleUltraModels = append(cfg.GoogleUltraModels, model)
	}
	return cfg, cfg.Guard.Validate()
}

func wholeSeconds(node *yaml.Node, field string) (int64, bool, error) {
	if node.Kind == 0 || node.ShortTag() == "!!null" {
		return 0, false, nil
	}
	var value int64
	if node.Kind != yaml.ScalarNode || node.ShortTag() != "!!int" || node.Decode(&value) != nil {
		return 0, true, fmt.Errorf("%s must be a whole number of seconds", field)
	}
	return value, true, nil
}

func seconds(field string, value, minimum int64) (time.Duration, error) {
	if value < minimum {
		return 0, fmt.Errorf("%s must be at least %d seconds", field, minimum)
	}
	if value > math.MaxInt64/int64(time.Second) {
		return 0, fmt.Errorf("%s is too large; enter at most %d seconds", field, math.MaxInt64/int64(time.Second))
	}
	return time.Duration(value) * time.Second, nil
}
