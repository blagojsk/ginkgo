// Package apperr is the error type the HTTP API, the MCP tools, the admin UI
// and the CLI all report: a stable code that clients switch on, a short human
// message, and optional machine-readable details.
package apperr

import "errors"

// Code is the stable, documented part of an error.
type Code string

const (
	Invalid          Code = "invalid"
	Unauthorized     Code = "unauthorized"
	Forbidden        Code = "forbidden"
	NotFound         Code = "not_found"
	MethodNotAllowed Code = "method_not_allowed"
	Conflict         Code = "conflict"
	TooLarge         Code = "too_large"
	Internal         Code = "internal"
)

// Details carries machine-readable context, e.g. {"field": "content", "reason": "too_long"}.
type Details map[string]any

type Error struct {
	Code    Code    `json:"code"`
	Message string  `json:"message,omitempty"`
	Details Details `json:"details,omitempty"`
}

func New(code Code, msg string, details Details) *Error {
	return &Error{Code: code, Message: msg, Details: details}
}

func (e *Error) Error() string { return e.Message }

// Is makes errors.Is(err, apperr.ErrNotFound) match any error with that code.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}

// Sentinels for errors.Is; they carry only a code.
var (
	ErrInvalid      = &Error{Code: Invalid}
	ErrUnauthorized = &Error{Code: Unauthorized}
	ErrForbidden    = &Error{Code: Forbidden}
	ErrNotFound     = &Error{Code: NotFound}
	ErrConflict     = &Error{Code: Conflict}
)

// From returns err's coded error, or a bare internal error that hides
// whatever went wrong.
func From(err error) *Error {
	if e, ok := errors.AsType[*Error](err); ok {
		return e
	}
	return &Error{Code: Internal, Message: "internal error"}
}
