package api

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
)

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

type errorBody struct {
	Code    string            `json:"code"`
	Message string            `json:"message"`
	Fields  map[string]string `json:"fields,omitempty"`
}

// writeJSON writes v as a JSON response with the API's standard headers.
func (h *handler) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// decodeJSON decodes exactly one JSON object from the request body, rejecting
// unknown fields and bodies larger than the configured limit.
func (h *handler) decodeJSON(w http.ResponseWriter, r *http.Request, dst any) *httpError {
	r.Body = http.MaxBytesReader(w, r.Body, h.maxBody)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return decodeError(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return badRequest("request body must contain a single JSON object")
	}
	return nil
}

func decodeError(err error) *httpError {
	var maxErr *http.MaxBytesError
	if errors.As(err, &maxErr) {
		return payloadTooLarge()
	}
	if errors.Is(err, io.EOF) {
		return badRequest("request body is empty")
	}
	return badRequest("invalid JSON body")
}

// pathID parses the {id} path segment.
func pathID(r *http.Request) (int64, *httpError) {
	raw := r.PathValue("id")
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, badRequest("invalid id")
	}
	return id, nil
}

// queryInt64 parses an optional positive int64 query parameter.
func queryInt64(r *http.Request, name string) (int64, *httpError) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return 0, nil
	}
	v, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || v <= 0 {
		return 0, badRequest("invalid " + name)
	}
	return v, nil
}

// queryTime parses an optional RFC3339 query parameter and normalizes it to UTC.
func queryTime(r *http.Request, name string) (*time.Time, *httpError) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return nil, badRequest("invalid " + name + ": expected RFC3339 timestamp")
	}
	t = t.UTC()
	return &t, nil
}
