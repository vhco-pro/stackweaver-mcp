// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Classes of an API refusal, for errors.Is on an *APIError.
var (
	ErrUnauthorized = errors.New("stackweaver rejected the token: it is invalid, expired or revoked")
	ErrForbidden    = errors.New("this token is not permitted to do that")
	ErrNotFound     = errors.New("not found, or not visible to this token")
	ErrRateLimited  = errors.New("stackweaver is rate limiting this token")
	ErrServer       = errors.New("stackweaver could not answer; nothing was changed")
)

// errRequestLimit ends a call that reached its request budget; it surfaces wrapped in an
// *IncompleteError.
var errRequestLimit = errors.New("request limit reached")

// APIError is a non-2xx answer. Title and Detail come from the JSON:API error document when the
// body is one; a body that is not is never echoed. Neither ever holds the token.
type APIError struct {
	Key        string
	Status     int
	Code       string
	Title      string
	Detail     string
	RetryAfter time.Duration
}

func (e *APIError) class() error {
	switch {
	case e.Status == http.StatusUnauthorized:
		return ErrUnauthorized
	case e.Status == http.StatusForbidden:
		return ErrForbidden
	case e.Status == http.StatusNotFound:
		return ErrNotFound
	case e.Status == http.StatusTooManyRequests:
		return ErrRateLimited
	case e.Status >= 500:
		return ErrServer
	}
	return nil
}

func (e *APIError) Error() string {
	msg := fmt.Sprintf("%s: HTTP %d", e.Key, e.Status)
	if class := e.class(); class != nil {
		msg += ": " + class.Error()
	}
	if e.Status == http.StatusTooManyRequests && e.RetryAfter > 0 {
		msg += fmt.Sprintf("; retry after %s", e.RetryAfter)
	}
	if e.Title != "" {
		msg += ": " + e.Title
	}
	if e.Detail != "" {
		msg += ": " + e.Detail
	}
	return msg
}

// Is lets errors.Is match an APIError against its class.
func (e *APIError) Is(target error) bool {
	class := e.class()
	return class != nil && target == class
}

// TransportError is a request that got no HTTP answer: a refused connection, a timeout.
type TransportError struct {
	Key string
	err string
	// cause is the transport's own error, kept to tell a refused dial from a lost answer.
	cause error
	// received is set when the answer had begun to arrive.
	received bool
}

func (e *TransportError) Error() string {
	return fmt.Sprintf("%s: %s: %s", e.Key, ErrServer, e.err)
}

// Is matches a transport failure as ErrServer: nothing was changed.
func (e *TransportError) Is(target error) bool { return target == ErrServer }

func apiError(key string, resp *http.Response, body []byte, token string) *APIError {
	e := &APIError{Key: key, Status: resp.StatusCode}
	if ra := resp.Header.Get("Retry-After"); ra != "" {
		if secs, err := strconv.Atoi(strings.TrimSpace(ra)); err == nil && secs >= 0 {
			e.RetryAfter = time.Duration(secs) * time.Second
		}
	}
	var doc struct {
		Errors []struct {
			Code   string `json:"code"`
			Title  string `json:"title"`
			Detail string `json:"detail"`
		} `json:"errors"`
	}
	if json.Unmarshal(body, &doc) == nil && len(doc.Errors) > 0 {
		e.Code = scrub(token, doc.Errors[0].Code)
		e.Title = scrub(token, doc.Errors[0].Title)
		e.Detail = scrub(token, doc.Errors[0].Detail)
	}
	return e
}

// scrub removes the token from text that came from the network or the transport.
func scrub(token, s string) string {
	if token == "" {
		return s
	}
	return strings.ReplaceAll(s, token, "[token]")
}
