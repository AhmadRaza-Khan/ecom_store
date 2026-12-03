package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"unicode"

	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Mutations run the REST routes in-process (same validation, audit rows,
// events and webhooks). Validation failures become userErrors; missing
// access, throttling and server errors are GraphQL errors.

type restError struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Errors []struct {
		Field   string `json:"field"`
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"errors"`
}

// call runs a REST route; userErrs is set when the input was refused.
func (r *Resolver) call(ctx context.Context, method, path, inputName string, body any) (json.RawMessage, []*UserError, error) {
	status, resp, err := r.REST(ctx, method, path, body)
	if err != nil {
		return nil, nil, err
	}
	if status < 300 {
		return resp, nil, nil
	}
	var e restError
	_ = json.Unmarshal(resp, &e)
	msg := firstOf(e.Detail, http.StatusText(status))
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, nil, errs.Forbidden(firstOf(e.Code, "access_denied"), msg)
	case http.StatusTooManyRequests:
		return nil, nil, errs.RateLimited("throttled", msg, 0)
	case http.StatusBadRequest, http.StatusNotFound, http.StatusConflict, http.StatusUnprocessableEntity, http.StatusPreconditionFailed:
		var out []*UserError
		for _, fe := range e.Errors {
			code := strings.ToUpper(fe.Code)
			out = append(out, &UserError{Field: fieldPath(inputName, fe.Field), Code: &code, Message: firstOf(fe.Message, msg)})
		}
		if len(out) == 0 {
			code := strings.ToUpper(firstOf(e.Code, "invalid"))
			out = append(out, &UserError{Code: &code, Message: msg})
		}
		return nil, out, nil
	}
	return nil, nil, errs.Internal(nil)
}

// fieldPath turns a REST field ("variants[0].compare_at_price") into a
// GraphQL path (["input", "variants", "0", "compareAtPrice"]).
func fieldPath(input, field string) []string {
	if field == "" {
		return nil
	}
	path := []string{}
	if input != "" {
		path = append(path, input)
	}
	for _, part := range strings.FieldsFunc(field, func(r rune) bool { return r == '.' || r == '[' || r == ']' }) {
		path = append(path, camel(part))
	}
	return path
}

func camel(s string) string {
	parts := strings.Split(s, "_")
	for i := 1; i < len(parts); i++ {
		if parts[i] != "" {
			rs := []rune(parts[i])
			rs[0] = unicode.ToUpper(rs[0])
			parts[i] = string(rs)
		}
	}
	return strings.Join(parts, "")
}

// idOf reads the "id" of a REST response.
func idOf(resp json.RawMessage) string {
	var v struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(resp, &v)
	return v.ID
}

func userErr(field []string, code, msg string) []*UserError {
	return []*UserError{{Field: field, Code: &code, Message: msg}}
}
