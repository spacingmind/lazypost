package api

import (
	"errors"
	"net/http"

	"github.com/spacingmind/lazypost/internal/domain"
)

// httpError is an error that already knows how it should be rendered.
type httpError struct {
	status  int
	code    string
	message string
	fields  map[string]string
}

func (e *httpError) Error() string { return e.code + ": " + e.message }

var (
	errUnauthorized = &httpError{status: http.StatusUnauthorized, code: "unauthorized", message: "authentication required"}
	errRateLimited  = &httpError{status: http.StatusTooManyRequests, code: "rate_limited", message: "too many requests"}
	errInternal     = &httpError{status: http.StatusInternalServerError, code: "internal", message: "internal server error"}
)

func badRequest(message string) *httpError {
	return &httpError{status: http.StatusBadRequest, code: "bad_request", message: message}
}

func payloadTooLarge() *httpError {
	return &httpError{status: http.StatusRequestEntityTooLarge, code: "payload_too_large", message: "request body too large"}
}

func validationFailed(fields map[string]string) *httpError {
	return &httpError{status: http.StatusUnprocessableEntity, code: "validation_failed", message: "validation failed", fields: fields}
}

// classify maps service and transport errors onto the API error model.
func classify(err error) *httpError {
	var he *httpError
	if errors.As(err, &he) {
		return he
	}
	var ve *domain.ValidationError
	if errors.As(err, &ve) {
		return validationFailed(ve.Fields)
	}
	switch {
	case errors.Is(err, domain.ErrNotFound):
		return &httpError{status: http.StatusNotFound, code: "not_found", message: "not found"}
	case errors.Is(err, domain.ErrConflict):
		return &httpError{status: http.StatusConflict, code: "conflict", message: "conflict"}
	case errors.Is(err, domain.ErrUnauthorized):
		return errUnauthorized
	default:
		return nil
	}
}

// writeError renders err. Unexpected errors are logged with their details and
// replaced by a generic message so internal information never reaches clients.
func (h *handler) writeError(w http.ResponseWriter, r *http.Request, err error) {
	he := classify(err)
	if he == nil {
		h.logger.Error("api error", "method", r.Method, "path", r.URL.Path, "error", err)
		he = errInternal
	} else if he.status >= http.StatusInternalServerError {
		h.logger.Error("api error", "method", r.Method, "path", r.URL.Path, "error", err)
	}
	h.writeJSON(w, he.status, errorEnvelope{Error: errorBody{
		Code:    he.code,
		Message: he.message,
		Fields:  he.fields,
	}})
}
