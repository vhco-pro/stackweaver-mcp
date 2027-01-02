// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/michielvha/stackweaver/backend/internal/apiclient/catalogue"
)

// Refusals of a write (#951). Each happens before any request is sent.
var (
	ErrNoToken          = errors.New("no API token is configured")
	ErrWritesNotAllowed = errors.New("this client is not allowed to send writes")
	ErrNotConfirmed     = errors.New("a destructive operation needs an explicit confirmation")
	ErrUseDo            = errors.New("the operation is a read; use Do")
	ErrUnknownEffect    = errors.New("this client does not know the operation's effect; upgrade it")
	ErrBodyNotTaken     = errors.New("the operation takes no request body")
	ErrBodyRequired     = errors.New("the operation needs a request body")
	ErrBodyNotJSON      = errors.New("the request body is not valid JSON")
	ErrMediaType        = errors.New("this client cannot send the operation's request media type; upgrade it")
	// ErrOutcomeUnknown ends a write that may have reached the server: the connection failed or
	// timed out after the request was sent. It is not retried, so work is never started twice.
	ErrOutcomeUnknown = errors.New("the write may have been applied; check before trying again")
)

// sendableMediaTypes are the request bodies Send sends; jsonMediaTypes must parse as JSON.
var (
	sendableMediaTypes = []string{"application/json", "application/vnd.api+json", "application/octet-stream", "application/gzip"}
	jsonMediaTypes     = []string{"application/json", "application/vnd.api+json"}
)

// SendOptions qualify one write.
type SendOptions struct {
	// Confirmed is the caller's explicit confirmation; a destructive operation needs it.
	Confirmed bool
}

// Request is a call as it would be sent, without its token: what a dry run shows.
type Request struct {
	Method string
	URL    string
	Header http.Header
	Body   []byte
}

// Prepare checks a write and describes the request it would send, without sending it or
// attaching a token. A destructive operation is prepared without confirmation, because nothing
// is sent.
func (c *Client) Prepare(key string, in Inputs, body []byte) (*Request, error) {
	op, u, err := c.prepareWrite(key, in, body)
	if err != nil {
		return nil, err
	}
	h := http.Header{}
	if op.Response.MediaType != "" {
		h.Set("Accept", op.Response.MediaType)
	}
	if op.Request.MediaType != "" {
		h.Set("Content-Type", op.Request.MediaType)
	}
	return &Request{Method: op.Method, URL: u.String(), Header: h, Body: body}, nil
}

// Send sends one write. It refuses, before any I/O, a client without AllowWrites, a read, an
// effect it does not know, a destructive operation without opts.Confirmed, and a body the
// operation does not take, needs or can parse. Route confinement, origin pinning, no redirects
// and the token-last rule apply as for reads.
func (c *Client) Send(ctx context.Context, key string, in Inputs, body []byte, opts SendOptions) (*Response, error) {
	if !c.allowWrites {
		return nil, fmt.Errorf("%s: %w", key, ErrWritesNotAllowed)
	}
	op, u, err := c.prepareWrite(key, in, body)
	if err != nil {
		return nil, err
	}
	if (op.Effect == catalogue.EffectDestructive || DestructiveBody(op, body)) && !opts.Confirmed {
		return nil, fmt.Errorf("%s: %w", key, ErrNotConfirmed)
	}
	resp, err := c.exec(ctx, op, u, nil, outgoing{method: op.Method, body: body, contentType: op.Request.MediaType}, writeRetryable)
	var transport *TransportError
	var api *APIError
	switch {
	case errors.As(err, &transport) && !refusedBeforeSending(transport):
		return nil, &OutcomeUnknownError{Key: key, Cause: transport.err}
	case errors.As(err, &api) && api.Status >= http.StatusInternalServerError:
		// The server answered with an error after it may have acted: a 5xx says nothing about
		// whether the handler wrote.
		cause := fmt.Sprintf("HTTP %d", api.Status)
		if api.Title != "" {
			cause += ": " + api.Title
		}
		if api.Detail != "" {
			cause += ": " + api.Detail
		}
		return nil, &OutcomeUnknownError{Key: key, Cause: cause}
	}
	return resp, err
}

// OutcomeUnknownError ends a write that may have been applied: the connection failed or timed out
// after the request was sent, or the server answered 5xx. It is never retried, so work is never
// started twice, and it never claims that nothing changed.
type OutcomeUnknownError struct {
	Key   string
	Cause string
}

func (e *OutcomeUnknownError) Error() string {
	return fmt.Sprintf("%s: %s (%s)", e.Key, ErrOutcomeUnknown, e.Cause)
}

// Is matches ErrOutcomeUnknown.
func (e *OutcomeUnknownError) Is(target error) bool { return target == ErrOutcomeUnknown }

func (c *Client) prepareWrite(key string, in Inputs, body []byte) (catalogue.Operation, *url.URL, error) {
	op, ok := c.cat.Operation(key)
	if !ok {
		return op, nil, fmt.Errorf("%s: %w", key, ErrNotOffered)
	}
	switch op.Effect {
	case catalogue.EffectRead:
		return op, nil, fmt.Errorf("%s: %w", key, ErrUseDo)
	case catalogue.EffectWrite, catalogue.EffectDestructive:
	default:
		return op, nil, fmt.Errorf("%s: effect %q: %w", key, op.Effect, ErrUnknownEffect)
	}
	if op.Request == nil {
		return op, nil, fmt.Errorf("%s: %w", key, ErrMediaType)
	}
	switch mt := op.Request.MediaType; {
	case mt == "" && body != nil:
		return op, nil, fmt.Errorf("%s: %w", key, ErrBodyNotTaken)
	case mt == "":
	case !slices.Contains(sendableMediaTypes, mt):
		return op, nil, fmt.Errorf("%s: %s: %w", key, mt, ErrMediaType)
	case body == nil:
		return op, nil, fmt.Errorf("%s: %w", key, ErrBodyRequired)
	case slices.Contains(jsonMediaTypes, mt) && !json.Valid(body):
		return op, nil, fmt.Errorf("%s: %w", key, ErrBodyNotJSON)
	}
	u, err := c.buildURL(op, in)
	if err != nil {
		return op, nil, fmt.Errorf("%s: %w", key, err)
	}
	return op, u, nil
}

// writeRetryable retries a write only after a failure that proves the server did not act on it:
// a 429, which the rate limiter answers before any handler runs, and a connection refused while
// dialling, before a byte of the request was written. A 5xx, a timeout or a connection lost after
// sending is returned at once.
func writeRetryable(err error) (time.Duration, bool) {
	var api *APIError
	if errors.As(err, &api) {
		if api.Status != http.StatusTooManyRequests {
			return 0, false
		}
		if api.RetryAfter > 0 {
			return min(api.RetryAfter, MaxRetryAfter), true
		}
		return retryBackoff, true
	}
	var transport *TransportError
	if errors.As(err, &transport) && refusedBeforeSending(transport) {
		return retryBackoff, true
	}
	return 0, false
}

// refusedBeforeSending reports a transport failure raised while dialling, so no byte of the
// request reached the server.
func refusedBeforeSending(e *TransportError) bool {
	var op *net.OpError
	return !e.received && errors.As(e.cause, &op) && op.Op == "dial"
}

// DestructiveBody reports whether a write's body holds a field's destructive-when value, which
// makes that call destructive (#951). A body that does not parse holds none.
func DestructiveBody(op catalogue.Operation, body []byte) bool {
	if op.Request == nil {
		return false
	}
	for _, f := range op.Request.Fields {
		if len(f.DestructiveWhen) == 0 {
			continue
		}
		for _, raw := range BodyValues(body, f.Pointer) {
			var got any
			if json.Unmarshal(raw, &got) == nil && SameJSON(got, f.DestructiveWhen) {
				return true
			}
		}
	}
	return false
}

// BodyValues returns every value a JSON body gives for the member a pointer names. The API
// matches struct keys without regard to case and can merge repeated objects, so a map decode can
// hide a value. A body that does not parse has none.
func BodyValues(body []byte, pointer string) []json.RawMessage {
	if !json.Valid(body) {
		return nil
	}
	values := []json.RawMessage{body}
	for member := range strings.SplitSeq(strings.TrimPrefix(pointer, "/"), "/") {
		member = strings.ReplaceAll(strings.ReplaceAll(member, "~1", "/"), "~0", "~")
		var next []json.RawMessage
		for _, object := range values {
			next = append(next, membersNamed(object, member)...)
		}
		values = next
	}
	return values
}

// membersNamed are the values of every member of a valid JSON object whose name is name,
// whatever its case.
func membersNamed(object json.RawMessage, name string) []json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(object))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil
	}
	var found []json.RawMessage
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return found
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return found
		}
		if k, ok := key.(string); ok && strings.EqualFold(k, name) {
			found = append(found, value)
		}
	}
	return found
}

// Pointer reads the member a JSON pointer names from a decoded document.
func Pointer(doc any, pointer string) (any, bool) {
	if pointer == "" {
		return doc, true
	}
	cur := doc
	for _, part := range strings.Split(strings.TrimPrefix(pointer, "/"), "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		obj, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = obj[part]; !ok {
			return nil, false
		}
	}
	return cur, true
}

// SameJSON reports whether a decoded value equals the value JSON text holds.
func SameJSON(got any, want json.RawMessage) bool {
	var w any
	if json.Unmarshal(want, &w) != nil {
		return false
	}
	return reflect.DeepEqual(got, w)
}
