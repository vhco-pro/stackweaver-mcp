// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"

	"github.com/michielvha/stackweaver/backend/internal/apiclient/catalogue"
)

// maxCatalogueBytes bounds the catalogue download.
const maxCatalogueBytes = 16 << 20

// ErrNoCatalogue reports an API that serves no client catalogue.
var ErrNoCatalogue = errors.New("the API serves no catalogue")

// LoadInfo says where the loaded catalogue came from.
type LoadInfo struct {
	// Revalidated is true when the API answered 304 and the cached copy was used.
	Revalidated bool
	// Stale is true when the API could not be reached and the last cached copy was used. Such a
	// catalogue can be listed, but every call still needs the API.
	Stale bool
	// CacheError is why the downloaded catalogue could not be cached. The catalogue is in use all
	// the same; only a later start without the API misses it.
	CacheError error
}

// Load fetches the catalogue the API serves and caches it for this origin. The next Load sends
// If-None-Match with the cached fingerprint. When the API cannot be reached, the cached copy is
// returned flagged Stale. A missing catalogue, an unsupported format or a fingerprint that does
// not match is an error, and never replaces the cached copy. A cache that cannot be written is
// reported in LoadInfo and is no error.
func (c *Client) Load(ctx context.Context) (LoadInfo, error) {
	path := cachePath(c.cacheDir, c.origin.String())
	cached, haveCache := readCached(path)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.origin.String()+CataloguePath, nil)
	if err != nil {
		return LoadInfo{}, fmt.Errorf("building the catalogue request: %w", err)
	}
	req.Header.Set("Accept", "application/json")
	if haveCache {
		req.Header.Set("If-None-Match", `"`+cached.Fingerprint+`"`)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		if haveCache {
			c.cat = cached
			return LoadInfo{Stale: true}, nil
		}
		return LoadInfo{}, fmt.Errorf("fetching the catalogue from %s: %w", c.origin, err)
	}
	defer func() { _ = resp.Body.Close() }()

	switch {
	case resp.StatusCode == http.StatusNotModified && haveCache:
		c.cat = cached
		return LoadInfo{Revalidated: true}, nil
	case resp.StatusCode == http.StatusNotFound:
		return LoadInfo{}, fmt.Errorf("%w at %s%s; it needs a Stackweaver release that publishes one", ErrNoCatalogue, c.origin, CataloguePath)
	case resp.StatusCode >= 500 && haveCache:
		c.cat = cached
		return LoadInfo{Stale: true}, nil
	case resp.StatusCode != http.StatusOK:
		return LoadInfo{}, fmt.Errorf("fetching the catalogue from %s: HTTP %d", c.origin, resp.StatusCode)
	}

	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogueBytes+1))
	if err != nil {
		return LoadInfo{}, fmt.Errorf("reading the catalogue from %s: %w", c.origin, err)
	}
	if len(raw) > maxCatalogueBytes {
		return LoadInfo{}, fmt.Errorf("the catalogue from %s is larger than %d bytes", c.origin, maxCatalogueBytes)
	}
	cat, err := catalogue.Decode(raw)
	if err != nil {
		return LoadInfo{}, fmt.Errorf("the catalogue from %s: %w", c.origin, err)
	}
	c.cat = cat
	return LoadInfo{CacheError: writeAtomic(path, raw)}, nil
}

// cachePath names the cache file of one origin. The origin is hashed, so a catalogue cached for
// one API is never read for another.
func cachePath(dir, origin string) string {
	sum := sha256.Sum256([]byte(origin))
	return filepath.Join(dir, hex.EncodeToString(sum[:16])+".json")
}

func readCached(path string) (catalogue.Catalogue, bool) {
	raw, err := os.ReadFile(path) //nolint:gosec // the path is derived from the cache directory and a hash
	if err != nil {
		return catalogue.Catalogue{}, false
	}
	cat, err := catalogue.Decode(raw)
	if err != nil {
		return catalogue.Catalogue{}, false
	}
	return cat, true
}

// writeAtomic writes through a temporary file and a rename, so a concurrent reader sees the old
// file or the new one and never half of either.
func writeAtomic(path string, raw []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("creating the catalogue cache: %w", err)
	}
	tmp, err := os.CreateTemp(dir, ".catalogue-*")
	if err != nil {
		return fmt.Errorf("caching the catalogue: %w", err)
	}
	name := tmp.Name()
	_, werr := tmp.Write(raw)
	cerr := tmp.Close()
	if werr != nil || cerr != nil {
		_ = os.Remove(name)
		return fmt.Errorf("caching the catalogue: %w", errors.Join(werr, cerr))
	}
	if err := os.Rename(name, path); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("caching the catalogue: %w", err)
	}
	return nil
}
