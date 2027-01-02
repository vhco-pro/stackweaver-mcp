// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/michielvha/stackweaver/backend/internal/apiclient/catalogue"
)

// maxResponseBytes bounds one response body.
const maxResponseBytes = 64 << 20

// Inputs are an operation's path and query parameters by name. An indexed family takes concrete
// indexes from 0 without gaps: filter[tagged][0][key], filter[tagged][1][key].
type Inputs map[string]string

// Response is one successful answer.
type Response struct {
	Status    int
	MediaType string
	Header    http.Header
	Body      []byte
}

// Refusals. Each happens before any request is sent.
var (
	ErrNotOffered       = errors.New("operation not offered by this server")
	ErrNotARead         = errors.New("operation is not a read; this client sends GET requests only")
	ErrMissingInput     = errors.New("required input missing")
	ErrUnknownInput     = errors.New("input not accepted by this operation")
	ErrIndexGap         = errors.New("indexed inputs must run from 0 without gaps")
	ErrBadPathParameter = errors.New("path parameter must be one non-empty segment, not a dot segment")
	ErrConfinement      = errors.New("request left the configured origin or the operation's route")
	ErrResponseTooLarge = errors.New("the response is too large")
	ErrRedirect         = errors.New("the API answered with a redirect, which this client does not follow")
)

// Do sends one request for an operation and returns its successful answer. It refuses, before
// any I/O, an operation that is unknown or not a read, and inputs the operation does not take.
// It retries reads as Config.Retries allows.
func (c *Client) Do(ctx context.Context, key string, in Inputs) (*Response, error) {
	op, u, err := c.prepare(key, in)
	if err != nil {
		return nil, err
	}
	return c.send(ctx, op, u, nil)
}

// prepare looks up an operation and builds and checks its URL.
func (c *Client) prepare(key string, in Inputs) (catalogue.Operation, *url.URL, error) {
	op, ok := c.cat.Operation(key)
	if !ok {
		return op, nil, fmt.Errorf("%s: %w", key, ErrNotOffered)
	}
	if op.Effect != catalogue.EffectRead || op.Method != http.MethodGet {
		return op, nil, fmt.Errorf("%s: %w", key, ErrNotARead)
	}
	u, err := c.buildURL(op, in)
	if err != nil {
		return op, nil, fmt.Errorf("%s: %w", key, err)
	}
	return op, u, nil
}

var familyIndex = regexp.MustCompile(`\[(0|[1-9][0-9]*)\]`)

func (c *Client) buildURL(op catalogue.Operation, in Inputs) (*url.URL, error) {
	escaped := op.Path
	used := map[string]bool{}
	for _, input := range op.Inputs {
		if input.In != "path" {
			continue
		}
		v, ok := in[input.Name]
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrMissingInput, input.Name)
		}
		// A slash is refused, not escaped: the router matches on the decoded path, so %2F would
		// still split the segment and could reach another route.
		if v == "" || v == "." || v == ".." || strings.Contains(v, "/") {
			return nil, fmt.Errorf("%w: %s", ErrBadPathParameter, input.Name)
		}
		escaped = strings.Replace(escaped, "{"+input.Name+"}", url.PathEscape(v), 1)
		used[input.Name] = true
	}

	query := url.Values{}
	// families holds, per indexed family, the indexes its key member uses and those its other
	// members use. A tag filter's key is required at each index and its value is optional.
	families := map[string]*familyIndexes{}
	for _, name := range sortedInputNames(in) {
		if used[name] {
			continue
		}
		input, index, ok := matchQueryInput(op, name)
		if !ok {
			return nil, fmt.Errorf("%w: %s", ErrUnknownInput, name)
		}
		if input.Indexed {
			fam := families[familyKey(input.Name)]
			if fam == nil {
				fam = &familyIndexes{keys: map[int]bool{}, others: map[int]bool{}}
				families[familyKey(input.Name)] = fam
			}
			if strings.HasSuffix(input.Name, "[key]") {
				fam.keys[index] = true
			} else {
				fam.others[index] = true
			}
		}
		query.Set(name, in[name])
	}
	for family, fam := range families {
		for i := range len(fam.keys) {
			if !fam.keys[i] {
				return nil, fmt.Errorf("%w: %s keys", ErrIndexGap, family)
			}
		}
		for i := range fam.others {
			if !fam.keys[i] {
				return nil, fmt.Errorf("%w: %s has a member at index %d without its key", ErrIndexGap, family, i)
			}
		}
	}

	u := *c.origin
	path, err := url.PathUnescape(escaped)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrBadPathParameter, err)
	}
	u.Path, u.RawPath = path, escaped
	u.RawQuery = query.Encode()
	return &u, nil
}

// matchQueryInput finds the query input a name belongs to, with its index for a family member.
func matchQueryInput(op catalogue.Operation, name string) (catalogue.Input, int, bool) {
	for _, input := range op.Inputs {
		if input.In != "query" {
			continue
		}
		if !input.Indexed {
			if input.Name == name {
				return input, 0, true
			}
			continue
		}
		loc := familyIndex.FindStringSubmatchIndex(name)
		if loc == nil {
			continue
		}
		if name[:loc[0]]+"[{i}]"+name[loc[1]:] == input.Name {
			index, err := strconv.Atoi(name[loc[2]:loc[3]])
			if err == nil {
				return input, index, true
			}
		}
	}
	return catalogue.Input{}, 0, false
}

// familyKey groups the members of one family: filter[tagged][{i}][key] and
// filter[tagged][{i}][value] share their indexes.
func familyKey(name string) string {
	before, _, _ := strings.Cut(name, "[{i}]")
	return before
}

type familyIndexes struct {
	keys, others map[int]bool
}

func sortedInputNames(in Inputs) []string {
	names := make([]string, 0, len(in))
	for name := range in {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// confine is the last check before a request leaves: the URL is on the configured origin, and
// its path matches the operation's route template segment for segment, each parameter holding
// exactly one segment.
func (c *Client) confine(op catalogue.Operation, u *url.URL) error {
	if u.Scheme != c.origin.Scheme || u.Host != c.origin.Host || u.User != nil || u.Opaque != "" {
		return fmt.Errorf("%s: %w", op.Key, ErrConfinement)
	}
	// The router matches on the decoded path, so both forms must keep the template's shape.
	for _, path := range []string{u.EscapedPath(), u.Path} {
		if !matchesTemplate(path, op.Path) {
			return fmt.Errorf("%s: %w", op.Key, ErrConfinement)
		}
	}
	return nil
}

func matchesTemplate(path, template string) bool {
	got := strings.Split(path, "/")
	want := strings.Split(template, "/")
	if len(got) != len(want) {
		return false
	}
	for i, seg := range want {
		if strings.HasPrefix(seg, "{") && strings.HasSuffix(seg, "}") {
			if got[i] == "" || got[i] == "." || got[i] == ".." {
				return false
			}
			continue
		}
		if got[i] != seg {
			return false
		}
	}
	return true
}

// send performs the request, retrying a read as configured, and maps the answer. Each attempt
// is counted against budget when one is given.
func (c *Client) send(ctx context.Context, op catalogue.Operation, u *url.URL, budget *int) (*Response, error) {
	if c.mutateURL != nil {
		c.mutateURL(u)
	}
	if err := c.confine(op, u); err != nil {
		return nil, err
	}
	var lastErr error
	for attempt := 0; attempt <= c.retries; attempt++ {
		if budget != nil {
			if *budget <= 0 {
				return nil, fmt.Errorf("%s: %w", op.Key, errRequestLimit)
			}
			*budget--
		}
		resp, err := c.once(ctx, op, u)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		wait, retry := retryable(err)
		if !retry || attempt == c.retries {
			break
		}
		if err := c.sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
	return nil, lastErr
}

func (c *Client) once(ctx context.Context, op catalogue.Operation, u *url.URL) (*Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, fmt.Errorf("%s: building the request: %w", op.Key, err)
	}
	req.Header.Set("Accept", op.Response.MediaType)
	// The token is attached last, after every check has passed.
	req.Header.Set("Authorization", "Bearer "+c.token)

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, c.transportError(ctx, op.Key, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("%s: HTTP %d: %w", op.Key, resp.StatusCode, ErrRedirect)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	if err != nil {
		return nil, c.transportError(ctx, op.Key, err)
	}
	if len(body) > maxResponseBytes {
		return nil, fmt.Errorf("%s: %w (limit %d bytes)", op.Key, ErrResponseTooLarge, maxResponseBytes)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, c.apiError(op.Key, resp, body)
	}
	return &Response{Status: resp.StatusCode, MediaType: resp.Header.Get("Content-Type"), Header: resp.Header, Body: body}, nil
}

// transportError is a request without an answer: the caller's own deadline or cancel, which is
// not retried, or a failure to reach the API.
func (c *Client) transportError(ctx context.Context, key string, err error) error {
	if cause := ctx.Err(); cause != nil {
		return fmt.Errorf("%s: %w", key, cause)
	}
	return &TransportError{Key: key, err: c.scrub(err.Error())}
}
