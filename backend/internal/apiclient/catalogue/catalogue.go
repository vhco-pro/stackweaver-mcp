// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

// Package catalogue holds the client catalogue's types and its canonical encoding (#1218).
//
// The catalogue lists every Stackweaver API read a client may call, with what each takes and
// returns. openapi-gen writes it with Encode and clients read it with Decode, so the two sides
// share one definition and cannot drift. The package imports only the standard library, because
// the CLI and MCP satellites copy it.
package catalogue

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
)

// Format is the catalogue format this package reads and writes. A client refuses any other.
const Format = 1

// Pagination modes.
const (
	// PagePagination follows meta.pagination.next-page until it is null.
	PagePagination = "page"
	// CursorPagination repeats with `after` set to the highest event counter seen.
	CursorPagination = "cursor"
	// OffsetPagination reads text chunks with `offset` and `limit` until an empty body.
	OffsetPagination = "offset"
)

// EffectRead is the effect of every operation in format 1.
const EffectRead = "read"

// Scopes of an MCP entry.
const (
	// ScopeTenant marks a read of one organization's resources.
	ScopeTenant = "tenant"
	// ScopeCaller marks a read relative to the calling token: its account, the organizations it
	// can see.
	ScopeCaller = "caller"
)

// CredentialAPIToken names the OpenAPI bearer scheme for `tfe-` API tokens.
const CredentialAPIToken = "api-token"

// Catalogue is the whole document.
type Catalogue struct {
	Format      int    `json:"format"`
	APIVersion  string `json:"api-version"`
	Fingerprint string `json:"fingerprint"`
	// Operations are sorted by key.
	Operations []Operation `json:"operations"`
	// Omitted lists every route of the API that is not an operation here, with the reason.
	Omitted []Omission `json:"omitted"`
	// Schemas holds the response schemas operations refer to, copied from the OpenAPI document.
	Schemas map[string]json.RawMessage `json:"schemas"`
}

// Operation is one callable read.
type Operation struct {
	// Key is the OpenAPI operationId.
	Key string `json:"key"`
	// Method is the HTTP method, upper case.
	Method string `json:"method"`
	// Path is the route template in OpenAPI form, with {name} parameters.
	Path        string   `json:"path"`
	Summary     string   `json:"summary"`
	Inputs      []Input  `json:"inputs"`
	Response    Response `json:"response"`
	Pagination  []string `json:"pagination"`
	Credentials []string `json:"credentials"`
	Effect      string   `json:"effect"`
	MCP         *MCP     `json:"mcp,omitempty"`
}

// Input is a path or query parameter.
type Input struct {
	// Name is the parameter's name. An indexed family writes {i} where its index goes, as in
	// filter[tagged][{i}][key].
	Name        string `json:"name"`
	In          string `json:"in"`
	Type        string `json:"type"`
	Required    bool   `json:"required"`
	Indexed     bool   `json:"indexed,omitempty"`
	Description string `json:"description,omitempty"`
}

// Response is an operation's success response.
type Response struct {
	Status    int    `json:"status"`
	MediaType string `json:"media-type"`
	// Schema is either {"$ref": "#/schemas/<name>"} or an inline schema.
	Schema json.RawMessage `json:"schema"`
}

// MCP is present on an operation an AI may call.
type MCP struct {
	Allowed bool   `json:"allowed"`
	Scope   string `json:"scope"`
	// Projection lists the members kept from each resource: id, type, attributes.<name>,
	// relationships.<name>.data.
	Projection []string `json:"projection"`
}

// Omission records a route that is not an operation, and why.
type Omission struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// Encode returns the canonical bytes of c with its fingerprint set. The fingerprint is the
// SHA-256 of the canonical bytes with the fingerprint empty, so it is the same however often the
// catalogue is encoded.
func Encode(c Catalogue) ([]byte, error) {
	c.Fingerprint = ""
	unsigned, err := canonical(c)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(unsigned)
	c.Fingerprint = hex.EncodeToString(sum[:])
	return canonical(c)
}

// ErrUnsupportedFormat reports a catalogue in a format this package does not read.
var ErrUnsupportedFormat = errors.New("unsupported catalogue format")

// ErrFingerprintMismatch reports a catalogue whose bytes do not match its fingerprint.
var ErrFingerprintMismatch = errors.New("catalogue fingerprint does not match its contents")

// Decode reads a catalogue and verifies its format and fingerprint.
//
// The fingerprint is checked against the bytes received, with the fingerprint's value emptied,
// not against a re-encoding of what this client understood. That is the digest Encode writes,
// and it lets a client verify a catalogue that carries members a newer generator added, so
// clients already published keep working without a format bump.
func Decode(raw []byte) (Catalogue, error) {
	var head struct {
		Format      int    `json:"format"`
		Fingerprint string `json:"fingerprint"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return Catalogue{}, fmt.Errorf("reading the catalogue: %w", err)
	}
	if head.Format != Format {
		return Catalogue{}, fmt.Errorf("%w %d; this client reads format %d", ErrUnsupportedFormat, head.Format, Format)
	}
	member := []byte(`"fingerprint": "` + head.Fingerprint + `"`)
	if head.Fingerprint == "" || bytes.Count(raw, member) != 1 {
		return Catalogue{}, ErrFingerprintMismatch
	}
	unsigned := bytes.Replace(raw, member, []byte(`"fingerprint": ""`), 1)
	sum := sha256.Sum256(unsigned)
	if hex.EncodeToString(sum[:]) != head.Fingerprint {
		return Catalogue{}, ErrFingerprintMismatch
	}
	var c Catalogue
	if err := json.Unmarshal(raw, &c); err != nil {
		return Catalogue{}, fmt.Errorf("reading the catalogue: %w", err)
	}
	return c, nil
}

// Operation returns the operation with the given key.
func (c Catalogue) Operation(key string) (Operation, bool) {
	for _, op := range c.Operations {
		if op.Key == key {
			return op, true
		}
	}
	return Operation{}, false
}

func canonical(c Catalogue) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(c); err != nil {
		return nil, fmt.Errorf("encoding the catalogue: %w", err)
	}
	return buf.Bytes(), nil
}
