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

// Effects. A client refuses to run an operation whose effect it does not know.
const (
	// EffectRead is a GET.
	EffectRead = "read"
	// EffectWrite changes something that the same kind of call can change back (#951).
	EffectWrite = "write"
	// EffectDestructive deletes, discards, stops or overrides something no call restores; a
	// client sends it only with an explicit confirmation (#951).
	EffectDestructive = "destructive"
)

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
	// Request describes a write's body; it is absent on a read.
	Request *Request `json:"request,omitempty"`
	// CLI holds the command words and flag names the generator chose for this operation.
	CLI *CLI `json:"cli,omitempty"`
	// Wait is present on a write that starts work a client can wait for.
	Wait *Wait `json:"wait,omitempty"`
	// DestructiveWhenTarget makes a write destructive when its resolved target matches.
	DestructiveWhenTarget *TargetCondition `json:"destructive-when-target,omitempty"`
}

// Request describes the body of a write. An empty Request is a write that takes no body.
type Request struct {
	// MediaType is the body's content type; empty when the write takes no body.
	MediaType string `json:"media-type,omitempty"`
	// Schema is the body's schema, a {"$ref": "#/schemas/<name>"} or inline.
	Schema json.RawMessage `json:"schema,omitempty"`
	// SchemaSource is "type" when the schema is the Go type the server decodes, and "example"
	// when it is the shape of one accepted request, which may omit accepted members.
	SchemaSource string `json:"schema-source,omitempty"`
	// Fields are the members a client can set one by one.
	Fields []Field `json:"fields,omitempty"`
	// Constants are members a client fills in itself, such as the JSON:API data.type.
	Constants []Constant `json:"constants,omitempty"`
}

// Field is one settable body member.
type Field struct {
	// Flag is the command-line flag name, without dashes.
	Flag string `json:"flag"`
	// Pointer is the member's JSON pointer in the body.
	Pointer string `json:"pointer"`
	// Type is the schema type: string, integer, number, boolean, object or array.
	Type        string `json:"type"`
	Required    bool   `json:"required,omitempty"`
	Description string `json:"description,omitempty"`
	// DestructiveWhen is the JSON value that makes a write destructive for the call whose body
	// holds it at Pointer (#951).
	DestructiveWhen json.RawMessage `json:"destructive-when,omitempty"`
}

// TargetCondition makes a write destructive for the call whose target, read through the read at
// the operation's path cut after its last path parameter, holds Value at Pointer (#951).
type TargetCondition struct {
	Pointer string          `json:"pointer"`
	Value   json.RawMessage `json:"value"`
}

// Constant is a body member with a fixed value.
type Constant struct {
	Pointer string `json:"pointer"`
	Value   string `json:"value"`
}

// CLI is how a command line presents an operation.
type CLI struct {
	// Command is the command words, for example ["run", "apply"].
	Command []string `json:"command"`
	// Flags maps each input's name to its flag name, without dashes.
	Flags map[string]string `json:"flags"`
}

// Wait describes how to wait for the work a write started.
type Wait struct {
	// Read is the key of the read that is polled.
	Read string `json:"read"`
	// Parameter is the read's path parameter that takes the started resource's ID.
	Parameter string `json:"parameter"`
	// Attribute is the status attribute of the polled resource.
	Attribute string   `json:"attribute"`
	Success   []string `json:"success"`
	Failure   []string `json:"failure"`
	// StopWhenConfirmable ends the wait with success when actions.is-confirmable is true: a
	// run that waits for its apply to be confirmed.
	StopWhenConfirmable bool `json:"stop-when-confirmable,omitempty"`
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
