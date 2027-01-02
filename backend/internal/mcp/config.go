// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package mcp

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsyntax"
	"github.com/michielvha/stackweaver/backend/internal/apiclient"
	"github.com/zclconf/go-cty/cty"
)

// Config is what the server needs to reach Stackweaver. The token never comes from a flag value,
// so it stays out of shell history and process listings.
type Config struct {
	Address            string
	Token              string
	Organization       string
	CAFile             string
	StrictOrganization bool
}

// Environment reads one environment variable; os.Getenv in production, a map in tests.
type Environment func(string) string

// LoadConfig resolves the configuration from args, env and the OpenTofu/Terraform CLI credentials,
// in the precedence order the feature document gives. home is the user's home directory.
func LoadConfig(args []string, env Environment, home string, stderr io.Writer) (Config, error) {
	fs := flag.NewFlagSet("stackweaver-mcp", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	address := fs.String("address", "", "Stackweaver address, for example https://stackweaver.example.com (or STACKWEAVER_ADDRESS)")
	tokenFile := fs.String("token-file", "", "file holding the tfe- token (or STACKWEAVER_TOKEN, or the CLI credentials file)")
	organization := fs.String("organization", "", "default organization for tools that take one (or STACKWEAVER_ORGANIZATION)")
	caFile := fs.String("ca-file", "", "extra PEM CA bundle for a private certificate authority (or SSL_CERT_FILE)")
	strict := fs.Bool("strict-organization", false, "limit reads to the default organization")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(stderr)
			fs.PrintDefaults()
			return Config{}, err
		}
		return Config{}, errors.New("invalid command-line options")
	}
	if fs.NArg() > 0 {
		return Config{}, errors.New("unexpected positional argument")
	}

	cfg := Config{
		Address:      first(*address, env("STACKWEAVER_ADDRESS")),
		Organization: first(*organization, env("STACKWEAVER_ORGANIZATION")),
		CAFile:       first(*caFile, env("SSL_CERT_FILE")),
	}
	origin, err := apiclient.ParseOrigin(cfg.Address)
	if err != nil {
		return Config{}, errors.New("set --address or STACKWEAVER_ADDRESS to a Stackweaver origin")
	}
	switch env("STACKWEAVER_STRICT_ORGANIZATION") {
	case "", "false":
	case "true":
		cfg.StrictOrganization = true
	default:
		return Config{}, errors.New("STACKWEAVER_STRICT_ORGANIZATION must be true or false")
	}
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "strict-organization" {
			cfg.StrictOrganization = *strict
		}
	})
	if cfg.StrictOrganization && cfg.Organization == "" {
		return Config{}, errors.New("strict organization mode requires a default organization")
	}

	switch {
	case *tokenFile != "":
		raw, err := os.ReadFile(*tokenFile)
		if err != nil {
			return Config{}, errors.New("reading the token file: cannot open the configured file")
		}
		cfg.Token = strings.TrimSpace(string(raw))
	case env("STACKWEAVER_TOKEN") != "":
		cfg.Token = strings.TrimSpace(env("STACKWEAVER_TOKEN"))
	default:
		cfg.Token = credentialsToken(origin.Host, env, home)
	}
	if cfg.Token == "" {
		return Config{}, errors.New("no token found: set --token-file, STACKWEAVER_TOKEN, or configure CLI credentials")
	}
	if !strings.HasPrefix(cfg.Token, "tfe-") || strings.ContainsAny(cfg.Token, " \t\r\n") {
		return Config{}, errors.New("the token is not a Stackweaver tfe- token")
	}
	return cfg, nil
}

func first(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// credentialsToken looks host up in the CLI credentials: the JSON file `tofu login` writes, then the
// credentials blocks of the CLI configuration file TF_CLI_CONFIG_FILE names.
func credentialsToken(host string, env Environment, home string) string {
	if home != "" {
		if token := jsonCredentials(filepath.Join(home, ".terraform.d", "credentials.tfrc.json"), host); token != "" {
			return token
		}
	}
	if path := env("TF_CLI_CONFIG_FILE"); path != "" {
		if strings.HasSuffix(path, ".json") {
			return jsonCredentials(path, host)
		}
		return hclCredentials(path, host)
	}
	return ""
}

func jsonCredentials(path, host string) string {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the operator's own CLI credentials file
	if err != nil {
		return ""
	}
	var file struct {
		Credentials map[string]struct {
			Token string `json:"token"`
		} `json:"credentials"`
	}
	if json.Unmarshal(raw, &file) != nil {
		return ""
	}
	for name, entry := range file.Credentials {
		if sameHost(name, host) {
			return entry.Token
		}
	}
	return ""
}

// hclCredentials reads `credentials "host" { token = "..." }` blocks.
func hclCredentials(path, host string) string {
	raw, err := os.ReadFile(path) //nolint:gosec // G304: the CLI configuration file TF_CLI_CONFIG_FILE names
	if err != nil {
		return ""
	}
	file, diags := hclsyntax.ParseConfig(raw, filepath.Base(path), hcl.InitialPos)
	if diags.HasErrors() {
		return ""
	}
	body, ok := file.Body.(*hclsyntax.Body)
	if !ok {
		return ""
	}
	for _, block := range body.Blocks {
		if block.Type != "credentials" || len(block.Labels) != 1 || !sameHost(block.Labels[0], host) {
			continue
		}
		attr, ok := block.Body.Attributes["token"]
		if !ok {
			continue
		}
		value, diags := attr.Expr.Value(nil)
		if diags.HasErrors() || value.Type() != cty.String || value.IsNull() {
			continue
		}
		return value.AsString()
	}
	return ""
}

func sameHost(name, host string) bool {
	// An entry for host:443 names the same https origin as host, and the other way round.
	n, h := strings.ToLower(name), strings.ToLower(host)
	return n == h || n == h+":443" || h == n+":443"
}
