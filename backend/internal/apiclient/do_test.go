// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

// recorder is an API that records every request it gets and answers with handle.
type recorder struct {
	mu       sync.Mutex
	requests []*http.Request
	srv      *httptest.Server
}

func newRecorder(t *testing.T, handle http.HandlerFunc) *recorder {
	t.Helper()
	r := &recorder{}
	r.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		r.requests = append(r.requests, req.Clone(req.Context()))
		r.mu.Unlock()
		handle(w, req)
	}))
	t.Cleanup(r.srv.Close)
	return r
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests)
}

func (r *recorder) last() *http.Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.requests[len(r.requests)-1]
}

// loadedClient is a Client over srv whose catalogue is the test catalogue, loaded without a
// request so request counts start at zero.
func loadedClient(t *testing.T, origin string) *Client {
	t.Helper()
	c := newTestClient(t, origin, t.TempDir())
	c.cat = testCatalogue()
	return c
}

func okJSON(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/vnd.api+json")
	_, _ = w.Write([]byte(`{"data":[]}`))
}

func TestDoSendsTheBuiltRequestWithTheTokenLast(t *testing.T) {
	api := newRecorder(t, okJSON)
	c := loadedClient(t, api.srv.URL)
	_, err := c.Do(context.Background(), "get-api-v2-organizations-name-workspaces", Inputs{
		"name": "acme corp", "filter[tagged][0][key]": "env", "filter[tagged][0][value]": "prod",
		"filter[tagged][1][key]": "team", "page[size]": "3",
	})
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	req := api.last()
	if req.Method != http.MethodGet || req.URL.EscapedPath() != "/api/v2/organizations/acme%20corp/workspaces" {
		t.Fatalf("sent %s %s", req.Method, req.URL.EscapedPath())
	}
	q := req.URL.Query()
	if q.Get("filter[tagged][1][key]") != "team" || q.Get("filter[tagged][0][value]") != "prod" || q.Get("page[size]") != "3" {
		t.Fatalf("query = %v", q)
	}
	if req.Header.Get("Authorization") != "Bearer "+testToken {
		t.Fatalf("Authorization = %q", req.Header.Get("Authorization"))
	}
}

func TestDoRefusesBeforeAnyRequest(t *testing.T) {
	api := newRecorder(t, okJSON)
	c := loadedClient(t, api.srv.URL)
	ws := "get-api-v2-organizations-name-workspaces"
	cases := []struct {
		name string
		key  string
		in   Inputs
		want error
	}{
		{"unknown key", "get-api-v2-nothing", Inputs{}, ErrNotOffered},
		{"not a read", "post-api-v2-widgets", Inputs{}, ErrNotARead},
		{"missing path input", ws, Inputs{}, ErrMissingInput},
		{"unknown input", ws, Inputs{"name": "acme", "filter[status]": "x"}, ErrUnknownInput},
		{"gapped family", ws, Inputs{"name": "acme", "filter[tagged][0][key]": "a", "filter[tagged][2][key]": "c"}, ErrIndexGap},
		{"dot dot", ws, Inputs{"name": ".."}, ErrBadPathParameter},
		{"dot", ws, Inputs{"name": "."}, ErrBadPathParameter},
		{"empty", ws, Inputs{"name": ""}, ErrBadPathParameter},
		{"slash", ws, Inputs{"name": "a/../../admin"}, ErrBadPathParameter},
		{"value without key", ws, Inputs{"name": "acme", "filter[tagged][0][key]": "a", "filter[tagged][1][value]": "b"}, ErrIndexGap},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.Do(context.Background(), tc.key, tc.in)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
		})
	}
	if n := api.count(); n != 0 {
		t.Fatalf("%d requests sent; every refusal must happen before I/O", n)
	}
}

// Other characters are escaped and stay in their segment; a key-only tag pair beside a key-value
// pair is a valid filter.
func TestDoEscapesParametersAndAcceptsKeyOnlyPairs(t *testing.T) {
	api := newRecorder(t, okJSON)
	c := loadedClient(t, api.srv.URL)
	if _, err := c.Do(context.Background(), "get-api-v2-organizations-name-workspaces", Inputs{
		"name": "a b?c#d", "filter[tagged][0][key]": "env", "filter[tagged][0][value]": "prod", "filter[tagged][1][key]": "team",
	}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if got := api.last().URL.EscapedPath(); got != "/api/v2/organizations/a%20b%3Fc%23d/workspaces" {
		t.Fatalf("path = %s, want the parameter escaped into one segment", got)
	}
}

// The final check refuses a URL that left the origin or the operation's template, whatever
// built it.
func TestDoChecksTheFinalURL(t *testing.T) {
	api := newRecorder(t, okJSON)
	cases := []struct {
		name   string
		mutate func(*url.URL)
	}{
		{"other host", func(u *url.URL) { u.Host = "evil.example:443" }},
		{"other scheme", func(u *url.URL) { u.Scheme = "https" }},
		{"other path", func(u *url.URL) { u.Path = "/api/v2/admin/users"; u.RawPath = "" }},
		{"decoded slash", func(u *url.URL) {
			u.Path = "/api/v2/organizations/a/b/workspaces"
			u.RawPath = "/api/v2/organizations/a%2Fb/workspaces"
		}},
		{"extra segment", func(u *url.URL) {
			u.Path = "/api/v2/organizations/acme/extra/workspaces"
			u.RawPath = ""
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := loadedClient(t, api.srv.URL)
			c.mutateURL = tc.mutate
			_, err := c.Do(context.Background(), "get-api-v2-organizations-name-workspaces", Inputs{"name": "acme"})
			if !errors.Is(err, ErrConfinement) {
				t.Fatalf("err = %v, want ErrConfinement", err)
			}
		})
	}
	if n := api.count(); n != 0 {
		t.Fatalf("%d requests sent past the final check", n)
	}
}

func TestDoFollowsNoRedirectAndKeepsTheTokenHome(t *testing.T) {
	elsewhere := newRecorder(t, okJSON)
	api := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, elsewhere.srv.URL+r.URL.Path, http.StatusFound) //nolint:gosec // the test redirects on purpose, to prove the client refuses
	})
	c := loadedClient(t, api.srv.URL)
	_, err := c.Do(context.Background(), "get-api-v2-account-details", Inputs{})
	if !errors.Is(err, ErrRedirect) {
		t.Fatalf("err = %v, want ErrRedirect", err)
	}
	if elsewhere.count() != 0 {
		t.Fatal("the redirect was followed")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatal("the error carries the token")
	}
}

func TestErrorsNeverCarryTheToken(t *testing.T) {
	api := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/vnd.api+json")
		w.WriteHeader(http.StatusUnauthorized)
		// The API echoes the token on purpose: the client must scrub it from the error.
		_, _ = w.Write([]byte(`{"errors":[{"status":"401","title":"Unauthorized","detail":"token ` + r.Header.Get("Authorization") + ` is revoked"}]}`)) //nolint:gosec // test server body, not HTML
	})
	c := loadedClient(t, api.srv.URL)
	_, err := c.Do(context.Background(), "get-api-v2-account-details", Inputs{})
	if err == nil {
		t.Fatal("a 401 returned no error")
	}
	if strings.Contains(err.Error(), testToken) {
		t.Fatalf("the error carries the token: %v", err)
	}
	for _, refusal := range []Inputs{{"name": ".."}, {"bogus": "x"}} {
		_, err := c.Do(context.Background(), "get-api-v2-organizations-name-workspaces", refusal)
		if err == nil || strings.Contains(err.Error(), testToken) {
			t.Fatalf("refusal error %v", err)
		}
	}
}
