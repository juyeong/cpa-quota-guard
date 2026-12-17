package guard

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestPolicyResolve(t *testing.T) {
	p, err := NewPolicy([]Rule{
		{Provider: " CoDeX ", WindowID: "weekly", ThresholdPercent: 30},
		{Provider: "codex", AccountID: "a.JSON", WindowID: "weekly", ThresholdPercent: 50},
		{Provider: "x-ai", WindowID: "weekly", ThresholdPercent: 60},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := p.Rules[0].Provider; got != "codex" {
		t.Fatalf("canonical provider = %q", got)
	}
	for _, tt := range []struct {
		provider, account, window string
		want                      int
		source                    string
	}{
		{" CODEX ", "a.JSON", "weekly", 50, "account_window"},
		{"codex", "a.JSON", "short", 15, "global"},
		{"codex", "a.JSON", "", 15, "global"},
		{"codex", "a.json", "weekly", 30, "provider_window"},
		{"codex", "other", "Weekly", 15, "global"},
		{"claude", "a.JSON", "weekly", 15, "global"},
		{"", "", "", 15, "global"},
		{"X-AI", "", "weekly", 60, "provider_window"},
		{"xai", "", "weekly", 15, "global"},
	} {
		if got, source := p.Resolve(tt.provider, tt.account, tt.window, 15); got != tt.want || source != tt.source {
			t.Errorf("Resolve(%q, %q, %q) = (%d, %q), want (%d, %q)", tt.provider, tt.account, tt.window, got, source, tt.want, tt.source)
		}
	}
	if got, source := (Policy{}).Resolve("codex", "a.JSON", "short", 15); got != 15 || source != "global" {
		t.Errorf("fallback = (%d, %q)", got, source)
	}
}

func TestNewPolicyValidation(t *testing.T) {
	for _, tt := range []struct {
		name  string
		rules []Rule
	}{
		{"below range", []Rule{{Provider: "codex", WindowID: "weekly", ThresholdPercent: MinThresholdPercent - 1}}},
		{"above range", []Rule{{Provider: "codex", WindowID: "weekly", ThresholdPercent: MaxThresholdPercent + 1}}},
		{"global rule", []Rule{{ThresholdPercent: 25}}},
		{"missing provider window", []Rule{{Provider: "codex", ThresholdPercent: 25}}},
		{"missing account window", []Rule{{Provider: "codex", AccountID: "acct", ThresholdPercent: 25}}},
		{"blank window", []Rule{{Provider: "codex", WindowID: " ", ThresholdPercent: 25}}},
		{"blank provider", []Rule{{Provider: " ", ThresholdPercent: 25}}},
		{"unscoped account", []Rule{{AccountID: "acct", ThresholdPercent: 25}}},
		{"unscoped window", []Rule{{WindowID: "weekly", ThresholdPercent: 25}}},
		{"blank account", []Rule{{Provider: "codex", AccountID: " ", ThresholdPercent: 25}}},
		{"window control character", []Rule{{Provider: "codex", WindowID: "weekly\x00", ThresholdPercent: 25}}},
		{"trimmed provider control characters", []Rule{{Provider: "\tcodex\n", ThresholdPercent: 25}}},
		{"invalid UTF-8", []Rule{{Provider: "\xff", ThresholdPercent: 25}}},
		{"oversized selector", []Rule{{Provider: "codex", AccountID: strings.Repeat("a", maxPolicySelectorSize+1), ThresholdPercent: 25}}},
		{"too many rules", make([]Rule, maxPolicyRules+1)},
		{"duplicate after normalization", []Rule{
			{Provider: "codex", AccountID: "a", WindowID: "short", ThresholdPercent: MinThresholdPercent},
			{Provider: " CODEX ", AccountID: "a", WindowID: "short", ThresholdPercent: MaxThresholdPercent},
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if _, err := NewPolicy(tt.rules); err == nil {
				t.Fatal("expected validation error")
			}
		})
	}
	if _, err := NewPolicy([]Rule{{Provider: "claude", WindowID: "five-hour", ThresholdPercent: MinThresholdPercent}, {Provider: "codex", WindowID: "weekly", ThresholdPercent: MaxThresholdPercent}}); err != nil {
		t.Fatalf("range endpoints should be valid: %v", err)
	}
}

func TestPolicyStoreSaveAndReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "plugins", "policy.json")
	s := openTestPolicy(t, path)
	initial := s.Current()
	if initial.Revision == "" || initial.Rules == nil || len(initial.Rules) != 0 || !initial.ActivatedAt.IsZero() {
		t.Fatalf("initial policy = %+v", initial)
	}
	unchanged, err := s.Save(initial.Revision, nil, nil)
	if err != nil || !reflect.DeepEqual(unchanged, initial) {
		t.Fatalf("empty save = %+v, %v", unchanged, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("initial or no-op save touched disk: %v", err)
	}

	rules := []Rule{{Provider: "claude", WindowID: "five-hour", ThresholdPercent: 12}, {Provider: " CODEX ", AccountID: "X", WindowID: "weekly", ThresholdPercent: 90}}
	before := time.Now()
	p, err := s.Save(initial.Revision, rules, nil)
	if err != nil {
		t.Fatal(err)
	}
	if p.Revision == initial.Revision || p.ActivatedAt.Before(before) || p.ActivatedAt.After(time.Now()) {
		t.Fatalf("save did not activate a new revision: %+v", p)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); runtime.GOOS != "windows" && got != 0o600 {
		t.Errorf("file permissions = %04o", got)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"version": 1`, `"revision": "` + p.Revision + `"`, `"provider": "codex"`, `"account_id": "X"`, `"window_id": "weekly"`, `"threshold_percent": 90`} {
		if !strings.Contains(string(data), want) {
			t.Errorf("disk policy does not contain %s: %s", want, data)
		}
	}
	public, err := json.Marshal(p)
	if err != nil || strings.Contains(strings.ToLower(string(public)), "activated") {
		t.Fatalf("policy JSON = %s, %v", public, err)
	}

	unchanged, err = s.Save(p.Revision, []Rule{rules[1], rules[0]}, func(_, _ Policy) error {
		t.Error("semantic no-op should not validate targets")
		return nil
	})
	if err != nil || !reflect.DeepEqual(unchanged, p) {
		t.Fatalf("no-op save = %+v, %v; want %+v", unchanged, err, p)
	}
	if _, err = s.Save(initial.Revision, rules, nil); !errors.Is(err, ErrPolicyConflict) {
		t.Fatalf("stale save error = %v", err)
	}
	if err := os.WriteFile(path, []byte("broken on disk"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, source := s.Active().Resolve("codex", "X", "weekly", 15); got != 90 || source != "account_window" {
		t.Fatalf("runtime reloaded policy: (%d, %q)", got, source)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	reopened := openTestPolicy(t, path).Current()
	if reopened.Revision != p.Revision || reopened.ActivatedAt.Before(p.ActivatedAt) || !reflect.DeepEqual(reopened.Rules, p.Rules) {
		t.Fatalf("reopened = %+v, want persisted %+v with fresh cutover", reopened, p)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	// Clearing after a change is a new version, not a return to the initial one.
	cleared, err := s.Save(p.Revision, nil, nil)
	if err != nil || cleared.Revision == initial.Revision || cleared.Revision == p.Revision || len(cleared.Rules) != 0 {
		t.Fatalf("clear = %+v, %v", cleared, err)
	}
	replacement, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		if !os.SameFile(info, replacement) {
			t.Fatal("save did not preserve the destination file on Windows")
		}
	} else if os.SameFile(info, replacement) || replacement.Mode().Perm() != 0o600 {
		t.Fatalf("save did not replace the original with a 0600 file: %04o", replacement.Mode().Perm())
	}
	if got := openTestPolicy(t, path).Current(); got.Revision != cleared.Revision || got.Rules == nil || len(got.Rules) != 0 {
		t.Fatalf("reopened clear = %+v", got)
	}
}

func TestPolicyStoreIsolationAndFailures(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.json")
	s := openTestPolicy(t, path)
	initial := s.Current()
	rules := []Rule{{Provider: "codex", WindowID: "weekly", ThresholdPercent: 40}}
	p, err := s.Save(initial.Revision, rules, func(current, next Policy) error {
		if current.Revision != initial.Revision || len(current.Rules) != 0 || next.Rules[0] != rules[0] {
			t.Fatalf("unexpected target validation: %+v -> %+v", current, next)
		}
		next.Rules[0].ThresholdPercent = 10
		if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("write before validation: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rules[0].ThresholdPercent = 20
	p.Rules[0].ThresholdPercent = 30
	copy := s.Current()
	copy.Rules[0].ThresholdPercent = 35
	current := s.Current()
	if current.Rules[0].ThresholdPercent != 40 || s.Active().Rules != nil {
		t.Fatalf("active policy changed through an exported slice: %+v", current)
	}
	if got, _ := s.Active().Resolve("codex", "", "weekly", 25); got != 40 {
		t.Fatalf("active threshold = %d", got)
	}

	rejected := errors.New("unknown target")
	if _, err := s.Save(current.Revision, rules, func(current, _ Policy) error {
		current.Rules[0].ThresholdPercent = MaxThresholdPercent
		return rejected
	}); !errors.Is(err, rejected) {
		t.Fatalf("target error = %v", err)
	}
	if _, err := s.Save(current.Revision, []Rule{{Provider: "codex", WindowID: "weekly", ThresholdPercent: MaxThresholdPercent + 1}}, nil); err == nil {
		t.Fatal("expected rule validation error")
	}
	if got := s.Current(); !reflect.DeepEqual(got, current) {
		t.Fatalf("validation failure published %+v, want %+v", got, current)
	}
	if got := openTestPolicy(t, path).Current(); got.Revision != current.Revision || !reflect.DeepEqual(got.Rules, current.Rules) {
		t.Fatalf("validation failure replaced disk: %+v", got)
	}

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Save(current.Revision, rules, nil); err == nil {
		t.Fatal("expected disk write error")
	}
	if got := s.Current(); !reflect.DeepEqual(got, current) {
		t.Fatalf("failed write published %+v, want %+v", got, current)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || !entries[0].IsDir() {
		t.Fatalf("failed write left temporary files: %v (%v)", entries, err)
	}
}

func TestPolicyStoreConcurrentSave(t *testing.T) {
	s := openTestPolicy(t, filepath.Join(t.TempDir(), "policy.json"))
	revision := s.Current().Revision
	entered, release := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		_, err := s.Save(revision, []Rule{{Provider: "codex", WindowID: "weekly", ThresholdPercent: 40}}, func(_, _ Policy) error {
			close(entered)
			<-release
			return nil
		})
		first <- err
	}()
	<-entered

	const attempts = 8
	results := make(chan error, attempts)
	var wg sync.WaitGroup
	for i := range attempts {
		wg.Go(func() {
			_, err := s.Save(revision, []Rule{{Provider: "codex", WindowID: "weekly", ThresholdPercent: MinThresholdPercent + i}}, nil)
			results <- err
		})
	}
	if active := s.Active(); active.Revision != revision || !active.ActivatedAt.IsZero() {
		t.Errorf("before publish policy = %+v", active)
	}
	close(release)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	wg.Wait()
	close(results)
	for err := range results {
		if !errors.Is(err, ErrPolicyConflict) {
			t.Errorf("stale concurrent save error = %v", err)
		}
	}
	if got, _ := s.Active().Resolve("codex", "", "weekly", 20); got != 40 {
		t.Errorf("active threshold = %d", got)
	}
}

func TestOpenPolicyRejectsUnavailableOrInvalidFiles(t *testing.T) {
	path := filepath.Join(t.TempDir(), "policy.json")
	const format = `{"version":1,"revision":"` + "0123456789abcdef0123456789abcdef" + `","rules":`
	for _, tt := range []struct{ name, data string }{
		{"empty", ""},
		{"invalid JSON", "{"},
		{"unsupported version", `{"version":2,"revision":"0123456789abcdef0123456789abcdef","rules":[]}`},
		{"unknown field", format + `[],"unknown":true}`},
		{"missing rules", `{"version":1,"revision":"0123456789abcdef0123456789abcdef"}`},
		{"null rules", format + `null}`},
		{"invalid revision", `{"version":1,"revision":"not-valid","rules":[]}`},
		{"fractional threshold", format + `[{"provider":"codex","threshold_percent":1.5}]}`},
		{"duplicate rule", format + `[{"provider":"codex","window_id":"weekly","threshold_percent":10},{"provider":"codex","window_id":"weekly","threshold_percent":20}]}`},
		{"provider-wide rule", format + `[{"provider":"codex","threshold_percent":10}]}`},
		{"global rule", format + `[{"threshold_percent":10}]}`},
		{"provider control character", format + `[{"provider":"codex\t","threshold_percent":10}]}`},
		{"trailing data", format + `[]} {}`},
		{"oversized file", strings.Repeat(" ", maxPolicyFileSize+1)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(tt.data), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := OpenPolicy(path); err == nil {
				t.Fatal("expected open error")
			}
		})
	}
	if _, err := OpenPolicy(filepath.Dir(path)); err == nil {
		t.Fatal("expected error opening a directory as policy")
	}
}

func openTestPolicy(t *testing.T, path string) *PolicyStore {
	t.Helper()
	s, err := OpenPolicy(path)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
