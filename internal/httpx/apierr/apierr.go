// Package apierr defines the one error format used by every endpoint:
//
//	{"error": {"code", "message", "details", "request_id"}}
package apierr

import (
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"

	"github.com/YashSejani/realtime-dispatch/internal/httpx/reqid"
)

type Error struct {
	Status  int
	Code    string
	Message string
	Details map[string]any
}

func (e *Error) Error() string { return e.Code + ": " + e.Message }

// Is matches on the code, so errors.Is(err, ErrNotFound) still works after
// WithDetails or WithMessage made a copy.
func (e *Error) Is(target error) bool {
	t, ok := target.(*Error)
	return ok && t.Code == e.Code
}

// WithDetails returns a copy; the package-level errors are never modified.
func (e *Error) WithDetails(d map[string]any) *Error {
	c := *e
	c.Details = d
	return &c
}

func (e *Error) WithMessage(m string) *Error {
	c := *e
	c.Message = m
	return &c
}

func def(status int, code, message string) *Error {
	return &Error{Status: status, Code: code, Message: message}
}

var (
	ErrValidation             = def(400, "VALIDATION_FAILED", "request validation failed")
	ErrMalformedJSON          = def(400, "MALFORMED_JSON", "request body is not valid JSON")
	ErrIdempotencyKeyRequired = def(400, "IDEMPOTENCY_KEY_REQUIRED", "Idempotency-Key header is required")
	ErrBadSignatureHeader     = def(400, "BAD_SIGNATURE_HEADER", "X-Signature header is missing or malformed")

	ErrUnauthenticated    = def(401, "UNAUTHENTICATED", "missing, invalid or expired token")
	ErrInvalidCredentials = def(401, "INVALID_CREDENTIALS", "email or password is incorrect")
	ErrInvalidSignature   = def(401, "INVALID_SIGNATURE", "webhook signature does not match")
	ErrStaleSignature     = def(401, "STALE_SIGNATURE", "webhook timestamp is outside the allowed window")

	ErrForbidden        = def(403, "FORBIDDEN", "you are not allowed to do this")
	ErrNotFound         = def(404, "NOT_FOUND", "resource not found")
	ErrMethodNotAllowed = def(405, "METHOD_NOT_ALLOWED", "method not allowed on this path")

	ErrInvalidTransition = def(409, "INVALID_TRANSITION", "order cannot move to that status")
	ErrPaymentPending    = def(409, "PAYMENT_PENDING", "order has not been paid yet")
	ErrAlreadyAssigned   = def(409, "ALREADY_ASSIGNED", "order already has a rider")
	ErrOfferNotPending   = def(409, "OFFER_NOT_PENDING", "offer has already been answered")
	ErrDuplicateEvent    = def(409, "DUPLICATE_EVENT", "this webhook event was already processed")
	ErrEmailTaken        = def(409, "EMAIL_TAKEN", "an account with this email already exists")

	ErrOfferExpired = def(410, "OFFER_EXPIRED", "offer has expired")
	ErrBodyTooLarge = def(413, "BODY_TOO_LARGE", "request body is too large")

	ErrIdempotencyKeyReused = def(422, "IDEMPOTENCY_KEY_REUSED", "Idempotency-Key was already used with a different request")
	ErrAmountMismatch       = def(422, "AMOUNT_MISMATCH", "paid amount does not match the order total")

	ErrRateLimited = def(429, "RATE_LIMITED", "too many requests")
	ErrInternal    = def(500, "INTERNAL", "something went wrong")
	ErrNotReady    = def(503, "NOT_READY", "a dependency is unavailable")
)

type body struct {
	Error struct {
		Code      string         `json:"code"`
		Message   string         `json:"message"`
		Details   map[string]any `json:"details"`
		RequestID string         `json:"request_id"`
	} `json:"error"`
}

// Write sends err to the client. Anything that isn't an *Error is unexpected:
// the real cause goes to the log and the client only sees INTERNAL.
func Write(w http.ResponseWriter, r *http.Request, err error) {
	id := reqid.From(r.Context())
	var e *Error
	if !errors.As(err, &e) {
		slog.ErrorContext(r.Context(), "unhandled error", "request_id", id, "path", r.URL.Path, "err", err)
		e = ErrInternal
	}

	var b body
	b.Error.Code, b.Error.Message, b.Error.RequestID = e.Code, e.Message, id
	b.Error.Details = e.Details
	if b.Error.Details == nil {
		b.Error.Details = map[string]any{} // always an object, so clients need no null check
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(e.Status)
	_ = json.NewEncoder(w).Encode(b)
}
