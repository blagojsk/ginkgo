package api

import (
	"encoding/json"
	"errors"
	"net/http"

	"github.com/blagojsk/ginkgo/internal/apperr"
)

// statusOf is the one place an error code becomes an HTTP status.
var statusOf = map[apperr.Code]int{
	apperr.Invalid:          http.StatusBadRequest,
	apperr.Unauthorized:     http.StatusUnauthorized,
	apperr.Forbidden:        http.StatusForbidden,
	apperr.NotFound:         http.StatusNotFound,
	apperr.MethodNotAllowed: http.StatusMethodNotAllowed,
	apperr.Conflict:         http.StatusConflict,
	apperr.TooLarge:         http.StatusRequestEntityTooLarge,
	apperr.Internal:         http.StatusInternalServerError,
}

// reportable returns the error a client may see, logging what it hides.
func (s *Server) reportable(err error) *apperr.Error {
	e := apperr.From(err)
	if e.Code == apperr.Internal {
		s.Log.Error("request failed", "err", err)
	}
	return e
}

// errorBody is the error contract shared by HTTP and MCP:
// {"error": {"code": "not_found", "message": "...", "details": {...}}}.
// Clients switch on code and details; message is a hint for people.
type errorBody struct {
	Error *apperr.Error `json:"error"`
}

func (s *Server) writeError(w http.ResponseWriter, err error) {
	e := s.reportable(err)
	writeJSON(w, statusFor(e.Code), errorBody{e})
}

func statusFor(c apperr.Code) int {
	if status, ok := statusOf[c]; ok {
		return status
	}
	return http.StatusInternalServerError
}

// respond writes v with status, or the error.
func (s *Server) respond(w http.ResponseWriter, status int, v any, err error) {
	if err != nil {
		s.writeError(w, err)
		return
	}
	writeJSON(w, status, v)
}

func decode(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	err := dec.Decode(v)
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return apperr.New(apperr.TooLarge, "request body too large", nil)
	}
	if err != nil {
		return apperr.New(apperr.Invalid, "invalid JSON: "+err.Error(), apperr.Details{"reason": "malformed_json"})
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v) //nolint:errcheck // the client went away
}
