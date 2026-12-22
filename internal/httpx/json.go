// Package httpx holds the HTTP plumbing shared by all modules: JSON decoding
// with validation, JSON responses and middleware.
package httpx

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"reflect"
	"strings"

	"github.com/go-playground/validator/v10"

	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
)

var validate = newValidator()

func newValidator() *validator.Validate {
	v := validator.New(validator.WithRequiredStructEnabled())
	// Report JSON field names ("near.lat"), not Go names ("Near.Lat").
	v.RegisterTagNameFunc(func(f reflect.StructField) string {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		return name
	})
	return v
}

// HandlerFunc is a handler that returns its error, so every error goes through
// apierr.Write in one place.
type HandlerFunc func(w http.ResponseWriter, r *http.Request) error

func Handle(h HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := h(w, r); err != nil {
			apierr.Write(w, r, err)
		}
	}
}

func WriteJSON(w http.ResponseWriter, status int, v any) error {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	// The status line is already sent, so an encode error (client gone) can't be reported.
	_ = json.NewEncoder(w).Encode(v)
	return nil
}

// Decode reads one JSON object into T and validates its struct tags. Unknown
// fields are ignored on purpose (lenient input, strict validation).
func Decode[T any](r *http.Request) (T, error) { return DecodeFrom[T](r.Body) }

func DecodeFrom[T any](body io.Reader) (T, error) {
	var v T
	dec := json.NewDecoder(body)
	if err := dec.Decode(&v); err != nil {
		return v, decodeError(err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return v, apierr.ErrMalformedJSON.WithMessage("request body must contain a single JSON object")
	}
	return v, Validate(v)
}

func decodeError(err error) error {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		return apierr.ErrBodyTooLarge
	}
	// Valid JSON with a wrong type is a validation problem on a known field.
	var wrongType *json.UnmarshalTypeError
	if errors.As(err, &wrongType) && wrongType.Field != "" {
		return apierr.ErrValidation.WithDetails(map[string]any{
			wrongType.Field: "must be a " + jsonType(wrongType.Type),
		})
	}
	return apierr.ErrMalformedJSON
}

func jsonType(t reflect.Type) string {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch t.Kind() {
	case reflect.Int, reflect.Int32, reflect.Int64:
		return "whole number"
	case reflect.Float64:
		return "number"
	case reflect.Bool:
		return "boolean"
	case reflect.Struct, reflect.Map:
		return "object"
	case reflect.Slice:
		return "list"
	default:
		return "string"
	}
}

// Validate checks struct tags and returns VALIDATION_FAILED with field → reason.
func Validate(v any) error {
	err := validate.Struct(v)
	if err == nil {
		return nil
	}
	var fields validator.ValidationErrors
	if !errors.As(err, &fields) {
		return err
	}
	details := make(map[string]any, len(fields))
	for _, f := range fields {
		_, path, _ := strings.Cut(f.Namespace(), ".") // drop the struct name
		details[path] = reason(f)
	}
	return apierr.ErrValidation.WithDetails(details)
}

func reason(f validator.FieldError) string {
	unit := ""
	switch f.Kind() {
	case reflect.String:
		unit = " characters"
	case reflect.Slice:
		unit = " item(s)"
	}
	switch f.Tag() {
	case "required":
		return "is required"
	case "email":
		return "must be a valid email address"
	case "uuid_rfc4122":
		return "must be a UUID"
	case "gt":
		return "must be more than " + f.Param()
	case "gte", "min":
		return "must be at least " + f.Param() + unit
	case "lte", "max":
		return "must be at most " + f.Param() + unit
	default:
		return "is invalid (" + f.Tag() + ")"
	}
}
