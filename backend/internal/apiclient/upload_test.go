// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const uploadToken = "up+load/token==" //nolint:gosec // a test fixture, not a credential

func uploadClient(t *testing.T, origin string) *Client {
	t.Helper()
	c, err := New(Config{Origin: origin, Token: testToken, CacheDir: t.TempDir(), AllowWrites: true, Timeout: 50 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// The archive goes to the client's own origin with the upload token, its length and no API token,
// whatever host the address names, and is not bound by the limit of an ordinary request.
func TestUploadConfiguration(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		if r.Method != http.MethodPut || r.URL.Path != "/api/v2/configuration-versions/cv-1/upload" || r.URL.Query().Get("token") != uploadToken {
			t.Errorf("request %s %s", r.Method, r.URL)
		}
		if r.Header.Get("Authorization") != "" || r.ContentLength != 7 || string(body) != "archive" {
			t.Errorf("headers %v, length %d, body %q", r.Header, r.ContentLength, body)
		}
		time.Sleep(150 * time.Millisecond)
		_, _ = w.Write([]byte(`{"data":{"id":"cv-1"}}`))
	}))
	defer srv.Close()
	resp, err := uploadClient(t, srv.URL).UploadConfiguration(t.Context(), "cv-1",
		"https://elsewhere.example.com/api/v2/configuration-versions/cv-1/upload?token=up%2Bload%2Ftoken%3D%3D", strings.NewReader("archive"), 7)
	if err != nil || calls.Load() != 1 || !strings.Contains(string(resp.Body), "cv-1") {
		t.Errorf("error %v, %d calls", err, calls.Load())
	}
}

// An address that is not this version's upload address is refused before anything is sent, and
// its token is not in the message.
func TestUploadAddressIsChecked(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls.Add(1) }))
	defer srv.Close()
	for _, address := range []string{
		"", "::", "/api/v2/configuration-versions/cv-1/upload",
		"/api/v2/configuration-versions/cv-2/upload?token=" + uploadToken,
		"/api/v2/workspaces/ws-1?token=" + uploadToken,
		"/api/v2/configuration-versions/cv-1/../cv-1/upload?token=" + uploadToken,
	} {
		_, err := uploadClient(t, srv.URL).UploadConfiguration(t.Context(), "cv-1", address, strings.NewReader("x"), 1)
		if !errors.Is(err, ErrConfinement) || strings.Contains(err.Error(), "token==") {
			t.Errorf("%q: %v", address, err)
		}
	}
	if calls.Load() != 0 {
		t.Errorf("%d requests", calls.Load())
	}
	reader, err := New(Config{Origin: srv.URL, Token: testToken, CacheDir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reader.UploadConfiguration(t.Context(), "cv-1", "/api/v2/configuration-versions/cv-1/upload?token=x", strings.NewReader("x"), 1); !errors.Is(err, ErrWritesNotAllowed) {
		t.Errorf("a client without writes: %v", err)
	}
}

// An upload is sent once, whatever happens, and no error holds its token.
func TestUploadFailures(t *testing.T) {
	address := "/api/v2/configuration-versions/cv-1/upload?token=up%2Bload%2Ftoken%3D%3D"
	for name, c := range map[string]struct {
		answer  func(w http.ResponseWriter, r *http.Request)
		unknown bool
		want    string
	}{
		"refused": {func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"errors":[{"status":"413","title":"Request Entity Too Large","detail":"at most 5 bytes for ` + uploadToken + `"}]}`))
		}, false, "at most 5 bytes"},
		"too many requests": {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTooManyRequests) }, false, "429"},
		"server error":      {func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }, true, "502"},
		"answer lost": {func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body)
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		}, true, "may have been applied"},
		"redirect": {func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example.com/", http.StatusTemporaryRedirect)
		}, false, "redirect"},
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				c.answer(w, r)
			}))
			defer srv.Close()
			_, err := uploadClient(t, srv.URL).UploadConfiguration(t.Context(), "cv-1", address, strings.NewReader("archive"), 7)
			if err == nil || !strings.Contains(err.Error(), c.want) || errors.Is(err, ErrOutcomeUnknown) != c.unknown || calls.Load() != 1 {
				t.Errorf("error %v after %d calls", err, calls.Load())
			}
			if err != nil && (strings.Contains(err.Error(), uploadToken) || strings.Contains(err.Error(), "up%2Bload")) {
				t.Errorf("the error holds the upload token: %v", err)
			}
		})
	}
	srv := httptest.NewServer(http.NotFoundHandler())
	origin := srv.URL
	srv.Close()
	_, err := uploadClient(t, origin).UploadConfiguration(t.Context(), "cv-1", address, strings.NewReader("archive"), 7)
	if err == nil || errors.Is(err, ErrOutcomeUnknown) || strings.Contains(err.Error(), "token=") {
		t.Errorf("no server: %v", err)
	}
}

// An upload that makes no progress ends by itself.
func TestStalledUploadEnds(t *testing.T) {
	old := uploadStall
	uploadStall = 100 * time.Millisecond
	defer func() { uploadStall = old }()
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer srv.Close()
	defer close(release)
	_, err := uploadClient(t, srv.URL).UploadConfiguration(t.Context(), "cv-1", "/api/v2/configuration-versions/cv-1/upload?token=one-time", strings.NewReader("archive"), 7)
	if !errors.Is(err, ErrOutcomeUnknown) || !strings.Contains(err.Error(), "no progress") {
		t.Errorf("error %v", err)
	}
}

// The API's limits end a large upload early, known by its length or found while reading. The
// reason must arrive, not a broken connection.
func TestTooLargeUploadSaysWhy(t *testing.T) {
	const size = 40 << 20
	for name, early := range map[string]bool{"by its length": true, "while reading": false} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if !early {
				_, _ = io.Copy(io.Discard, http.MaxBytesReader(w, r.Body, 1<<20))
			}
			w.WriteHeader(http.StatusRequestEntityTooLarge)
			_, _ = w.Write([]byte(`{"errors":[{"detail":"at most 1 MiB"}]}`))
		}))
		read := &counter{Reader: io.LimitReader(zeros{}, size)}
		_, err := uploadClient(t, srv.URL).UploadConfiguration(t.Context(), "cv-1", "/api/v2/configuration-versions/cv-1/upload?token=one-time", read, size)
		if err == nil || !strings.Contains(err.Error(), "at most 1 MiB") {
			t.Errorf("%s: %v", name, err)
		}
		if early && read.n.Load() != 0 {
			t.Errorf("%d bytes were sent before the refusal", read.n.Load())
		}
		srv.Close()
	}
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) { clear(p); return len(p), nil }

type counter struct {
	io.Reader
	n atomic.Int64
}

func (c *counter) Read(p []byte) (int, error) {
	n, err := c.Reader.Read(p)
	c.n.Add(int64(n))
	return n, err
}
