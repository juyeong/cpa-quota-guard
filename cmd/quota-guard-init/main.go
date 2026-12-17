// quota-guard-init fills missing visual settings in an existing CPA config file.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/juyeong/cpa-quota-guard/internal/guard"
	"gopkg.in/yaml.v3"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "Usage: quota-guard-init <path-to-CPA-config.yaml>")
		os.Exit(2)
	}
	changed, err := initialize(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "quota-guard-init: could not add defaults:", err)
		os.Exit(1)
	}
	if changed {
		fmt.Println("Added defaults for missing Quota Guard settings. Existing values were kept.")
	} else {
		fmt.Println("No changes needed. The threshold, poll interval, and request timeout are already present.")
	}
}

func initialize(path string) (bool, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, errors.New("use the path to the CPA config file itself, not a symbolic link or directory")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, err
	}
	updated, err := fillDefaults(raw)
	if err != nil || updated == nil {
		return false, err
	}
	file, err := os.CreateTemp(filepath.Dir(path), ".quota-guard-config-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := file.Write(updated); err != nil {
		return false, err
	}
	if err := file.Chmod(info.Mode().Perm()); err != nil {
		return false, err
	}
	if err := file.Sync(); err != nil {
		return false, err
	}
	if err := file.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(file.Name(), path); err != nil {
		return false, err
	}
	return true, nil
}

func fillDefaults(raw []byte) ([]byte, error) {
	var doc, extra yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(raw))
	if err := decoder.Decode(&doc); err != nil || len(doc.Content) != 1 || decoder.Decode(&extra) != io.EOF {
		return nil, errors.New("the CPA config file must contain one valid YAML document")
	}
	root := doc.Content[0]
	var err error
	for _, name := range []string{"plugins", "configs", "quota-guard"} {
		root, err = mappingChild(root, name)
		if err != nil {
			return nil, err
		}
	}
	if err := checkMapping(root); err != nil {
		return nil, err
	}
	defaults := guard.DefaultConfig()
	changed := false
	for _, setting := range []struct {
		name  string
		value int64
	}{
		{"threshold_percent", int64(defaults.ThresholdPercent)},
		{"poll_interval_seconds", int64(defaults.PollInterval / time.Second)},
		{"request_timeout_seconds", int64(defaults.RequestTimeout / time.Second)},
	} {
		if value := find(root, setting.name); value != nil {
			continue
		}
		root.Content = append(root.Content, key(setting.name), &yaml.Node{
			Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.FormatInt(setting.value, 10),
		})
		changed = true
	}
	if !changed {
		return nil, nil
	}
	var out bytes.Buffer
	encoder := yaml.NewEncoder(&out)
	encoder.SetIndent(2)
	if err := encoder.Encode(&doc); err != nil {
		return nil, errors.New("could not write the updated CPA configuration as YAML")
	}
	return out.Bytes(), nil
}

func checkMapping(node *yaml.Node) error {
	if node.Kind != yaml.MappingNode || node.Anchor != "" {
		return errors.New("use plain YAML mappings without anchors along plugins.configs.quota-guard")
	}
	seen := make(map[string]bool, len(node.Content)/2)
	for i := 0; i < len(node.Content); i += 2 {
		item := node.Content[i]
		if item.Kind != yaml.ScalarNode || item.ShortTag() != "!!str" || seen[item.Value] {
			return errors.New("remove duplicate or merged YAML keys and use text keys along plugins.configs.quota-guard")
		}
		seen[item.Value] = true
	}
	return nil
}

func mappingChild(parent *yaml.Node, name string) (*yaml.Node, error) {
	if err := checkMapping(parent); err != nil {
		return nil, err
	}
	if child := find(parent, name); child != nil {
		return child, nil
	}
	child := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
	parent.Content = append(parent.Content, key(name), child)
	return child, nil
}

func find(parent *yaml.Node, name string) *yaml.Node {
	for i := 0; i < len(parent.Content); i += 2 {
		if parent.Content[i].Value == name {
			return parent.Content[i+1]
		}
	}
	return nil
}

func key(name string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}
}
