// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// uploadStall ends an upload that moves no byte for this long. After the last byte it bounds the
// wait for the answer, in which the API stores the archive. A variable so tests can shorten it.
var uploadStall = 5 * time.Minute

var errStalled = errors.New("the upload made no progress")

// UploadConfiguration sends an archive of size bytes to the upload address the API gave for a
// configuration version (#951). The address carries its own authorization, so the request holds no
// API token. Only the token in the address is used: the archive goes to the client's own origin,
// whatever host the address names, and no error ever holds that token.
//
// An upload is sent once. One whose answer was lost ends in ErrOutcomeUnknown.
func (c *Client) UploadConfiguration(ctx context.Context, versionID, address string, archive io.Reader, size int64) (*Response, error) {
	key := "uploading to configuration version " + versionID
	if !c.allowWrites {
		return nil, fmt.Errorf("%s: %w", key, ErrWritesNotAllowed)
	}
	u, token, err := c.uploadURL(versionID, address)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", key, err)
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := time.AfterFunc(uploadStall, func() { cancel(errStalled) })
	defer stall.Stop()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, u.String(), &progress{archive, stall})
	if err != nil {
		return nil, fmt.Errorf("%s: building the request failed", key) // the cause would quote the address
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/gzip")
	// The API can refuse an archive that is too large before any of it is sent.
	req.Header.Set("Expect", "100-continue")

	hide := func(s string) string { return scrub(token, scrub(url.QueryEscape(token), s)) }
	// The limit of an ordinary request would end a large upload, so stall takes its place.
	client := *c.http
	client.Timeout = 0
	resp, err := client.Do(req)
	if err != nil {
		return nil, uploadLost(ctx, key, err, false, hide)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return nil, fmt.Errorf("%s: HTTP %d: %w", key, resp.StatusCode, ErrRedirect)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, uploadLost(ctx, key, err, true, hide)
	}
	switch {
	case resp.StatusCode >= http.StatusInternalServerError:
		return nil, &OutcomeUnknownError{Key: key, Cause: fmt.Sprintf("HTTP %d", resp.StatusCode)}
	case resp.StatusCode < 200 || resp.StatusCode > 299:
		refused := apiError(key, resp, body, token)
		refused.Title, refused.Detail = hide(refused.Title), hide(refused.Detail)
		return nil, refused
	}
	return &Response{Status: resp.StatusCode, MediaType: resp.Header.Get("Content-Type"), Header: resp.Header, Body: body}, nil
}

// uploadURL is the address of a version's upload on the client's own origin, and its token.
func (c *Client) uploadURL(versionID, address string) (*url.URL, string, error) {
	const notOne = "the API gave no usable upload address"
	given, err := url.Parse(address)
	if err != nil {
		return nil, "", fmt.Errorf("%w: %s", ErrConfinement, notOne) // the cause would quote the address
	}
	path := "/api/v2/configuration-versions/" + versionID + "/upload"
	token := given.Query().Get("token")
	if versionID == "" || strings.ContainsAny(versionID, "/.%?#") || given.EscapedPath() != path || token == "" {
		return nil, "", fmt.Errorf("%w: %s", ErrConfinement, notOne)
	}
	u := *c.origin
	u.Path = path
	u.RawQuery = url.Values{"token": {token}}.Encode()
	return &u, token, nil
}

// uploadLost is the error of an upload that got no complete answer.
func uploadLost(ctx context.Context, key string, err error, received bool, hide func(string) string) error {
	if cause := context.Cause(ctx); cause != nil {
		err = cause
	}
	// net/http puts the whole address, and with it the token, around the cause.
	var outer *url.Error
	if errors.As(err, &outer) {
		err = outer.Err
	}
	failed := &TransportError{Key: key, err: hide(err.Error()), cause: err, received: received}
	if refusedBeforeSending(failed) {
		return failed
	}
	return &OutcomeUnknownError{Key: key, Cause: failed.err}
}

// progress restarts the stall timer with every read of the archive.
type progress struct {
	io.Reader
	stall *time.Timer
}

func (p *progress) Read(b []byte) (int, error) {
	p.stall.Reset(uploadStall)
	return p.Reader.Read(b)
}
