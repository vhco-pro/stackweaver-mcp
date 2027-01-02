// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/michielvha/stackweaver/backend/internal/apiclient/catalogue"
)

var runWait = catalogue.Wait{
	Read: "get-api-v2-account-details", Parameter: "id", Attribute: "status",
	Success: []string{"applied"}, Failure: []string{"errored"}, StopWhenConfirmable: true,
}

// statusServer answers each poll with the next status of the script, repeating the last.
func statusServer(t *testing.T, statuses []string, confirmable int) (*recorder, *atomic.Int32) {
	t.Helper()
	var n atomic.Int32
	return newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		i := int(n.Add(1)) - 1
		if i >= len(statuses) {
			i = len(statuses) - 1
		}
		conf := "false"
		if confirmable >= 0 && i >= confirmable {
			conf = "true"
		}
		w.Header().Set("Content-Type", "application/vnd.api+json")
		_, _ = w.Write([]byte(`{"data":{"id":"run-1","type":"runs","attributes":{"status":"` + statuses[i] + `","actions":{"is-confirmable":` + conf + `}}}}`))
	}), &n
}

func pollClient(t *testing.T, origin string) (*Client, *[]time.Duration) {
	t.Helper()
	c := loadedClient(t, origin)
	// The poll read takes the run's ID; the test catalogue's account read stands in for it.
	for i := range c.cat.Operations {
		if c.cat.Operations[i].Key == runWait.Read {
			c.cat.Operations[i].Path = "/api/v2/runs/{id}"
			c.cat.Operations[i].Inputs = []catalogue.Input{{Name: "id", In: "path", Type: "string", Required: true}}
		}
	}
	var waits []time.Duration
	c.sleep = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}
	return c, &waits
}

// AC-08: Poll ends at success, failure or confirmation, keeps polling on a status it does not
// know, backs off from 2 to 10 seconds and stops when its context ends.
func TestPoll(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		api, _ := statusServer(t, []string{"pending", "planning", "applying", "applied"}, -1)
		c, waits := pollClient(t, api.srv.URL)
		res, err := c.Poll(context.Background(), runWait, "run-1", nil, nil)
		if err != nil || res.Outcome != PollSucceeded || res.Status != "applied" {
			t.Fatalf("%+v %v", res, err)
		}
		if want := []time.Duration{2 * time.Second, 4 * time.Second, 8 * time.Second}; !slices.Equal(*waits, want) {
			t.Errorf("waits %v, want %v", *waits, want)
		}
		if api.last().URL.Path != "/api/v2/runs/run-1" {
			t.Errorf("polled %s", api.last().URL.Path)
		}
	})
	t.Run("failure", func(t *testing.T) {
		api, _ := statusServer(t, []string{"planning", "errored"}, -1)
		c, _ := pollClient(t, api.srv.URL)
		res, err := c.Poll(context.Background(), runWait, "run-1", nil, nil)
		if err != nil || res.Outcome != PollFailed || res.Status != "errored" {
			t.Fatalf("%+v %v", res, err)
		}
	})
	t.Run("confirmation", func(t *testing.T) {
		api, _ := statusServer(t, []string{"planning", "planned"}, 1)
		c, _ := pollClient(t, api.srv.URL)
		res, err := c.Poll(context.Background(), runWait, "run-1", nil, nil)
		if err != nil || res.Outcome != PollConfirmable || res.Status != "planned" {
			t.Fatalf("%+v %v", res, err)
		}
	})
	t.Run("an unknown status until the deadline, interval capped", func(t *testing.T) {
		api, n := statusServer(t, []string{"brand_new_status"}, -1)
		c, waits := pollClient(t, api.srv.URL)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		c.sleep = func(ctx context.Context, d time.Duration) error {
			*waits = append(*waits, d)
			if len(*waits) == 6 {
				return context.DeadlineExceeded
			}
			return ctx.Err()
		}
		res, err := c.Poll(ctx, runWait, "run-1", nil, nil)
		if !errors.Is(err, context.DeadlineExceeded) || res == nil || res.Status != "brand_new_status" {
			t.Fatalf("%+v %v, want the deadline with the last status", res, err)
		}
		if (*waits)[len(*waits)-1] != 10*time.Second || n.Load() != 6 {
			t.Errorf("waits %v polls %d", *waits, n.Load())
		}
	})
	t.Run("cancellation", func(t *testing.T) {
		api, _ := statusServer(t, []string{"running"}, -1)
		c, _ := pollClient(t, api.srv.URL)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := c.Poll(ctx, runWait, "run-1", nil, nil); !errors.Is(err, context.Canceled) {
			t.Fatalf("err %v, want context.Canceled", err)
		}
	})
	t.Run("status changes are reported", func(t *testing.T) {
		api, _ := statusServer(t, []string{"pending", "pending", "applying", "applied"}, -1)
		c, _ := pollClient(t, api.srv.URL)
		var seen []string
		if _, err := c.Poll(context.Background(), runWait, "run-1", func(s string) { seen = append(seen, s) }, nil); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(seen, []string{"pending", "applying", "applied"}) {
			t.Errorf("changes %v", seen)
		}
	})
}

// AC-21: a poll that fails with a transport error, a 429 or a 5xx leaves the work running, so the
// wait goes on and reports the failure; a 401, 403 or 404 ends it.
func TestPollRidesOutTransientErrors(t *testing.T) {
	var n atomic.Int32
	api := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		switch i := n.Add(1); {
		case i == 2:
			hj, _ := w.(http.Hijacker)
			conn, _, _ := hj.Hijack()
			_ = conn.Close()
		case i >= 3 && i <= 5:
			w.Header().Set("Retry-After", "0")
			w.WriteHeader(http.StatusTooManyRequests)
		case i >= 6 && i <= 8:
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			status := "applying"
			if i > 9 {
				status = "applied"
			}
			_, _ = w.Write([]byte(`{"data":{"id":"run-1","type":"runs","attributes":{"status":"` + status + `"}}}`))
		}
	})
	c, _ := pollClient(t, api.srv.URL)
	var failures []error
	res, err := c.Poll(context.Background(), runWait, "run-1", nil, func(err error) { failures = append(failures, err) })
	if err != nil || res.Outcome != PollSucceeded {
		t.Fatalf("%+v %v, want success after the transient failures", res, err)
	}
	if !slices.ContainsFunc(failures, func(e error) bool { return errors.Is(e, ErrRateLimited) }) ||
		!slices.ContainsFunc(failures, func(e error) bool { return errors.Is(e, ErrServer) }) {
		t.Errorf("failures reported %v, want a rate limit and a server error among them", failures)
	}

	for name, code := range map[string]int{"401": http.StatusUnauthorized, "403": http.StatusForbidden, "404": http.StatusNotFound} {
		t.Run(name, func(t *testing.T) {
			var polls atomic.Int32
			api := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
				polls.Add(1)
				w.WriteHeader(code)
			})
			c, _ := pollClient(t, api.srv.URL)
			_, err := c.Poll(context.Background(), runWait, "run-1", nil, func(error) { t.Error("a final error reported as transient") })
			var apiErr *APIError
			if !errors.As(err, &apiErr) || apiErr.Status != code || polls.Load() != 1 {
				t.Errorf("err %v after %d polls, want HTTP %d after one", err, polls.Load(), code)
			}
		})
	}
}
