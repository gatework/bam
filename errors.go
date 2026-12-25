package bam

import (
	"errors"
	"fmt"
	"net/http"
)

// ErrUninitializedClient reports an operation on a Client not constructed by New.
var ErrUninitializedClient = errors.New("bam: client must be constructed with New")

// ErrSessionChanged reports that a session bound with Client.BindSession has
// changed. No request was sent for the rejected step.
var ErrSessionChanged = errors.New("bam: client session changed during operation")

// A transport error can include the entire query or other request data.
// Expose the cause for inspection without formatting it in routine output.
type transportError struct {
	operation string
	cause     error
}

func (e *transportError) Error() string { return "bam: " + e.operation + " failed" }
func (e *transportError) Unwrap() error { return e.cause }

// APIError is an HTTP failure. StatusCode is the actual HTTP status, rather than
// a possibly conflicting status in the response body. Use errors.As to inspect
// Code and StatusCode. Body and credentials are never included in Error().
type APIError struct {
	StatusCode int
	Code       string
	Reason     string
	Message    string
	Method     string
	Path       string
	Err        error // Optional response-body read failure; the HTTP status remains authoritative.
}

func (e *APIError) Error() string {
	// A server message can echo request secrets. It is available explicitly in
	// Message for diagnostics, but deliberately excluded from routine logging.
	return fmt.Sprintf("bam: %s %s: HTTP %d %s", e.Method, e.Path, e.StatusCode, http.StatusText(e.StatusCode))
}

func (e *APIError) Unwrap() error { return e.Err }

// ProtocolError means that a response does not satisfy the JSON contract.
// Mutating requests may already have taken effect; do not retry blindly.
type ProtocolError struct {
	Method string
	Path   string
	Detail string
	Err    error
}

func (e *ProtocolError) Error() string {
	return fmt.Sprintf("bam: %s %s: %s", e.Method, e.Path, e.Detail)
}

func (e *ProtocolError) Unwrap() error { return e.Err }

// AcceptedError reports HTTP 202 without claiming that a requested mutation has
// completed. Resource contains the complete response, typically a WorkflowRequest.
// If the receipt is unreadable, Resource is nil and the error chain also contains
// the read or protocol error. Do not retry the mutation.
type AcceptedError struct {
	Resource Document
	Location string
}

func (e *AcceptedError) Error() string {
	return "bam: request accepted but not completed (HTTP 202)"
}
