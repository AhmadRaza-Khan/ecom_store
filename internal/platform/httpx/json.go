package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/otel"
)

const DefaultMaxBodyBytes = 1 << 20

// ProblemTypeBase prefixes problem `type` URIs; each code has a docs anchor.
const ProblemTypeBase = "https://ecom.com/docs/api/errors#"

// Problem is an RFC 9457 problem details body.
type Problem struct {
	Type      string            `json:"type"`
	Title     string            `json:"title"`
	Status    int               `json:"status"`
	Detail    string            `json:"detail,omitempty"`
	Code      string            `json:"code"`
	Errors    []errs.FieldError `json:"errors,omitempty"`
	RequestID string            `json:"request_id,omitempty"`
}

func WriteJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// WriteError maps err to problem+json. Internal errors are logged (with cause) and
// reported; clients only ever see a generic message and the request id.
func WriteError(w http.ResponseWriter, r *http.Request, err error) {
	e := errs.As(err)
	status := e.Kind.HTTPStatus()
	if e.Kind == errs.KindInternal || e.Kind == errs.KindUnavailable {
		Logger(r.Context()).ErrorContext(r.Context(), "request failed",
			slog.String("code", e.Code), slog.Any("error", err))
		if e.Kind == errs.KindInternal {
			otel.CaptureError(r.Context(), err)
		}
	}
	if e.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(e.RetryAfter.Seconds()))))
	}
	writeProblem(w, r, status, e.Code, e.Message, e.Fields)
}

func writeProblem(w http.ResponseWriter, r *http.Request, status int, code, detail string, fields []errs.FieldError) {
	p := Problem{
		Type:      ProblemTypeBase + code,
		Title:     http.StatusText(status),
		Status:    status,
		Detail:    detail,
		Code:      code,
		Errors:    fields,
		RequestID: RequestID(r.Context()),
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(p)
}

// DecodeJSON strictly decodes a JSON request body into dst: unknown fields,
// trailing data and bodies over maxBytes are rejected as invalid input.
func DecodeJSON(w http.ResponseWriter, r *http.Request, dst any, maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = DefaultMaxBodyBytes
	}
	if ct := r.Header.Get("Content-Type"); ct != "" && !strings.HasPrefix(ct, "application/json") {
		return errs.Invalid("unsupported_media_type", "Content-Type must be application/json.")
	}
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var syn *json.SyntaxError
		var typ *json.UnmarshalTypeError
		var tooBig *http.MaxBytesError
		switch {
		case errors.As(err, &tooBig):
			return errs.Invalid("body_too_large", fmt.Sprintf("Request body must not exceed %d bytes.", maxBytes))
		case errors.As(err, &typ):
			return errs.Invalid("invalid_json", "Request body has an invalid value.",
				errs.FieldError{Field: typ.Field, Code: "invalid_type", Message: "Expected " + typ.Type.String() + "."})
		case errors.As(err, &syn), errors.Is(err, io.ErrUnexpectedEOF):
			return errs.Invalid("invalid_json", "Request body is not valid JSON.")
		case errors.Is(err, io.EOF):
			return errs.Invalid("empty_body", "Request body must not be empty.")
		case strings.HasPrefix(err.Error(), "json: unknown field "):
			field := strings.Trim(strings.TrimPrefix(err.Error(), "json: unknown field "), `"`)
			return errs.Invalid("invalid_json", "Request body has an unknown field.",
				errs.FieldError{Field: field, Code: "unknown_field", Message: "Unknown field."})
		default:
			return errs.Invalid("invalid_json", "Request body could not be decoded.")
		}
	}
	if dec.More() {
		return errs.Invalid("invalid_json", "Request body must contain a single JSON value.")
	}
	return nil
}
