// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/michielvha/stackweaver/backend/internal/apiclient/catalogue"
)

// Poll intervals: the first wait, and the cap the doubling reaches.
const (
	pollFirst = 2 * time.Second
	pollMax   = 10 * time.Second
)

// PollOutcome is how a wait ended.
type PollOutcome int

const (
	// PollSucceeded: the status reached a success value.
	PollSucceeded PollOutcome = iota + 1
	// PollFailed: the status reached a failure value.
	PollFailed
	// PollConfirmable: the resource waits for its apply to be confirmed.
	PollConfirmable
)

// PollResult is the last answer of a wait.
type PollResult struct {
	Outcome PollOutcome
	Status  string
	// Body is the last response document.
	Body []byte
}

// Poll reads the wait's poll operation for id until its status is a success or failure value,
// or the run awaits confirmation when the wait says so (#951). A status in neither set means the
// work is still running. It waits 2 seconds, doubling up to 10, between reads, and ends with the
// context's error, and the last answer it had, when the context ends. changed, when not nil, is
// called with each new status. A poll that fails with a transport error, a 429 or a 5xx does not
// end the wait: failed, when not nil, is told, and polling goes on.
func (c *Client) Poll(ctx context.Context, w catalogue.Wait, id string, changed func(string), failed func(error)) (*PollResult, error) {
	interval := pollFirst
	var last *PollResult
	var previous string
	for {
		if err := ctx.Err(); err != nil {
			return last, err
		}
		resp, err := c.Do(ctx, w.Read, Inputs{w.Parameter: id})
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return last, ctxErr
			}
			if !transientPoll(err) {
				return last, err
			}
			// The work is still running on the server; only the read failed.
			if failed != nil {
				failed(err)
			}
			if err := c.sleep(ctx, interval); err != nil {
				return last, err
			}
			interval = min(interval*2, pollMax)
			continue
		}
		status, confirmable, err := readStatus(resp.Body, w.Attribute)
		if err != nil {
			return last, fmt.Errorf("%s: %w", w.Read, err)
		}
		last = &PollResult{Status: status, Body: resp.Body}
		if changed != nil && status != previous {
			changed(status)
		}
		previous = status
		switch {
		case slices.Contains(w.Success, status):
			last.Outcome = PollSucceeded
			return last, nil
		case slices.Contains(w.Failure, status):
			last.Outcome = PollFailed
			return last, nil
		case w.StopWhenConfirmable && confirmable:
			last.Outcome = PollConfirmable
			return last, nil
		}
		if err := c.sleep(ctx, interval); err != nil {
			return last, err
		}
		interval = min(interval*2, pollMax)
	}
}

// transientPoll reports whether a failed poll leaves the wait running: a transport error, a 429
// or a 5xx. A 401, 403, 404 or any other answer ends it.
func transientPoll(err error) bool {
	var transport *TransportError
	if errors.As(err, &transport) {
		return true
	}
	var api *APIError
	return errors.As(err, &api) && (api.Status == http.StatusTooManyRequests || api.Status >= http.StatusInternalServerError)
}

func readStatus(body []byte, attribute string) (string, bool, error) {
	var doc struct {
		Data struct {
			Attributes map[string]json.RawMessage `json:"attributes"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &doc); err != nil {
		return "", false, fmt.Errorf("reading the polled resource: %w", err)
	}
	var status string
	if raw, ok := doc.Data.Attributes[attribute]; ok {
		_ = json.Unmarshal(raw, &status)
	}
	var actions struct {
		Confirmable bool `json:"is-confirmable"`
	}
	if raw, ok := doc.Data.Attributes["actions"]; ok {
		_ = json.Unmarshal(raw, &actions)
	}
	return status, actions.Confirmable, nil
}
