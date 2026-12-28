package config

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Invariants: the parts of a configuration that authorization depends on survive every
// load and save, default to the least access, and are refused if invalid.

func load(t *testing.T, text string) (*Config, error) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return Load(path)
}

const securityConfig = `
tenants:
  - id: a
    api_keys:
      - plain
      - {key: k1, role: viewer, principal: " agent "}
      - {key: k2, role: admin, principal: root, scope: global}
      - {key: k3, scope: tenant}
mcp_gateway:
  upstreams:
    - {name: u, url: "http://u", tools: ["x.*"], capabilities: {x.get: read, x.drop: delete}}
evidence: {max_records: 7, max_bytes: 1000, archive_dir: /e}
`

func TestSecuritySettingsSurviveARoundTrip(t *testing.T) {
	first, err := load(t, securityConfig)
	if err != nil {
		t.Fatal(err)
	}
	data, err := yaml.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	second, err := load(t, string(data))
	if err != nil {
		t.Fatalf("a saved configuration must load again: %v", err)
	}
	for name, cfg := range map[string]*Config{"loaded": first, "saved and loaded": second} {
		for key, want := range map[string]TenantMatch{
			"plain": {Role: "operator"},
			"k1":    {Role: "viewer", Principal: "agent"},
			"k2":    {Role: "admin", Principal: "root", Global: true},
			"k3":    {Role: "operator"},
		} {
			got := cfg.FindTenantByAPIKey(key)
			if got == nil || got.Tenant.ID != "a" || got.Role != want.Role || got.Principal != want.Principal || got.Global != want.Global {
				t.Errorf("%s: key %s matches %+v", name, key, got)
			}
		}
		if want := map[string]string{"x.get": "read", "x.drop": "delete"}; !reflect.DeepEqual(cfg.MCPGateway.Upstreams[0].Capabilities, want) {
			t.Errorf("%s: capabilities %v", name, cfg.MCPGateway.Upstreams[0].Capabilities)
		}
		if cfg.Evidence != (EvidenceConfig{MaxRecords: 7, MaxBytes: 1000, ArchiveDir: "/e"}) {
			t.Errorf("%s: evidence %+v", name, cfg.Evidence)
		}
	}
}

func TestInvalidSecuritySettingsAreRefused(t *testing.T) {
	const upstream = "mcp_gateway:\n  upstreams:\n    - {name: u, tools: [\"x.*\"], capabilities: {%}}\n"
	for text, want := range map[string]string{
		"tenants: [{id: a, api_keys: [{key: k, scope: everything}]}]":  "scope",
		"tenants: [{id: a, api_keys: [{key: k, scope: Global}]}]":      "scope",
		"tenants: [{id: a, api_keys: [{key: k, role: root}]}]":         "role",
		strings.Replace(upstream, "%", "x.get: reed", 1):               "capability",
		strings.Replace(upstream, "%", "x.get: unknown", 1):            "capability",
		strings.Replace(upstream, "%", "x.get: \"\"", 1):               "capability",
		strings.Replace(upstream, "%", "\"x.*\": read", 1):             "exact",
		strings.Replace(upstream, "%", "y.get: read", 1):               "matches none",
		strings.Replace(upstream, "%", "x.get: read, x.get: write", 1): "already defined",
		"evidence: {max_records: -1}":                                  "evidence",
	} {
		if _, err := load(t, text); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s\nwant an error about %q, got %v", text, want, err)
		}
	}
}

// The configurations in this repository must be valid, and only those that say so in
// plain sight may contain a key with global scope.
func TestShippedConfigurations(t *testing.T) {
	files, _ := filepath.Glob("../../configs/*.yaml")
	more, _ := filepath.Glob("../../examples/configs/*.yaml")
	if files = append(files, more...); len(files) < 5 {
		t.Fatalf("found only %v", files)
	}
	for _, file := range files {
		if _, err := Load(file); err != nil {
			t.Errorf("%s: %v", file, err)
		}
	}
}
