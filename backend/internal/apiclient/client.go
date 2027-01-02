// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/michielvha/stackweaver/backend/internal/apiclient/catalogue"
)

// CataloguePath is where the API serves its client catalogue.
const CataloguePath = "/openapi/catalogue.json"

// Defaults.
const (
	// DefaultMaxRequests bounds the requests one paginated call may send, retries included.
	DefaultMaxRequests = 1000
	// DefaultRetries is how often a read is retried after a 429, 502, 503, 504 or connection error.
	DefaultRetries = 2
	// MaxRetryAfter caps how long a Retry-After header can make a retry wait.
	MaxRetryAfter = 10 * time.Second
	// DefaultTimeout bounds one request.
	DefaultTimeout = 30 * time.Second
)

// Config configures a Client.
type Config struct {
	// Origin is the API's scheme, host and port: https://, or http:// to a loopback host.
	Origin string
	// Token is a Stackweaver API token. It is sent only to Origin, and only as the last step of
	// building a request.
	Token string
	// CAFile is an optional PEM bundle for a private certificate authority.
	CAFile string
	// CacheDir holds the cached catalogue of each origin. Empty means the user cache directory.
	CacheDir string
	// MaxRequests bounds one paginated call; zero means DefaultMaxRequests.
	MaxRequests int
	// Retries is how often a read is retried; nil means DefaultRetries, and zero turns retries off.
	Retries *int
	// Timeout bounds every request, the catalogue load included; zero means DefaultTimeout.
	Timeout time.Duration
	// TokenFunc, when set, supplies the token before each request in place of Token, so a
	// short-lived token can be renewed during a long call sequence (#951).
	TokenFunc func(context.Context) (string, error)
	// AllowWrites lets Send send writes. A client that only reads, such as the MCP adapter, never
	// sets it (#951).
	AllowWrites bool
	// Sleep replaces the wait between retries and polls, for tests and callers with their own
	// clock. Nil means a timer that ends with the context.
	Sleep func(context.Context, time.Duration) error
	// Transport replaces the default transport, for tests and proxies. New refuses an
	// *http.Transport that turns TLS verification off, but it cannot see inside a RoundTripper
	// that wraps one, and the token travels through whatever transport is given. A custom
	// transport must therefore come from the program, never from user input: the CLI and MCP
	// adapters offer no transport option, and use CAFile for a private certificate authority.
	Transport http.RoundTripper
}

// Client executes catalogue operations against one API origin.
type Client struct {
	origin      *url.URL
	token       string
	tokenFunc   func(context.Context) (string, error)
	allowWrites bool
	http        *http.Client
	cacheDir    string
	maxRequests int
	retries     int
	sleep       func(context.Context, time.Duration) error
	// chunk is how many bytes one offset request asks for; zero means defaultChunk.
	chunk int
	// mutateURL is a test seam between building a URL and the final check before sending.
	mutateURL func(*url.URL)

	cat catalogue.Catalogue
}

// New validates the configuration and returns a Client. It sends nothing.
func New(cfg Config) (*Client, error) {
	origin, err := ParseOrigin(cfg.Origin)
	if err != nil {
		return nil, err
	}
	transport := cfg.Transport
	if t, ok := transport.(*http.Transport); ok && t.TLSClientConfig != nil && t.TLSClientConfig.InsecureSkipVerify {
		return nil, errors.New("the transport turns TLS verification off; the token is sent only over verified TLS")
	}
	if transport == nil {
		base, ok := http.DefaultTransport.(*http.Transport)
		if !ok {
			return nil, errors.New("the default transport is not an *http.Transport")
		}
		t := base.Clone()
		t.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
		if cfg.CAFile != "" {
			pem, err := os.ReadFile(cfg.CAFile)
			if err != nil {
				return nil, fmt.Errorf("reading the CA bundle: %w", err)
			}
			pool, err := x509.SystemCertPool()
			if err != nil {
				pool = x509.NewCertPool()
			}
			if !pool.AppendCertsFromPEM(pem) {
				return nil, fmt.Errorf("the CA bundle %s holds no certificate", cfg.CAFile)
			}
			t.TLSClientConfig.RootCAs = pool
		}
		transport = t
	}
	cacheDir := cfg.CacheDir
	if cacheDir == "" {
		base, err := os.UserCacheDir()
		if err != nil {
			return nil, fmt.Errorf("locating the user cache directory: %w", err)
		}
		cacheDir = filepath.Join(base, "stackweaver", "catalogue")
	}
	maxRequests := cfg.MaxRequests
	if maxRequests <= 0 {
		maxRequests = DefaultMaxRequests
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	retries := DefaultRetries
	if cfg.Retries != nil {
		retries = max(*cfg.Retries, 0)
	}
	sleep := sleepContext
	if cfg.Sleep != nil {
		sleep = cfg.Sleep
	}
	return &Client{
		origin:      origin,
		token:       cfg.Token,
		tokenFunc:   cfg.TokenFunc,
		allowWrites: cfg.AllowWrites,
		http: &http.Client{
			Transport: transport,
			Timeout:   timeout,
			// A redirect is an error: following one could carry the request, and with it a
			// token-bearing retry, to another origin.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		cacheDir:    cacheDir,
		maxRequests: maxRequests,
		retries:     retries,
		sleep:       sleep,
	}, nil
}

// Catalogue returns the loaded catalogue.
func (c *Client) Catalogue() catalogue.Catalogue { return c.cat }

// ParseOrigin validates and returns a Stackweaver API origin.
func ParseOrigin(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("the API address %q is not a URL with a host", raw)
	}
	if u.Path != "" || u.RawQuery != "" || u.Fragment != "" || u.User != nil {
		return nil, fmt.Errorf("the API address %q must be a scheme, host and port only", raw)
	}
	switch u.Scheme {
	case "https":
	case "http":
		if !isLoopback(u.Hostname()) {
			return nil, fmt.Errorf("the API address %q uses http; only https is allowed off this machine", raw)
		}
	default:
		return nil, fmt.Errorf("the API address %q must use https", raw)
	}
	return u, nil
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
