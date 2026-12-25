package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"mangest/internal/sandbox"
)

// apiError is an error a caller can act on. It is sent as the contract's
// error body: {"error": {"code", "message", "details"}}.
type apiError struct {
	status  int
	code    string
	message string
	details map[string]any
}

func (e *apiError) Error() string { return e.code + ": " + e.message }

var (
	errNotFound = &apiError{
		status:  http.StatusNotFound,
		code:    "not_found",
		message: "There is no such API call. Check the path against the API documentation.",
	}
	errMethodNotAllowed = &apiError{
		status:  http.StatusMethodNotAllowed,
		code:    "method_not_allowed",
		message: "This API call does not take that method. The Allow header lists the ones it takes.",
	}
	errInternal = &apiError{
		status:  http.StatusInternalServerError,
		code:    "internal_error",
		message: "Something went wrong inside mangest. Try again, and check mangest's log if it keeps happening.",
	}
	errStoppedRequest = &apiError{
		status:  http.StatusInternalServerError,
		code:    "internal_error",
		message: "mangest is stopping, so it did not finish this request. Try again once mangest has started again.",
	}
)

func invalidJSON(message string) *apiError {
	return &apiError{status: http.StatusBadRequest, code: "invalid_json", message: message}
}

// validationError names the field that is missing or invalid in
// details.field.
func validationError(field, message string) *apiError {
	return &apiError{
		status:  http.StatusUnprocessableEntity,
		code:    "validation_error",
		message: message,
		details: map[string]any{"field": field},
	}
}

// writeError translates known refusals and logs unexpected errors without
// sending their details to the caller.
func (s *Server) writeError(w http.ResponseWriter, r *http.Request, err error) {
	var ae *apiError
	switch {
	case errors.As(err, &ae):
	case errors.Is(err, sandbox.ErrReadIsolation):
		ae = &apiError{status: http.StatusInternalServerError, code: "internal_error",
			message: "mangest cannot read this repository's inventory in a sandbox. Ask an admin to check the runner."}
	case errors.Is(context.Cause(r.Context()), errStopping):
		// The stop cut the work short. That is not a fault to log.
		ae = errStoppedRequest
	case errors.Is(err, context.Canceled) && r.Context().Err() != nil:
		// The caller hung up, so there is nobody to answer.
		return
	default:
		s.log.Error("request failed", "method", r.Method, "path", r.URL.Path, "error", err)
		ae = errInternal
	}
	writeError(w, ae)
}

type errorBody struct {
	Error errorFields `json:"error"`
}

type errorFields struct {
	Code    string         `json:"code"`
	Message string         `json:"message"`
	Details map[string]any `json:"details"`
}

func writeError(w http.ResponseWriter, e *apiError) {
	details := e.details
	if details == nil {
		details = map[string]any{}
	}
	writeJSON(w, e.status, errorBody{Error: errorFields{Code: e.code, Message: e.message, Details: details}})
}

// writeJSON sends v with the given status. A write error means the caller
// has gone, and there is nobody left to tell.
func writeJSON(w http.ResponseWriter, status int, v any) {
	h := w.Header()
	h.Set("Content-Type", "application/json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// maxBodyBytes bounds a request body. The largest bodies in the contract
// are run arguments, which are small.
const maxBodyBytes = 1 << 20

// readBody reads the whole request body, refusing one over maxBodyBytes
// before looking at what it holds, so a large body is body_too_large
// whether or not it is valid JSON.
func readBody(w http.ResponseWriter, r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, &apiError{
				status:  http.StatusRequestEntityTooLarge,
				code:    "body_too_large",
				message: "The request body is larger than 1 MiB. Send a smaller one.",
			}
		}
		return nil, fmt.Errorf("read request body: %w", err)
	}
	return body, nil
}

// takeBody reads the whole request body before the call's handler runs,
// and leaves it in memory for the handler. A body over maxBodyBytes is
// then body_too_large for every call, one that reads no body included,
// before the call has changed anything.
func takeBody(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(w, r)
	if err != nil {
		return err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	return nil
}

// decodeJSON reads the request body into dst, which must be a pointer to a
// struct. It refuses bodies that are not one JSON object, and fields dst
// does not have.
func decodeJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	body, err := readBody(w, r)
	if err != nil {
		return err
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return decodeError(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return invalidJSON("The request body has more after the JSON object. Send exactly one JSON object.")
	}
	return nil
}

// noBody reads the body of a call that takes none. No body and {} are
// accepted; anything else, invalid JSON included, is a validation_error
// (docs/api-slice-2.md, "Small corrections to slice 1").
func noBody(w http.ResponseWriter, r *http.Request) error {
	body, err := readBody(w, r)
	if err != nil {
		return err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return validationError("", "This call takes no body. Send none, or {}.")
	}
	if len(fields) > 0 {
		field := slices.Min(slices.Collect(maps.Keys(fields)))
		return validationError(field, fmt.Sprintf("%s is not a field this call takes. This call takes no body: send none, or {}.", field))
	}
	return nil
}

func decodeError(err error) error {
	var (
		syntax *json.SyntaxError
		typ    *json.UnmarshalTypeError
	)
	switch {
	case errors.Is(err, io.EOF):
		return invalidJSON("The request body is empty. Send a JSON object.")
	case errors.As(err, &syntax), errors.Is(err, io.ErrUnexpectedEOF):
		return invalidJSON("The request body is not valid JSON. Check it for a typing mistake.")
	case errors.As(err, &typ):
		if typ.Field == "" {
			return invalidJSON("The request body must be a JSON object.")
		}
		field, inList := fieldName(typ.Field)
		if inList {
			return validationError(field, fmt.Sprintf("Each entry in %s must be %s.", field, kindName(typ.Type)))
		}
		return validationError(field, fmt.Sprintf("%s must be %s.", field, kindName(typ.Type)))
	}
	// encoding/json reports an unknown field only as text.
	if name, ok := strings.CutPrefix(err.Error(), `json: unknown field "`); ok {
		field := strings.TrimSuffix(name, `"`)
		return validationError(field, fmt.Sprintf("%s is not a field this call takes. Remove it and send the request again.", field))
	}
	return fmt.Errorf("decode request body: %w", err)
}

// fieldName turns encoding/json's path ("tags.0", "inner.flag") into the
// name the caller sent, without list positions. inList reports that a
// position was dropped.
func fieldName(path string) (name string, inList bool) {
	parts := strings.Split(path, ".")
	kept := parts[:0]
	for _, p := range parts {
		if strings.Trim(p, "0123456789") == "" {
			inList = true
			continue
		}
		kept = append(kept, p)
	}
	return strings.Join(kept, "."), inList
}

func kindName(t reflect.Type) string {
	if t == nil {
		return "a different type"
	}
	switch t.Kind() {
	case reflect.String:
		return "text"
	case reflect.Bool:
		return "true or false"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "a whole number"
	case reflect.Float32, reflect.Float64:
		return "a number"
	case reflect.Slice, reflect.Array:
		return "a list"
	case reflect.Map, reflect.Struct:
		return "an object"
	case reflect.Pointer:
		return kindName(t.Elem())
	}
	return "a different type"
}
