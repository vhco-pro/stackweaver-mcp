// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"errors"
	"net/http"
	"time"
)

// retryBackoff is the wait before a retry the API gave no Retry-After for.
const retryBackoff = 500 * time.Millisecond

// retryable says whether a failed read may be retried and how long to wait first: after a 429,
// 502, 503 or 504, honouring Retry-After up to MaxRetryAfter, and after a transport failure.
func retryable(err error) (time.Duration, bool) {
	var api *APIError
	if errors.As(err, &api) {
		switch api.Status {
		case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
			wait := retryBackoff
			if api.RetryAfter > 0 {
				wait = min(api.RetryAfter, MaxRetryAfter)
			}
			return wait, true
		}
		return 0, false
	}
	var transport *TransportError
	if errors.As(err, &transport) {
		return retryBackoff, true
	}
	return 0, false
}
