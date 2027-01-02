// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package mcp

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigPrecedence(t *testing.T) {
	home := t.TempDir()
	creds := filepath.Join(home, ".terraform.d", "credentials.tfrc.json")
	if err := os.MkdirAll(filepath.Dir(creds), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(creds, []byte(`{"credentials":{"sw.example.com":{"token":"tfe-from-credentials"}}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("tfe-from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	base := map[string]string{"STACKWEAVER_ADDRESS": "https://sw.example.com", "STACKWEAVER_ORGANIZATION": "env-org"}
	withEnvToken := map[string]string{"STACKWEAVER_ADDRESS": "https://sw.example.com", "STACKWEAVER_TOKEN": "tfe-from-env"} //nolint:gosec // G101: test fixture

	cases := []struct {
		name      string
		args      []string
		env       map[string]string
		wantToken string
		wantOrg   string
	}{
		{"token file wins", []string{"--token-file", tokenFile}, withEnvToken, "tfe-from-file", ""},
		{"environment beats credentials", nil, withEnvToken, "tfe-from-env", ""},
		{"credentials file last", nil, base, "tfe-from-credentials", "env-org"},
		{"flag organization wins", []string{"--organization", "flag-org"}, base, "tfe-from-credentials", "flag-org"},
	}
	for _, tc := range cases {
		cfg, err := LoadConfig(tc.args, env(tc.env), home, io.Discard)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if cfg.Token != tc.wantToken || cfg.Organization != tc.wantOrg {
			t.Errorf("%s: token %q org %q, want %q %q", tc.name, cfg.Token, cfg.Organization, tc.wantToken, tc.wantOrg)
		}
	}

	cfg, err := LoadConfig([]string{"--address", "https://flag.example.com"}, env(withEnvToken), home, io.Discard)
	if err != nil || cfg.Address != "https://flag.example.com" {
		t.Errorf("the address flag did not win: %q %v", cfg.Address, err)
	}
}

func TestLoadConfigReadsTheCLIConfigurationFile(t *testing.T) {
	dir := t.TempDir()
	cli := filepath.Join(dir, "tofurc")
	if err := os.WriteFile(cli, []byte(`
credentials "other.example.com" {
  token = "tfe-other"
}
credentials "sw.example.com" {
  token = "tfe-from-cli-config"
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := LoadConfig(nil, env(map[string]string{"STACKWEAVER_ADDRESS": "https://sw.example.com", "TF_CLI_CONFIG_FILE": cli}), dir, io.Discard)
	if err != nil || cfg.Token != "tfe-from-cli-config" {
		t.Fatalf("token %q, %v; want tfe-from-cli-config", cfg.Token, err)
	}
}

func TestLoadConfigRefusals(t *testing.T) {
	home := t.TempDir()
	cases := map[string]map[string]string{
		"no address":      {"STACKWEAVER_TOKEN": adapterToken},
		"no token":        {"STACKWEAVER_ADDRESS": "https://sw.example.com"},
		"not a tfe token": {"STACKWEAVER_ADDRESS": "https://sw.example.com", "STACKWEAVER_TOKEN": "ghp_notastackweavertoken"}, //nolint:gosec // G101: test fixture
		"plain http":      {"STACKWEAVER_ADDRESS": "http://sw.example.com", "STACKWEAVER_TOKEN": adapterToken},
	}
	for name, values := range cases {
		_, err := LoadConfig(nil, env(values), home, io.Discard)
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if tok := values["STACKWEAVER_TOKEN"]; tok != "" && strings.Contains(err.Error(), tok) {
			t.Errorf("%s: the error %q carries the token", name, err)
		}
	}
	if _, err := LoadConfig([]string{"--token", adapterToken}, env(map[string]string{"STACKWEAVER_ADDRESS": "https://sw.example.com"}), home, io.Discard); err == nil {
		t.Error("a --token flag was accepted; the token must never be a flag value")
	}
}

func env(values map[string]string) Environment {
	return func(key string) string { return values[key] }
}
