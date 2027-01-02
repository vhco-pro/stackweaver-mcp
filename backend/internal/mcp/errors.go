// Copyright (c) 2026 VH & Co BV. Licensed under the Business Source License 1.1. See LICENSE for details.

package mcp

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/michielvha/stackweaver/backend/internal/apiclient"
	sdk "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	tokenRejected    = "Stackweaver rejected the token: it is invalid, expired or revoked."
	notPermitted     = "This token is not permitted to read that resource."
	notFound         = "Not found, or not visible to this token."
	invalidArguments = "Stackweaver refused the arguments of this call; check them against the tool's description."
	answerTooLarge   = "The answer is too large to return; ask for a smaller page or fewer bytes."
	callTooSlow      = "Stackweaver did not answer this call in time, so nothing is returned; ask for less or try again later."
	genericError     = "The call failed; nothing was changed."
)

func errorMessage(err error, text bool) string {
	var api *apiclient.APIError
	var partial *apiclient.IncompleteError
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return callTooSlow
	case errors.Is(err, apiclient.ErrUnauthorized):
		return tokenRejected
	case errors.Is(err, apiclient.ErrForbidden):
		return notPermitted
	case errors.Is(err, apiclient.ErrNotFound):
		return notFound
	case errors.Is(err, apiclient.ErrRateLimited):
		if errors.As(err, &api) && api.RetryAfter > 0 {
			return fmt.Sprintf("Stackweaver is rate limiting this token; retry after %d seconds.", api.RetryAfter/time.Second)
		}
		return "Stackweaver is rate limiting this token; retry later."
	case errors.Is(err, apiclient.ErrServer):
		return "Stackweaver could not answer; nothing was changed."
	case errors.Is(err, apiclient.ErrResponseTooLarge):
		return answerTooLarge
	case errors.Is(err, apiclient.ErrNotOffered):
		return "This server's API no longer offers that read; restart the MCP server to reload its tools."
	case errors.Is(err, apiclient.ErrConfinement), errors.Is(err, apiclient.ErrRedirect), errors.Is(err, apiclient.ErrNotARead):
		return "The request was refused before it was sent."
	case errors.As(err, &api) && api.Status >= 400 && api.Status < 500:
		return invalidArguments
	case errors.As(err, &partial):
		if text {
			return "The log could not be read to its end within the request limit, so nothing is returned."
		}
		return "Stackweaver answered only part of this request, so nothing is returned; try a smaller page."
	case errors.As(err, &api), errors.Is(err, apiclient.ErrMissingInput), errors.Is(err, apiclient.ErrUnknownInput),
		errors.Is(err, apiclient.ErrIndexGap), errors.Is(err, apiclient.ErrBadPathParameter):
		return invalidArguments
	default:
		return genericError
	}
}

func refusal(message string) *sdk.CallToolResult {
	return &sdk.CallToolResult{IsError: true, Content: []sdk.Content{&sdk.TextContent{Text: message}}}
}
