// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/michielvha/stackweaver/backend/internal/apiclient/catalogue"
)

// catalogueServer serves body at the catalogue path with its fingerprint as ETag, answering 304
// to a matching If-None-Match, and counts the requests.
func catalogueServer(t *testing.T, body func() []byte) (*httptest.Server, *atomic.Int32) {
	t.Helper()
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.URL.Path != CataloguePath {
			http.NotFound(w, r)
			return
		}
		b := body()
		if len(b) == 0 {
			http.NotFound(w, r)
			return
		}
		cat, err := catalogue.Decode(b)
		etag := `"` + cat.Fingerprint + `"`
		if err == nil && r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		if err == nil {
			w.Header().Set("ETag", etag)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(b)
	}))
	t.Cleanup(srv.Close)
	return srv, &hits
}

func newTestClient(t *testing.T, origin, cacheDir string) *Client {
	t.Helper()
	c, err := New(Config{Origin: origin, Token: testToken, CacheDir: cacheDir})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c
}

func TestLoadCachesAndRevalidates(t *testing.T) {
	good := encodedTestCatalogue(t)
	srv, _ := catalogueServer(t, func() []byte { return good })
	dir := t.TempDir()
	c := newTestClient(t, srv.URL, dir)

	info, err := c.Load(context.Background())
	if err != nil {
		t.Fatalf("first load: %v", err)
	}
	if info.Stale || info.Revalidated {
		t.Fatalf("first load info = %+v, want a fresh download", info)
	}
	if _, ok := c.Catalogue().Operation("get-api-v2-account-details"); !ok {
		t.Fatal("the loaded catalogue lacks its operations")
	}

	c2 := newTestClient(t, srv.URL, dir)
	info, err = c2.Load(context.Background())
	if err != nil {
		t.Fatalf("second load: %v", err)
	}
	if !info.Revalidated || info.Stale {
		t.Fatalf("second load info = %+v, want a 304 revalidation from the cache", info)
	}
}

// A cache that cannot be written costs the offline copy, not the session.
func TestLoadWorksWithoutAWritableCache(t *testing.T) {
	good := encodedTestCatalogue(t)
	srv, _ := catalogueServer(t, func() []byte { return good })
	notADir := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(notADir, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	c := newTestClient(t, srv.URL, notADir)
	info, err := c.Load(context.Background())
	if err != nil {
		t.Fatalf("load with an unwritable cache: %v", err)
	}
	if info.CacheError == nil {
		t.Error("the failed cache write was not reported")
	}
	if _, ok := c.Catalogue().Operation("get-api-v2-account-details"); !ok {
		t.Error("the loaded catalogue lacks its operations")
	}
}

func TestLoadFallsBackToTheCacheWhenTheServerIsDown(t *testing.T) {
	good := encodedTestCatalogue(t)
	srv, _ := catalogueServer(t, func() []byte { return good })
	dir := t.TempDir()
	if _, err := newTestClient(t, srv.URL, dir).Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	origin := srv.URL
	srv.Close()

	c := newTestClient(t, origin, dir)
	info, err := c.Load(context.Background())
	if err != nil {
		t.Fatalf("load with the server down: %v", err)
	}
	if !info.Stale {
		t.Fatalf("info = %+v, want the cached copy flagged stale", info)
	}
	if _, ok := c.Catalogue().Operation("get-api-v2-account-details"); !ok {
		t.Fatal("the stale catalogue lacks its operations")
	}

	// A catalogue never moves between origins.
	other := newTestClient(t, "https://other.example.invalid", dir)
	if _, err := other.Load(context.Background()); err == nil {
		t.Fatal("another origin loaded this origin's cached catalogue")
	}
}

func TestLoadReportsBadCataloguesAndKeepsTheCache(t *testing.T) {
	good := encodedTestCatalogue(t)
	var serve atomic.Value
	serve.Store(good)
	srv, _ := catalogueServer(t, func() []byte { b, _ := serve.Load().([]byte); return b })
	dir := t.TempDir()
	if _, err := newTestClient(t, srv.URL, dir).Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	path := cachePath(dir, srv.URL)
	before, err := os.ReadFile(path) //nolint:gosec // a path the test built in its own temp directory
	if err != nil {
		t.Fatalf("no cache file: %v", err)
	}

	cases := []struct {
		name string
		body []byte
		want error
		text string
	}{
		{"missing", []byte(nil), ErrNoCatalogue, "no catalogue"},
		{"format 2", bytes.Replace(good, []byte(`"format": 1`), []byte(`"format": 2`), 1), catalogue.ErrUnsupportedFormat, "format 2"},
		{"tampered", bytes.Replace(good, []byte(`"attributes.name"`), []byte(`"attributes.secret"`), 1), catalogue.ErrFingerprintMismatch, "fingerprint"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.body == nil {
				serve.Store([]byte{})
			} else {
				serve.Store(tc.body)
			}
			_, err := newTestClient(t, srv.URL, dir).Load(context.Background())
			if !errors.Is(err, tc.want) || !strings.Contains(err.Error(), tc.text) {
				t.Fatalf("err = %v, want %v naming %q", err, tc.want, tc.text)
			}
			after, _ := os.ReadFile(path) //nolint:gosec // a path the test built in its own temp directory
			if !bytes.Equal(before, after) {
				t.Fatal("a bad catalogue replaced the cached copy")
			}
		})
	}
}

func TestLoadFallsBackWhenTheServerNeverAnswers(t *testing.T) {
	good := encodedTestCatalogue(t)
	srv, _ := catalogueServer(t, func() []byte { return good })
	dir := t.TempDir()
	if _, err := newTestClient(t, srv.URL, dir).Load(context.Background()); err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	t.Cleanup(func() { close(release); hang.Close() })

	// The hanging server stands in for the same origin: the cache is keyed by origin.
	if err := os.Rename(cachePath(dir, srv.URL), cachePath(dir, hang.URL)); err != nil {
		t.Fatal(err)
	}
	c, err := New(Config{Origin: hang.URL, Token: testToken, CacheDir: dir, Timeout: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	info, err := c.Load(context.Background())
	if err != nil || !info.Stale {
		t.Fatalf("load from a server that never answers: info %+v, err %v; want the cached copy flagged stale", info, err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("the fallback took %s; the timeout did not bound the request", elapsed)
	}
}

func TestConcurrentLoadsLeaveAValidCache(t *testing.T) {
	good := encodedTestCatalogue(t)
	srv, _ := catalogueServer(t, func() []byte { return good })
	dir := t.TempDir()
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := New(Config{Origin: srv.URL, Token: testToken, CacheDir: dir})
			if err == nil {
				_, _ = c.Load(context.Background())
			}
		}()
	}
	wg.Wait()
	raw, err := os.ReadFile(cachePath(dir, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := catalogue.Decode(raw); err != nil {
		t.Fatalf("the cache file is not a valid catalogue after concurrent loads: %v", err)
	}
}

func TestNewRefusesATransportWithoutTLSVerification(t *testing.T) {
	insecure := &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec // the test proves New refuses it
	if _, err := New(Config{Origin: "https://api.example.invalid", Token: testToken, Transport: insecure}); err == nil {
		t.Fatal("New accepted a transport that skips TLS verification")
	}
}
