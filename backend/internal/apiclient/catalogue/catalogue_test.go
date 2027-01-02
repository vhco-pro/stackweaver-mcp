// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package catalogue

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func sample() Catalogue {
	return Catalogue{
		Format:     Format,
		APIVersion: "2.0.0",
		Operations: []Operation{{
			Key:    "get-api-v2-organizations-name-workspaces",
			Method: "GET",
			Path:   "/api/v2/organizations/{name}/workspaces",
			Inputs: []Input{
				{Name: "name", In: "path", Type: "string", Required: true},
				{Name: "filter[tagged][{i}][key]", In: "query", Type: "string", Indexed: true},
			},
			Response:    Response{Status: 200, MediaType: "application/json", Schema: json.RawMessage(`{"$ref": "#/schemas/WorkspaceList"}`)},
			Pagination:  []string{PagePagination},
			Credentials: []string{CredentialAPIToken},
			Effect:      EffectRead,
			MCP:         &MCP{Allowed: true, Scope: ScopeTenant, Projection: []string{"id", "attributes.name"}},
		}},
		Omitted: []Omission{{Method: "POST", Path: "/api/v2/organizations/{name}/workspaces", Reason: "not a read"}},
		Schemas: map[string]json.RawMessage{"WorkspaceList": json.RawMessage(`{"type":"object"}`)},
	}
}

func TestEncodeIsCanonicalAndRoundTrips(t *testing.T) {
	first, err := Encode(sample())
	if err != nil {
		t.Fatal(err)
	}
	second, err := Encode(sample())
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Fatal("two encodings of the same catalogue differ")
	}

	decoded, err := Decode(first)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if decoded.Fingerprint == "" || len(decoded.Fingerprint) != 64 {
		t.Fatalf("fingerprint = %q, want a SHA-256 hex digest", decoded.Fingerprint)
	}
	again, err := Encode(decoded)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, again) {
		t.Fatalf("decode then encode changed the bytes:\n%s\n---\n%s", first, again)
	}
	if _, ok := decoded.Operation("get-api-v2-organizations-name-workspaces"); !ok {
		t.Fatal("operation lookup by key failed")
	}
}

func TestDecodeRejectsTamperingAndUnknownFormats(t *testing.T) {
	good, err := Encode(sample())
	if err != nil {
		t.Fatal(err)
	}

	tampered := bytes.Replace(good, []byte(`"attributes.name"`), []byte(`"attributes.secret"`), 1)
	if _, err := Decode(tampered); !errors.Is(err, ErrFingerprintMismatch) {
		t.Errorf("tampered projection: err = %v, want ErrFingerprintMismatch", err)
	}

	future := bytes.Replace(good, []byte(`"format": 1`), []byte(`"format": 2`), 1)
	_, err = Decode(future)
	if !errors.Is(err, ErrUnsupportedFormat) || !strings.Contains(err.Error(), "2") {
		t.Errorf("format 2: err = %v, want ErrUnsupportedFormat naming the format", err)
	}

	if _, err := Decode([]byte("<html>")); err == nil {
		t.Error("non-JSON body decoded without error")
	}
}

// A newer generator may add members this client does not know (a CLI section, a request body,
// more effects). Such a catalogue, fingerprinted by its writer, must still verify, so published
// clients keep working without a format bump.
func TestDecodeToleratesUnknownMembers(t *testing.T) {
	good, err := Encode(sample())
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := json.Unmarshal(good, &doc); err != nil {
		t.Fatal(err)
	}
	doc["cli"] = map[string]any{"groups": []string{"workspaces"}}
	ops, _ := doc["operations"].([]any)
	op, _ := ops[0].(map[string]any)
	op["request"] = map[string]any{"media-type": "application/vnd.api+json"}
	op["x-future-member"] = "run-status"
	doc["fingerprint"] = ""

	// The newer writer's canonical bytes: sorted keys, two-space indent, no HTML escaping,
	// with the fingerprint empty while it is computed.
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(doc); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	doc["fingerprint"] = hex.EncodeToString(sum[:])
	buf.Reset()
	if err := enc.Encode(doc); err != nil {
		t.Fatal(err)
	}

	got, err := Decode(buf.Bytes())
	if err != nil {
		t.Fatalf("a catalogue with unknown members did not verify: %v", err)
	}
	if _, ok := got.Operation("get-api-v2-organizations-name-workspaces"); !ok {
		t.Fatal("the known members were not read")
	}

	// Changing any byte still fails, unknown members included.
	tampered := bytes.Replace(buf.Bytes(), []byte(`"run-status"`), []byte(`"run-statuz"`), 1)
	if _, err := Decode(tampered); !errors.Is(err, ErrFingerprintMismatch) {
		t.Fatalf("a tampered unknown member: err = %v, want ErrFingerprintMismatch", err)
	}
}
