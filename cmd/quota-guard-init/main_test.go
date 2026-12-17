package main

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestInitializePreservesExistingSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.yaml")
	input := []byte(`# CPA config
server:
  port: 8317
plugins:
  enabled: true
  configs:
    quota-guard:
      enabled: false
      threshold_percent: 35 # keep override
      state_path: /data/state.json
      google_ultra_client_version: custom
      google_ultra_model_ids: [gemini-test]
    another-plugin:
      enabled: true
`)
	if err := os.WriteFile(path, input, 0o600); err != nil {
		t.Fatal(err)
	}
	if changed, err := initialize(path); err != nil || !changed {
		t.Fatalf("initialize: %v, %v", changed, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, fragment := range []string{"# CPA config", "# keep override", "port: 8317", "another-plugin:", "state_path: /data/state.json", "google_ultra_client_version: custom", "google_ultra_model_ids: [gemini-test]"} {
		if !bytes.Contains(raw, []byte(fragment)) {
			t.Errorf("missing %q", fragment)
		}
	}
	var cfg struct {
		Plugins struct {
			Configs map[string]struct {
				Enabled   bool
				Threshold int `yaml:"threshold_percent"`
				Poll      int `yaml:"poll_interval_seconds"`
				Timeout   int `yaml:"request_timeout_seconds"`
			}
		}
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		t.Fatal(err)
	}
	if got := cfg.Plugins.Configs["quota-guard"]; got.Enabled || got.Threshold != 35 || got.Poll != 300 || got.Timeout != 20 {
		t.Fatalf("wrong seeded settings: %+v", got)
	}
	if changed, err := initialize(path); err != nil || changed {
		t.Fatalf("second initialize: %v, %v", changed, err)
	}
	if reread, err := os.ReadFile(path); err != nil || !bytes.Equal(raw, reread) {
		t.Fatalf("changed on second run: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Fatalf("wrong config permissions: %v", info.Mode().Perm())
	}
}

func TestFillDefaultsAddsMissingPluginSection(t *testing.T) {
	out, err := fillDefaults([]byte("plugins:\n  enabled: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := "plugins:\n  enabled: true\n  configs:\n    quota-guard:\n      threshold_percent: 20\n      poll_interval_seconds: 300\n      request_timeout_seconds: 20\n"
	if string(out) != want {
		t.Fatalf("wrong new section:\n%s", out)
	}
}

func TestFillDefaultsRejectsAmbiguousConfig(t *testing.T) {
	for _, input := range []string{
		"plugins: [invalid]\n",
		"plugins: {}\nplugins: {}\n",
		"defaults: &defaults {threshold_percent: 40}\nplugins: {configs: {quota-guard: {<<: *defaults}}}\n",
		"plugins: {}\n---\nplugins: {}\n",
	} {
		if _, err := fillDefaults([]byte(input)); err == nil {
			t.Errorf("accepted %q", input)
		}
	}
}
