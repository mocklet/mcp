package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strings"

	"github.com/mark3labs/mcp-go/mcp"
	"mocklet-mcp/client"
)

// formatError turns a non-success Mocklet API response into a tool error the
// user can act on: the API's own message, its error code and a hint for the
// common statuses. The raw response body is used only when it is not the
// API's {code, message} error object.
func formatError(status int, body []byte) *mcp.CallToolResult {
	return mcp.NewToolResultError(describeAPIError(status, body))
}

func describeAPIError(status int, body []byte) string {
	var apiErr client.ErrorResponse
	parsed := json.Unmarshal(body, &apiErr) == nil && (apiErr.Code != "" || apiErr.Message != "")

	var b strings.Builder
	statusText := http.StatusText(status)
	if statusText == "" {
		statusText = "Unexpected status"
	}
	fmt.Fprintf(&b, "Mocklet API error %d (%s)", status, statusText)
	if parsed && apiErr.Code != "" {
		fmt.Fprintf(&b, ", code %s", apiErr.Code)
	}
	b.WriteString(": ")
	switch {
	case parsed && apiErr.Message != "":
		b.WriteString(strings.TrimSpace(apiErr.Message))
	case len(strings.TrimSpace(string(body))) > 0:
		b.WriteString(truncate(strings.TrimSpace(string(body)), 500))
	default:
		b.WriteString(statusText)
	}
	if parsed && apiErr.Details != nil {
		for _, d := range *apiErr.Details {
			path, issue := deref(d.Path), deref(d.Issue)
			if path == "" && issue == "" {
				continue
			}
			fmt.Fprintf(&b, "\n- %s: %s", path, issue)
		}
	}
	if hint := errorHint(status, apiErr.Code); hint != "" {
		b.WriteString("\n")
		b.WriteString(hint)
	}
	return b.String()
}

func errorHint(status int, code string) string {
	if code == "insufficient_scope" {
		return "This connection is read-only (scope mocklet:read). Reconnect and grant write access to change mocks, templates, contracts or defects."
	}
	if code == "defect_password_required" {
		return "The defect opens with a password, which tools do not take. Ask the user to open it in the web app, to be invited to it, or to run `mocklet defect run`."
	}
	if code == "defect_revision_changed" {
		return "Somebody changed the defect meanwhile. Call the tool again."
	}
	if code == "open_patch_exists" {
		return "Read the open proposal first (mocklet_get_contract with open_patch.id as patch_id) and make the change in its document. If somebody else made the proposal, ask the user before replacing it."
	}
	switch status {
	case http.StatusBadRequest, http.StatusUnprocessableEntity:
		return "Check the arguments listed above."
	case http.StatusUnauthorized:
		return "The Mocklet credentials are missing, expired or revoked. Issue a new service token or sign in again."
	case http.StatusForbidden:
		return "Your role does not allow this action in this workspace, or the object belongs to another account."
	case http.StatusNotFound:
		return "Check the ID. The object may have expired, been deleted, or belong to a workspace you cannot access."
	case http.StatusConflict:
		return "The object is not in a state that allows this action."
	case http.StatusRequestEntityTooLarge:
		return "The HAR file or document is too large. Remove unneeded entries or large response bodies and try again."
	case http.StatusTooManyRequests:
		return "Too many requests. Wait a few seconds and try again."
	}
	if status >= 500 {
		return "Mocklet could not complete the request. Try again later; if it persists, see https://docs.mocklet.io/help/troubleshooting."
	}
	return ""
}

// hideTransportErrors replaces transport error details with a generic message.
// The remote (HTTP) server sets it: its errors would reveal internal addresses.
var hideTransportErrors bool

// requestError describes a failed API call without leaking internal URLs.
// Only transport failures (the API could not be reached, or the connection
// broke) are reported as such; a response that arrived but could not be
// decoded gets its own message, so it is not mistaken for an outage.
func requestError(err error) *mcp.CallToolResult {
	if errors.Is(err, context.DeadlineExceeded) {
		return mcp.NewToolResultError("The Mocklet API did not answer in time. Try again; large HAR files take longer to process.")
	}
	if errors.Is(err, context.Canceled) {
		return mcp.NewToolResultError("The request was cancelled.")
	}
	if !isTransportError(err) {
		slog.Warn("mocklet api response could not be read", "error", err)
		if hideTransportErrors {
			return mcp.NewToolResultError(unreadableResponseMessage)
		}
		return mcp.NewToolResultError(fmt.Sprintf("%s Details: %v", unreadableResponseMessage, err))
	}
	var urlErr *url.Error
	if errors.As(err, &urlErr) {
		err = urlErr.Err
	}
	if hideTransportErrors {
		// Transport errors name internal addresses (dial tcp 10.x.x.x:8080 ...);
		// remote clients get a generic message, the details go to the log.
		slog.Warn("mocklet api request failed", "error", err)
		return mcp.NewToolResultError("The Mocklet API is unreachable right now. Try again later.")
	}
	return mcp.NewToolResultError(fmt.Sprintf("Could not reach the Mocklet API: %v", err))
}

// unreadableResponseMessage is the tool error for an API response that
// arrived but could not be decoded.
const unreadableResponseMessage = "The Mocklet API returned a response the MCP server could not read. Try again later; if it persists, see https://docs.mocklet.io/help/troubleshooting."

// isTransportError reports errors from sending the request or receiving the
// response, as opposed to decoding a response that arrived.
func isTransportError(err error) bool {
	var urlErr *url.Error
	var netErr net.Error
	return errors.As(err, &urlErr) || errors.As(err, &netErr) ||
		errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF)
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
