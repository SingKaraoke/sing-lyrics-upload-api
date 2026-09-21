package middleware

import "net/http"

// BodyLimit caps request body size before any parsing happens (see
// docs/ARCHITECTURE.md §10.2) - a lyrics file is realistically tens of KB.
func BodyLimit(maxBytes int64) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
			next.ServeHTTP(w, r)
		})
	}
}
