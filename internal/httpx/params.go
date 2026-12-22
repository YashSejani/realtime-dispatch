package httpx

import (
	"net/http"
	"strconv"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/YashSejani/realtime-dispatch/internal/httpx/apierr"
)

// PathID reads a UUID from the path. A malformed id can't match anything, so
// it's a 404 like any other unknown id.
func PathID(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return uuid.Nil, apierr.ErrNotFound
	}
	return id, nil
}

// Limit reads ?limit= (1 to 100, default 20).
func Limit(r *http.Request) (int32, error) {
	const def, highest = 20, 100
	v := r.URL.Query().Get("limit")
	if v == "" {
		return def, nil
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 || n > highest {
		return 0, FieldError("limit", "must be a whole number from 1 to 100")
	}
	return int32(n), nil
}

// FieldError is VALIDATION_FAILED for one field, for rules struct tags can't express.
func FieldError(field, reason string) error {
	return apierr.ErrValidation.WithDetails(map[string]any{field: reason})
}
