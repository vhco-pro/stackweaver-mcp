// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package catalogue

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

// withWrite is sample() with a run apply write, its command words, flags and wait, and a
// destructive delete: every member the CLI adds to the format (#951).
func withWrite() Catalogue {
	c := sample()
	c.Operations[0].CLI = &CLI{Command: []string{"workspace", "list"}, Flags: map[string]string{"filter[tagged][{i}][key]": "filter-tagged"}}
	c.Operations = append(c.Operations,
		Operation{
			Key: "post-api-v2-runs", Method: "POST", Path: "/api/v2/runs",
			Response:    Response{Status: 201, MediaType: "application/vnd.api+json", Schema: json.RawMessage(`{"type":"object"}`)},
			Credentials: []string{CredentialAPIToken},
			Effect:      EffectWrite,
			Request: &Request{
				MediaType: "application/vnd.api+json", SchemaSource: "type",
				Schema: json.RawMessage(`{"type":"object"}`),
				Fields: []Field{
					{Flag: "message", Pointer: "/data/attributes/message", Type: "string"},
					{Flag: "workspace", Pointer: "/data/relationships/workspace/data/id", Type: "string", Required: true},
				},
				Constants: []Constant{
					{Pointer: "/data/type", Value: "runs"},
					{Pointer: "/data/relationships/workspace/data/type", Value: "workspaces"},
				},
			},
			CLI: &CLI{Command: []string{"run", "create"}, Flags: map[string]string{}},
			Wait: &Wait{
				Read: "get-api-v2-runs-id", Parameter: "id", Attribute: "status",
				Success: []string{"applied", "planned_and_finished"}, Failure: []string{"errored"},
				StopWhenConfirmable: true,
			},
		},
		Operation{
			Key: "delete-api-v2-workspaces-id", Method: "DELETE", Path: "/api/v2/workspaces/{id}",
			Inputs:      []Input{{Name: "id", In: "path", Type: "string", Required: true}},
			Response:    Response{Status: 204},
			Credentials: []string{CredentialAPIToken},
			Effect:      EffectDestructive,
			Request:     &Request{},
			CLI:         &CLI{Command: []string{"workspace", "delete-by-id"}, Flags: map[string]string{"id": "id"}},
		},
	)
	return c
}

func TestWriteMembersRoundTrip(t *testing.T) {
	first, err := Encode(withWrite())
	if err != nil {
		t.Fatal(err)
	}
	got, err := Decode(first)
	if err != nil {
		t.Fatalf("decoding a catalogue with write members: %v", err)
	}
	again, err := Encode(got)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, again) {
		t.Fatalf("decode then encode changed the bytes:\n%s\n---\n%s", first, again)
	}
	run, ok := got.Operation("post-api-v2-runs")
	if !ok || run.Effect != EffectWrite || run.Request == nil || len(run.Request.Fields) != 2 || run.Wait == nil || !run.Wait.StopWhenConfirmable {
		t.Fatalf("the write operation lost members: %+v", run)
	}
	if del, _ := got.Operation("delete-api-v2-workspaces-id"); del.Effect != EffectDestructive {
		t.Errorf("effect %q, want %q", del.Effect, EffectDestructive)
	}
	if strings.Count(string(first), `"fingerprint": `) != 1 {
		t.Error("the canonical bytes must hold the fingerprint member exactly once")
	}
}

// A read keeps the bytes it had before this feature: the new members are omitted when absent.
func TestReadOperationEncodesAsBefore(t *testing.T) {
	raw, err := Encode(sample())
	if err != nil {
		t.Fatal(err)
	}
	for _, member := range []string{`"request"`, `"cli"`, `"wait"`} {
		if strings.Contains(string(raw), member) {
			t.Errorf("a read without %s encodes it", member)
		}
	}
}
