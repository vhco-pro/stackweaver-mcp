// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// refuseFirstDial fails the first round trip as a refused connection, then sends for real.
type refuseFirstDial struct {
	calls atomic.Int32
	next  http.RoundTripper
}

func (r *refuseFirstDial) RoundTrip(req *http.Request) (*http.Response, error) {
	if r.calls.Add(1) == 1 {
		return nil, &net.OpError{Op: "dial", Net: "tcp", Err: syscall.ECONNREFUSED}
	}
	return r.next.RoundTrip(req)
}

func retryWriteClient(t *testing.T, origin string, transport http.RoundTripper, timeout time.Duration) (*Client, *[]time.Duration) {
	t.Helper()
	c, err := New(Config{Origin: origin, Token: testToken, CacheDir: t.TempDir(), AllowWrites: true, Transport: transport, Timeout: timeout})
	if err != nil {
		t.Fatal(err)
	}
	c.cat = writeCatalogue()
	var waits []time.Duration
	c.sleep = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	return c, &waits
}

// AC-06: a write is retried only when the server cannot have acted on it.
func TestWriteRetries(t *testing.T) {
	body := []byte(`{"data":{"type":"gadgets"}}`)

	t.Run("429 then success", func(t *testing.T) {
		var n atomic.Int32
		api := newRecorder(t, func(w http.ResponseWriter, r *http.Request) {
			if n.Add(1) == 1 {
				w.Header().Set("Retry-After", "1")
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			w.WriteHeader(http.StatusCreated)
		})
		c, waits := retryWriteClient(t, api.srv.URL, nil, 0)
		if _, err := c.Send(context.Background(), "post-api-v2-gadgets", Inputs{}, body, SendOptions{}); err != nil {
			t.Fatal(err)
		}
		if api.count() != 2 || len(*waits) != 1 || (*waits)[0] != time.Second {
			t.Errorf("requests %d waits %v, want 2 and one wait of 1s", api.count(), *waits)
		}
	})

	t.Run("refused dial then success", func(t *testing.T) {
		api := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
		rt := &refuseFirstDial{next: http.DefaultTransport}
		c, _ := retryWriteClient(t, api.srv.URL, rt, 0)
		if _, err := c.Send(context.Background(), "post-api-v2-gadgets", Inputs{}, body, SendOptions{}); err != nil {
			t.Fatal(err)
		}
		if api.count() != 1 || rt.calls.Load() != 2 {
			t.Errorf("server got %d, attempts %d; want one completed request after one refused dial", api.count(), rt.calls.Load())
		}
	})

	t.Run("503 is not retried", func(t *testing.T) {
		api := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) })
		c, _ := retryWriteClient(t, api.srv.URL, nil, 0)
		_, err := c.Send(context.Background(), "post-api-v2-gadgets", Inputs{}, body, SendOptions{})
		// A 5xx may come after the handler acted: the outcome is unknown, never "nothing was changed".
		if !errors.Is(err, ErrOutcomeUnknown) || api.count() != 1 || strings.Contains(err.Error(), "nothing was changed") {
			t.Errorf("err %v requests %d, want ErrOutcomeUnknown after one request", err, api.count())
		}
	})

	t.Run("a server that never answers", func(t *testing.T) {
		release := make(chan struct{})
		api := newRecorder(t, func(_ http.ResponseWriter, _ *http.Request) { <-release })
		defer close(release)
		c, _ := retryWriteClient(t, api.srv.URL, nil, 200*time.Millisecond)
		_, err := c.Send(context.Background(), "post-api-v2-gadgets", Inputs{}, body, SendOptions{})
		if !errors.Is(err, ErrOutcomeUnknown) || api.count() != 1 || strings.Contains(err.Error(), "nothing was changed") {
			t.Errorf("err %v requests %d, want ErrOutcomeUnknown after one request", err, api.count())
		}
	})

	t.Run("a connection dropped after the request", func(t *testing.T) {
		api := newRecorder(t, func(w http.ResponseWriter, _ *http.Request) {
			conn, _, err := w.(http.Hijacker).Hijack()
			if err == nil {
				_ = conn.Close()
			}
		})
		c, _ := retryWriteClient(t, api.srv.URL, nil, 0)
		_, err := c.Send(context.Background(), "post-api-v2-gadgets", Inputs{}, body, SendOptions{})
		if !errors.Is(err, ErrOutcomeUnknown) || api.count() != 1 || strings.Contains(err.Error(), "nothing was changed") {
			t.Errorf("err %v requests %d, want ErrOutcomeUnknown after one request", err, api.count())
		}
	})

	t.Run("the caller cancels after the request was sent", func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		api := newRecorder(t, func(_ http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(io.Discard, r.Body) // the server sees a lost client only after the body
			cancel()
			<-r.Context().Done()
		})
		c, _ := retryWriteClient(t, api.srv.URL, nil, 0)
		_, err := c.Send(ctx, "post-api-v2-gadgets", Inputs{}, body, SendOptions{})
		if !errors.Is(err, ErrOutcomeUnknown) || api.count() != 1 {
			t.Errorf("err %v requests %d, want ErrOutcomeUnknown after one request", err, api.count())
		}
	})
}
