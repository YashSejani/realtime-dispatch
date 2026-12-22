// Package reqid gives every request an id that appears in the response header,
// in error bodies and in the logs, so one failure can be traced end to end.
package reqid

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"net/http"
)

type ctxKey struct{}

const Header = "X-Request-ID"

func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Always generated here: a client-supplied id could be used to forge log lines.
		b := make([]byte, 12)
		_, _ = rand.Read(b) // crypto/rand.Read never returns an error
		id := hex.EncodeToString(b)
		w.Header().Set(Header, id)
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, id)))
	})
}

func From(ctx context.Context) string {
	id, _ := ctx.Value(ctxKey{}).(string)
	return id
}
