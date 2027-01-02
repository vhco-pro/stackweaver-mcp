// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package apiclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"

	"github.com/michielvha/stackweaver/backend/internal/apiclient/catalogue"
)

// defaultChunk is how many bytes one offset request asks for.
const defaultChunk = 1 << 20

// IncompleteError ends a paginated call that could not read to the end: a page failed, a page did
// not advance, or the request limit was reached. The pages read before it are not returned, so a
// partial result is never mistaken for the whole.
type IncompleteError struct {
	Key   string
	Pages int
	Err   error
}

func (e *IncompleteError) Error() string {
	return fmt.Sprintf("%s: incomplete after %d pages: %v", e.Key, e.Pages, e.Err)
}

func (e *IncompleteError) Unwrap() error { return e.Err }

type pagination struct {
	Meta struct {
		Pagination struct {
			CurrentPage int  `json:"current-page"`
			NextPage    *int `json:"next-page"`
			TotalPages  *int `json:"total-pages"`
		} `json:"pagination"`
	} `json:"meta"`
}

func (p pagination) totalPages() int {
	if total := p.Meta.Pagination.TotalPages; total != nil {
		return max(*total, 1)
	}
	return 1
}

// Pages reads every page of a page-paginated operation, following meta.pagination.next-page
// with the caller's inputs kept, and returns each page's body in order.
func (c *Client) Pages(ctx context.Context, key string, in Inputs) ([][]byte, error) {
	op, u, err := c.prepareMode(key, in, catalogue.PagePagination)
	if err != nil {
		return nil, err
	}
	page := 1
	if v, ok := in["page[number]"]; ok {
		if page, err = strconv.Atoi(v); err != nil || page < 1 {
			return nil, fmt.Errorf("%s: page[number] %q: %w", key, v, ErrUnknownInput)
		}
	}
	budget := c.maxRequests
	var pages [][]byte
	for {
		body, meta, err := c.page(ctx, op, u, page, &budget)
		if err != nil {
			return nil, &IncompleteError{Key: key, Pages: len(pages), Err: err}
		}
		pages = append(pages, body)
		next := meta.Meta.Pagination.NextPage
		if next == nil {
			return pages, nil
		}
		if *next <= page {
			return nil, &IncompleteError{Key: key, Pages: len(pages), Err: fmt.Errorf("next-page %d does not advance past page %d", *next, page)}
		}
		page = *next
	}
}

// LastPages reads the last n pages of a page-paginated operation, last page first. It reads
// total-pages from page 1, and starts again from the new end when the last page answers that the
// list has grown since.
func (c *Client) LastPages(ctx context.Context, key string, in Inputs, n int) ([][]byte, error) {
	op, u, err := c.prepareMode(key, in, catalogue.PagePagination)
	if err != nil {
		return nil, err
	}
	budget := c.maxRequests
	first, meta, err := c.page(ctx, op, u, 1, &budget)
	if err != nil {
		return nil, &IncompleteError{Key: key, Err: err}
	}
	total := meta.totalPages()
	var pages [][]byte
	for p := total; p >= 1 && len(pages) < n; p-- {
		if p == 1 {
			pages = append(pages, first)
			break
		}
		body, meta, err := c.page(ctx, op, u, p, &budget)
		if err != nil {
			return nil, &IncompleteError{Key: key, Pages: len(pages), Err: err}
		}
		if grown := meta.totalPages(); p == total && grown > total {
			total, p = grown, grown+1
			continue
		}
		pages = append(pages, body)
	}
	return pages, nil
}

func (c *Client) page(ctx context.Context, op catalogue.Operation, base *url.URL, page int, budget *int) ([]byte, pagination, error) {
	u := withQuery(base, "page[number]", strconv.Itoa(page))
	resp, err := c.send(ctx, op, u, budget)
	if err != nil {
		return nil, pagination{}, err
	}
	var meta pagination
	if err := json.Unmarshal(resp.Body, &meta); err != nil {
		return nil, pagination{}, fmt.Errorf("reading page %d: %w", page, err)
	}
	return resp.Body, meta, nil
}

// Cursor reads a cursor-paginated operation (job events) from the start: it repeats with `after`
// set to the highest event counter seen until a page is empty, and returns each non-empty page.
func (c *Client) Cursor(ctx context.Context, key string, in Inputs) ([][]byte, error) {
	op, u, err := c.prepareMode(key, in, catalogue.CursorPagination)
	if err != nil {
		return nil, err
	}
	budget := c.maxRequests
	after := -1
	if v, ok := in["after"]; ok {
		if after, err = strconv.Atoi(v); err != nil || after < 0 {
			return nil, fmt.Errorf("%s: after %q: %w", key, v, ErrUnknownInput)
		}
	}
	var pages [][]byte
	for {
		req := u
		if after >= 0 {
			req = withQuery(u, "after", strconv.Itoa(after))
		}
		resp, err := c.send(ctx, op, req, &budget)
		if err != nil {
			return nil, &IncompleteError{Key: key, Pages: len(pages), Err: err}
		}
		var doc struct {
			Data []struct {
				Attributes struct {
					Counter int `json:"counter"`
				} `json:"attributes"`
			} `json:"data"`
		}
		if err := json.Unmarshal(resp.Body, &doc); err != nil {
			return nil, &IncompleteError{Key: key, Pages: len(pages), Err: err}
		}
		if len(doc.Data) == 0 {
			return pages, nil
		}
		highest := after
		for _, e := range doc.Data {
			highest = max(highest, e.Attributes.Counter)
		}
		if highest <= after {
			return nil, &IncompleteError{Key: key, Pages: len(pages), Err: fmt.Errorf("the cursor did not advance past %d", after)}
		}
		pages = append(pages, resp.Body)
		after = highest
	}
}

// TextResult is a text read: the whole text, or its last bytes.
type TextResult struct {
	Text []byte
	// Truncated is true when the text is longer than the tail asked for.
	Truncated bool
	// Start is the byte offset in the whole text where Text starts.
	Start int64
}

// Text reads an offset-paginated text operation (run logs) from offset 0 until an empty answer.
// With tail > 0 it keeps only the last tail bytes.
func (c *Client) Text(ctx context.Context, key string, in Inputs, tail int64) (TextResult, error) {
	var buf []byte
	size, err := c.ReadTextChunks(ctx, key, in, func(body []byte) bool {
		buf = append(buf, body...)
		if tail > 0 && int64(len(buf)) > tail {
			buf = slices.Clone(buf[int64(len(buf))-tail:])
		}
		return true
	})
	if err != nil {
		return TextResult{}, err
	}
	return TextResult{Text: buf, Truncated: size > int64(len(buf)), Start: size - int64(len(buf))}, nil
}

// ReadTextChunks visits a log's chunks in offset order until the log ends or visit returns false,
// and returns how many raw bytes it read.
// If the read fails, callers must discard any results accumulated by visit.
func (c *Client) ReadTextChunks(ctx context.Context, key string, in Inputs, visit func([]byte) bool) (int64, error) {
	op, u, err := c.prepareMode(key, in, catalogue.OffsetPagination)
	if err != nil {
		return 0, err
	}
	chunk := c.chunk
	if chunk <= 0 {
		chunk = defaultChunk
	}
	budget := c.maxRequests
	var offset int64
	for {
		req := withQuery(withQuery(u, "offset", strconv.FormatInt(offset, 10)), "limit", strconv.Itoa(chunk))
		resp, err := c.send(ctx, op, req, &budget)
		if err != nil {
			return 0, &IncompleteError{Key: key, Err: err}
		}
		if len(resp.Body) == 0 {
			return offset, nil
		}
		if len(resp.Body) > chunk {
			return 0, &IncompleteError{Key: key, Err: fmt.Errorf("a chunk of %d bytes where %d were asked for: %w", len(resp.Body), chunk, ErrResponseTooLarge)}
		}
		offset += int64(len(resp.Body))
		if !visit(resp.Body) {
			return offset, nil
		}
	}
}

func (c *Client) prepareMode(key string, in Inputs, mode string) (catalogue.Operation, *url.URL, error) {
	op, u, err := c.prepare(key, in)
	if err != nil {
		return op, nil, err
	}
	if !slices.Contains(op.Pagination, mode) {
		return op, nil, fmt.Errorf("%s: the operation has no %s pagination", key, mode)
	}
	return op, u, nil
}

func withQuery(u *url.URL, name, value string) *url.URL {
	out := *u
	q := out.Query()
	q.Set(name, value)
	out.RawQuery = q.Encode()
	return &out
}
