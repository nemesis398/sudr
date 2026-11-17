// SPDX-License-Identifier: AGPL-3.0-or-later

package config

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// writeConfig puts body in a file of its own and gives the path back.
func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "sudr.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// base is a configuration that loads. A case changes one field of it, so that
// the refusal it wants is the one that fires.
func base() map[string]any {
	return map[string]any{
		"listen":     "127.0.0.1:8090",
		"public_url": "http://127.0.0.1:8090",
		"state_dir":  "/var/lib/sudr",
		"instances":  []string{"http://127.0.0.1:8081"},
		"oidc": map[string]any{
			"issuer":             "https://auth.example.com",
			"client_id":          "transcribe",
			"client_secret_file": "/etc/sudr/oidc-secret",
		},
	}
}

// with writes the base configuration with the changes in it.
func with(t *testing.T, changes map[string]any) string {
	t.Helper()
	cfg := base()
	for name, value := range changes {
		if name == "oidc.issuer" || name == "oidc.client_id" || name == "oidc.client_secret_file" {
			key := strings.TrimPrefix(name, "oidc.")
			cfg["oidc"].(map[string]any)[key] = value
			continue
		}
		cfg[name] = value
	}
	body, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return writeConfig(t, string(body))
}

// The development configuration is the one the repository holds.
func TestLoadDev(t *testing.T) {
	cfg, err := Load("../../dev/sudr.json")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Listen != "127.0.0.1:8090" {
		t.Errorf("Listen = %q, want 127.0.0.1:8090", cfg.Listen)
	}
	if got := cfg.PublicHost(); got != "127.0.0.1:8090" {
		t.Errorf("PublicHost = %q, want 127.0.0.1:8090", got)
	}
	if got := cfg.PublicOrigin(); got != "http://127.0.0.1:8090" {
		t.Errorf("PublicOrigin = %q, want http://127.0.0.1:8090", got)
	}
	if cfg.Secure() {
		t.Error("Secure = true, want false")
	}
	if len(cfg.Instances) != 2 {
		t.Errorf("Instances = %v, want two", cfg.Instances)
	}
	want, err := filepath.Abs(filepath.Join("..", "..", "dev", "oidc-secret"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.OIDC.ClientSecretFile != want {
		t.Errorf("ClientSecretFile = %q, want %q", cfg.OIDC.ClientSecretFile, want)
	}
}

// The client secret may be named relative to the configuration file, so that
// the configuration does not depend on where the process was started.
func TestLoadResolvesTheClientSecretFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sudr.json")
	body := `{
		"listen": "127.0.0.1:8090",
		"public_url": "http://127.0.0.1:8090",
		"state_dir": "/var/lib/sudr",
		"instances": ["http://127.0.0.1:8081"],
		"oidc": {
			"issuer": "https://auth.example.com",
			"client_id": "transcribe",
			"client_secret_file": "oidc-secret"
		}
	}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got, want := cfg.OIDC.ClientSecretFile, filepath.Join(dir, "oidc-secret"); got != want {
		t.Errorf("ClientSecretFile = %q, want %q", got, want)
	}
}

// The provider is optional: an installation without one has the accounts of
// the house and their own passwords (spec §3.2).
func TestLoadWithoutAProvider(t *testing.T) {
	body := `{
		"listen": "127.0.0.1:8090",
		"public_url": "http://127.0.0.1:8090",
		"state_dir": "/var/lib/sudr",
		"instances": ["http://127.0.0.1:8081"]
	}`
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.OIDC.Issuer != "" {
		t.Errorf("Issuer = %q, want none", cfg.OIDC.Issuer)
	}
	if cfg.OIDC.ClientSecretFile != "" {
		t.Errorf("ClientSecretFile = %q, want none", cfg.OIDC.ClientSecretFile)
	}
}

// The configuration names the first admins, and a name without a letter is
// refused.
func TestLoadTheAdmins(t *testing.T) {
	body := `{
		"listen": "127.0.0.1:8090",
		"public_url": "http://127.0.0.1:8090",
		"state_dir": "/var/lib/sudr",
		"instances": ["http://127.0.0.1:8081"],
		"admins": ["alice"]
	}`
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if len(cfg.Admins) != 1 || cfg.Admins[0] != "alice" {
		t.Errorf("Admins = %v, want [alice]", cfg.Admins)
	}
}

// The production configuration is the one of the container.
func TestLoadProduction(t *testing.T) {
	body := `{
		"listen": "192.0.2.10:8090",
		"public_url": "https://transcribe.example.com",
		"state_dir": "/var/lib/sudr",
		"instances": ["http://127.0.0.1:8081", "http://127.0.0.1:8082"],
		"oidc": {
			"issuer": "https://auth.example.com",
			"client_id": "transcribe",
			"client_secret_file": "/etc/sudr/oidc-secret"
		}
	}`
	cfg, err := Load(writeConfig(t, body))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got := cfg.PublicHost(); got != "transcribe.example.com" {
		t.Errorf("PublicHost = %q, want transcribe.example.com", got)
	}
	if got := cfg.PublicOrigin(); got != "https://transcribe.example.com" {
		t.Errorf("PublicOrigin = %q, want https://transcribe.example.com", got)
	}
	if !cfg.Secure() {
		t.Error("Secure = false, want true")
	}
}

// Every refusal names the field that caused it.
func TestLoadRefuses(t *testing.T) {
	for _, tc := range []struct {
		name    string
		changes map[string]any
		want    string
	}{
		{"a listen on every address", map[string]any{"listen": "0.0.0.0:8090"}, "listen"},
		{"a listen without a port", map[string]any{"listen": "127.0.0.1"}, "listen"},
		{"a listen with a port that is not a number", map[string]any{"listen": "127.0.0.1:http"}, "listen"},
		{"a listen with a port that is too big", map[string]any{"listen": "127.0.0.1:99999"}, "listen"},
		{"a plain http site on a listener that is not the loopback", map[string]any{
			"listen":     "192.0.2.10:8090",
			"public_url": "http://transcribe.example.com",
		}, "public_url"},
		{"a plain http site on a name that is not the loopback", map[string]any{
			"public_url": "http://evil.example",
		}, "public_url"},
		{"a site with a path", map[string]any{"public_url": "https://transcribe.example.com/foo"}, "public_url"},
		{"a site with a query", map[string]any{"public_url": "https://transcribe.example.com?x=1"}, "public_url"},
		{"a site with a fragment", map[string]any{"public_url": "https://transcribe.example.com#x"}, "public_url"},
		{"a relative state directory", map[string]any{"state_dir": "var/lib/sudr"}, "state_dir"},
		{"no instance", map[string]any{"instances": []string{}}, "instances"},
		{"an instance that is not http", map[string]any{"instances": []string{"ftp://127.0.0.1:8081"}}, "instances"},
		{"an instance that is not on the loopback", map[string]any{"instances": []string{"https://evil.example"}}, "instances"},
		{"an instance with a path", map[string]any{"instances": []string{"http://127.0.0.1:8081/inference"}}, "instances"},
		{"an admin without a name", map[string]any{"admins": []string{""}}, "admins"},
		{"an empty oidc field", map[string]any{"oidc.issuer": ""}, "oidc"},
		{"a provider without an issuer", map[string]any{"oidc.issuer": "", "oidc.client_id": ""}, "oidc"},
		{"a plain http issuer that is not the loopback", map[string]any{"oidc.issuer": "http://auth.example"}, "oidc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(with(t, tc.changes))
			if err == nil {
				t.Fatal("the configuration was accepted")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %q does not name %q", err, tc.want)
			}
		})
	}
}

// The name localhost is the loopback, as an IP literal of it is: the archive
// addresses go by the same rule.
func TestLoadTakesLocalhostAsTheLoopback(t *testing.T) {
	_, err := Load(with(t, map[string]any{
		"public_url":  "http://localhost:8090",
		"instances":   []string{"http://localhost:8081"},
		"oidc.issuer": "http://localhost:18400",
	}))
	if err != nil {
		t.Errorf("a configuration on localhost was refused: %v", err)
	}
}

// The reserved places are the engines and the listen address, with the
// default port of an instance filled in.
func TestReserved(t *testing.T) {
	c := Config{
		Listen:    "127.0.0.1:8090",
		Instances: []string{"http://127.0.0.1:8081", "http://127.0.0.1"},
	}
	want := []string{"127.0.0.1:8081", "127.0.0.1:80", "127.0.0.1:8090"}
	if got := c.Reserved(); !slices.Equal(got, want) {
		t.Errorf("Reserved = %v, want %v", got, want)
	}
}
