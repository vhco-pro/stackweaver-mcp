// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"
)

func pageDoc(current int, next *int, total int, ids ...string) string {
	data := make([]string, len(ids))
	for i, id := range ids {
		data[i] = fmt.Sprintf(`{"id":%q,"type":"workspaces","attributes":{"name":%q}}`, id, id)
	}
	nextJSON := "null"
	if next != nil {
		nextJSON = strconv.Itoa(*next)
	}
	return fmt.Sprintf(`{"data":[%s],"meta":{"pagination":{"current-page":%d,"next-page":%s,"page-size":2,"prev-page":null,"total-count":%d,"total-pages":%d}}}`,
		strings.Join(data, ","), current, nextJSON, total, (total+1)/2)
}

func ptr(i int) *int { return &i }

func jsonAPI(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/vnd.api+json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(body))
}

const wsKey = "get-api-v2-organizations-name-workspaces"

func TestPagesFollowsNextPageWithFiltersKept(t *testing.T) {
	api := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("filter[tagged][0][key]") != "env" {
			jsonAPI(w, 400, `{"errors":[{"status":"400","title":"filter lost"}]}`)
			return
		}
		switch r.URL.Query().Get("page[number]") {
		case "", "1":
			jsonAPI(w, 200, pageDoc(1, ptr(2), 5, "a", "b"))
		case "2":
			jsonAPI(w, 200, pageDoc(2, ptr(3), 5, "c", "d"))
		default:
			jsonAPI(w, 200, pageDoc(3, nil, 5, "e"))
		}
	})
	c := loadedClient(t, api.srv.URL)
	pages, err := c.Pages(context.Background(), wsKey, Inputs{"name": "acme", "filter[tagged][0][key]": "env"})
	if err != nil {
		t.Fatalf("Pages: %v", err)
	}
	if len(pages) != 3 || api.count() != 3 {
		t.Fatalf("%d pages from %d requests, want 3 and 3", len(pages), api.count())
	}
	if !strings.Contains(string(pages[2]), `"e"`) {
		t.Fatalf("last page = %s", pages[2])
	}
}

func TestPaginationFailuresAreIncomplete(t *testing.T) {
	limited := func(c *Client) { c.maxRequests = 5; c.retries = 0 }
	cases := []struct {
		name   string
		key    string
		in     Inputs
		handle http.HandlerFunc
		run    func(*Client, Inputs) error
		sent   int
	}{
		{
			name: "page repeats next-page", key: wsKey, in: Inputs{"name": "acme"},
			handle: func(w http.ResponseWriter, _ *http.Request) { jsonAPI(w, 200, pageDoc(2, ptr(2), 9, "x")) },
			sent:   2,
		},
		{
			name: "page fails on page 3", key: wsKey, in: Inputs{"name": "acme"},
			handle: func(w http.ResponseWriter, r *http.Request) {
				n, _ := strconv.Atoi(r.URL.Query().Get("page[number]"))
				if n == 3 {
					jsonAPI(w, 500, `{"errors":[{"status":"500","title":"boom"}]}`)
					return
				}
				jsonAPI(w, 200, pageDoc(max(n, 1), ptr(max(n, 1)+1), 99, "x"))
			},
			sent: 3,
		},
		{
			name: "page never ends", key: wsKey, in: Inputs{"name": "acme"},
			handle: func(w http.ResponseWriter, r *http.Request) {
				n, _ := strconv.Atoi(r.URL.Query().Get("page[number]"))
				jsonAPI(w, 200, pageDoc(max(n, 1), ptr(max(n, 1)+1), 9999, "x"))
			},
			sent: 5,
		},
		{
			name: "cursor does not advance", key: "get-api-v2-ansible-jobs-id-events", in: Inputs{"id": "j-1"},
			handle: func(w http.ResponseWriter, _ *http.Request) {
				jsonAPI(w, 200, `{"data":[{"id":"e1","type":"events","attributes":{"counter":7}}]}`)
			},
			run: func(c *Client, in Inputs) error {
				_, err := c.Cursor(context.Background(), "get-api-v2-ansible-jobs-id-events", in)
				return err
			},
			sent: 2,
		},
		{
			name: "cursor fails", key: "get-api-v2-ansible-jobs-id-events", in: Inputs{"id": "j-1"},
			handle: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("after") == "" {
					jsonAPI(w, 200, `{"data":[{"id":"e1","type":"events","attributes":{"counter":1}}]}`)
					return
				}
				jsonAPI(w, 503, `{"errors":[{"status":"503","title":"down"}]}`)
			},
			run: func(c *Client, in Inputs) error {
				_, err := c.Cursor(context.Background(), "get-api-v2-ansible-jobs-id-events", in)
				return err
			},
			sent: 2,
		},
		{
			name: "cursor never ends", key: "get-api-v2-ansible-jobs-id-events", in: Inputs{"id": "j-1"},
			handle: func(w http.ResponseWriter, r *http.Request) {
				after, _ := strconv.Atoi(r.URL.Query().Get("after"))
				jsonAPI(w, 200, fmt.Sprintf(`{"data":[{"id":"e","type":"events","attributes":{"counter":%d}}]}`, after+1))
			},
			run: func(c *Client, in Inputs) error {
				_, err := c.Cursor(context.Background(), "get-api-v2-ansible-jobs-id-events", in)
				return err
			},
			sent: 5,
		},
		{
			name: "offset fails", key: "get-api-v2-runs-id-logs-plan", in: Inputs{"id": "run-1"},
			handle: func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("offset") == "0" {
					_, _ = w.Write([]byte("hello "))
					return
				}
				jsonAPI(w, 502, `{"errors":[{"status":"502","title":"bad gateway"}]}`)
			},
			run: func(c *Client, in Inputs) error {
				_, err := c.Text(context.Background(), "get-api-v2-runs-id-logs-plan", in, 0)
				return err
			},
			sent: 2,
		},
		{
			name: "offset never empties", key: "get-api-v2-runs-id-logs-plan", in: Inputs{"id": "run-1"},
			handle: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("more ")) },
			run: func(c *Client, in Inputs) error {
				_, err := c.Text(context.Background(), "get-api-v2-runs-id-logs-plan", in, 0)
				return err
			},
			sent: 5,
		},
		{
			name: "chunk longer than asked for", key: "get-api-v2-runs-id-logs-plan", in: Inputs{"id": "run-1"},
			handle: func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(make([]byte, 65)) },
			run: func(c *Client, in Inputs) error {
				c.chunk = 64
				_, err := c.Text(context.Background(), "get-api-v2-runs-id-logs-plan", in, 0)
				if !errors.Is(err, ErrResponseTooLarge) {
					return fmt.Errorf("not refused as too large: %v", err)
				}
				return err
			},
			sent: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newRecorder(t, tc.handle)
			c := loadedClient(t, api.srv.URL)
			limited(c)
			run := tc.run
			if run == nil {
				run = func(c *Client, in Inputs) error { _, err := c.Pages(context.Background(), tc.key, in); return err }
			}
			err := run(c, tc.in)
			var inc *IncompleteError
			if !errors.As(err, &inc) {
				t.Fatalf("err = %v, want an *IncompleteError", err)
			}
			if got := api.count(); got != tc.sent {
				t.Fatalf("%d requests sent, want %d", got, tc.sent)
			}
		})
	}
}

func TestCursorReadsUntilEmpty(t *testing.T) {
	api := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		after, _ := strconv.Atoi(r.URL.Query().Get("after"))
		if after >= 4 {
			jsonAPI(w, 200, `{"data":[]}`)
			return
		}
		jsonAPI(w, 200, fmt.Sprintf(`{"data":[{"id":"a","type":"events","attributes":{"counter":%d}},{"id":"b","type":"events","attributes":{"counter":%d}}]}`, after+1, after+2))
	})
	c := loadedClient(t, api.srv.URL)
	pages, err := c.Cursor(context.Background(), "get-api-v2-ansible-jobs-id-events", Inputs{"id": "j-1"})
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 || api.count() != 3 {
		t.Fatalf("%d non-empty pages from %d requests, want 2 and 3", len(pages), api.count())
	}
}

func TestTextTailKeepsTheLastBytes(t *testing.T) {
	log := strings.Repeat("0123456789", 30)
	api := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		lim, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		end := min(off+lim, len(log))
		if off >= len(log) {
			return
		}
		_, _ = w.Write([]byte(log[off:end]))
	})
	c := loadedClient(t, api.srv.URL)
	c.chunk = 64
	got, err := c.Text(context.Background(), "get-api-v2-runs-id-logs-plan", Inputs{"id": "run-1"}, 25)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Text) != log[len(log)-25:] || !got.Truncated || got.Start != int64(len(log)-25) {
		t.Fatalf("tail = %q truncated=%v start=%d", got.Text, got.Truncated, got.Start)
	}
	whole, err := c.Text(context.Background(), "get-api-v2-runs-id-logs-plan", Inputs{"id": "run-1"}, 0)
	if err != nil || string(whole.Text) != log || whole.Truncated {
		t.Fatalf("whole log: %v truncated=%v len=%d", err, whole.Truncated, len(whole.Text))
	}
}

func TestLastPagesReadsFromTheEnd(t *testing.T) {
	api := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.URL.Query().Get("page[number]"))
		n = max(n, 1)
		var next *int
		if n < 3 {
			next = ptr(n + 1)
		}
		jsonAPI(w, 200, pageDoc(n, next, 6, fmt.Sprintf("p%d", n)))
	})
	c := loadedClient(t, api.srv.URL)
	pages, err := c.LastPages(context.Background(), wsKey, Inputs{"name": "acme"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 || !strings.Contains(string(pages[0]), "p3") || !strings.Contains(string(pages[1]), "p2") {
		t.Fatalf("pages = %q, want page 3 then page 2", pages)
	}
}

// A list that grows during the call has a new last page (job events of a running job).
func TestLastPagesFollowsAGrowingList(t *testing.T) {
	for _, tc := range []struct {
		name   string
		grows  int // how many requests add a page
		budget int
		want   string
		sent   int
	}{
		{name: "a page is added", grows: 1, budget: 10, want: "p3", sent: 3},
		{name: "it never stops growing", grows: 100, budget: 5, sent: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sent := 0
			api := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
				n, _ := strconv.Atoi(r.URL.Query().Get("page[number]"))
				total := 2 + min(sent, tc.grows)
				sent++
				var next *int
				if n < total {
					next = ptr(n + 1)
				}
				jsonAPI(w, 200, pageDoc(n, next, total*2, fmt.Sprintf("p%d", n)))
			})
			c := loadedClient(t, api.srv.URL)
			c.maxRequests = tc.budget
			pages, err := c.LastPages(context.Background(), wsKey, Inputs{"name": "acme"}, 1)
			if tc.want == "" {
				var incomplete *IncompleteError
				if !errors.As(err, &incomplete) || pages != nil {
					t.Fatalf("pages %q, err %v, want an *IncompleteError", pages, err)
				}
			} else if err != nil || len(pages) != 1 || !strings.Contains(string(pages[0]), tc.want) {
				t.Fatalf("pages %q, err %v, want only %s", pages, err, tc.want)
			}
			if api.count() != tc.sent {
				t.Errorf("%d requests, want %d", api.count(), tc.sent)
			}
		})
	}
}

func TestTypedErrorsPerStatus(t *testing.T) {
	cases := []struct {
		status int
		want   error
	}{
		{401, ErrUnauthorized}, {403, ErrForbidden}, {404, ErrNotFound}, {429, ErrRateLimited}, {500, ErrServer}, {503, ErrServer},
	}
	for _, tc := range cases {
		t.Run(strconv.Itoa(tc.status), func(t *testing.T) {
			api := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
				jsonAPI(w, tc.status, `{"errors":[{"status":"x","code":"c","title":"T","detail":"D"}]}`)
			})
			c := loadedClient(t, api.srv.URL)
			c.retries = 0
			_, err := c.Do(context.Background(), "get-api-v2-account-details", Inputs{})
			var apiErr *APIError
			if !errors.Is(err, tc.want) || !errors.As(err, &apiErr) {
				t.Fatalf("err = %v, want %v as an *APIError", err, tc.want)
			}
			if apiErr.Status != tc.status || apiErr.Code != "c" || apiErr.Title != "T" || apiErr.Detail != "D" {
				t.Fatalf("APIError = %+v", apiErr)
			}
		})
	}

	// A body that is not a JSON:API error document is not echoed.
	api := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(500)
		_, _ = w.Write([]byte("<html>stack trace with secrets</html>"))
	})
	c := loadedClient(t, api.srv.URL)
	c.retries = 0
	_, err := c.Do(context.Background(), "get-api-v2-account-details", Inputs{})
	if err == nil || strings.Contains(err.Error(), "secrets") {
		t.Fatalf("err = %v, want an error without the body", err)
	}
}

// A refused write must not be reported as a refused read: the text names no kind of access.
func TestForbiddenTextFitsReadsAndWrites(t *testing.T) {
	err := &APIError{Key: "post-api-v2-runs-id-actions-apply", Status: http.StatusForbidden, Title: "Forbidden"}
	const want = "post-api-v2-runs-id-actions-apply: HTTP 403: this token is not permitted to do that: Forbidden"
	if got := err.Error(); got != want {
		t.Fatalf("Error() = %q, want %q", got, want)
	}
}

func TestRetriesAreBounded(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		header   string
		retries  int
		sent     int
		wantWait time.Duration
	}{
		{"429 with Retry-After", 429, "3", 2, 3, 3 * time.Second},
		{"Retry-After capped", 503, "120", 2, 3, MaxRetryAfter},
		{"502 without Retry-After", 502, "", 2, 3, retryBackoff},
		{"504 with retries off", 504, "", 0, 1, 0},
		{"404 is not retried", 404, "", 2, 1, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			api := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
				if tc.header != "" {
					w.Header().Set("Retry-After", tc.header)
				}
				jsonAPI(w, tc.status, `{"errors":[{"status":"x","title":"no"}]}`)
			})
			c := loadedClient(t, api.srv.URL)
			c.retries = tc.retries
			var waits []time.Duration
			c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
			if _, err := c.Do(context.Background(), "get-api-v2-account-details", Inputs{}); err == nil {
				t.Fatal("no error")
			}
			if api.count() != tc.sent {
				t.Fatalf("%d requests, want %d", api.count(), tc.sent)
			}
			for _, w := range waits {
				if w != tc.wantWait {
					t.Fatalf("waited %s, want %s", w, tc.wantWait)
				}
			}
		})
	}
}

// The caller's own deadline is reported as such and ends the retries; a request that runs out of its own time is retried.
func TestCallerDeadlineIsNotRetried(t *testing.T) {
	api := newRecorder(t, func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() })
	c := loadedClient(t, api.srv.URL)
	c.sleep = func(context.Context, time.Duration) error { return nil }
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	_, err := c.Do(ctx, "get-api-v2-account-details", Inputs{})
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrServer) || api.count() != 1 {
		t.Errorf("%d requests, err = %v, want one and the deadline", api.count(), err)
	}
	c.http.Timeout = 50 * time.Millisecond
	_, err = c.Do(t.Context(), "get-api-v2-account-details", Inputs{})
	if !errors.Is(err, ErrServer) || api.count() != 1+1+DefaultRetries {
		t.Errorf("%d requests in all, err = %v, want the retries and a server failure", api.count(), err)
	}
}
