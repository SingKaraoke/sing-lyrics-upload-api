// Package middleware holds HTTP middleware for upload-api, most importantly
// the request-signature verification described in docs/ARCHITECTURE.md §10.1.
package middleware

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/SingKaraoke/sing-lyrics-pkg/auth"
)

type contextKey string

const BodyContextKey contextKey = "verifiedBody"
const DeviceIDContextKey contextKey = "deviceID"

// BodyFromContext returns the already-read, signature-verified request body
// - handlers must use this instead of reading r.Body again (it's consumed).
func BodyFromContext(ctx context.Context) []byte {
	b, _ := ctx.Value(BodyContextKey).([]byte)
	return b
}

func DeviceIDFromContext(ctx context.Context) string {
	id, _ := ctx.Value(DeviceIDContextKey).(string)
	return id
}

type SignatureVerifier struct {
	devices *auth.DeviceStore
	nonces  *auth.NonceStore
	maxSkew time.Duration
}

func NewSignatureVerifier(devices *auth.DeviceStore, nonces *auth.NonceStore, maxSkew time.Duration) *SignatureVerifier {
	return &SignatureVerifier{devices: devices, nonces: nonces, maxSkew: maxSkew}
}

func (s *SignatureVerifier) Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		deviceID := r.Header.Get("X-Device-Id")
		timestamp := r.Header.Get("X-Timestamp")
		nonce := r.Header.Get("X-Nonce")
		sigB64 := r.Header.Get("X-Signature")
		if deviceID == "" || timestamp == "" || nonce == "" || sigB64 == "" {
			writeError(w, http.StatusUnauthorized, "missing signature headers")
			return
		}

		tsMillis, err := strconv.ParseInt(timestamp, 10, 64)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid X-Timestamp")
			return
		}
		skew := time.Since(time.UnixMilli(tsMillis))
		if skew < 0 {
			skew = -skew
		}
		if skew > s.maxSkew {
			writeError(w, http.StatusUnauthorized, "timestamp outside allowed window")
			return
		}

		signature, err := base64.StdEncoding.DecodeString(sigB64)
		if err != nil {
			writeError(w, http.StatusUnauthorized, "invalid X-Signature encoding")
			return
		}

		body, err := io.ReadAll(r.Body)
		if err != nil {
			writeError(w, http.StatusRequestEntityTooLarge, "body too large or unreadable")
			return
		}

		device, err := s.devices.Get(r.Context(), deviceID)
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal error")
			return
		}
		if device == nil || !device.Active() {
			writeError(w, http.StatusUnauthorized, "unknown or revoked device")
			return
		}

		canonical := auth.Canonical(r.Method, r.URL.Path, timestamp, nonce, body)
		if !auth.Verify(ed25519.PublicKey(device.PublicKey), canonical, signature) {
			writeError(w, http.StatusUnauthorized, "invalid signature")
			return
		}

		if !s.nonces.CheckAndRemember(deviceID, nonce) {
			writeError(w, http.StatusConflict, "replayed request")
			return
		}

		ctx := context.WithValue(r.Context(), BodyContextKey, body)
		ctx = context.WithValue(ctx, DeviceIDContextKey, deviceID)
		r = r.WithContext(ctx)
		r.Body = io.NopCloser(bytes.NewReader(body))
		next.ServeHTTP(w, r)
	})
}

func writeError(w http.ResponseWriter, status int, message string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"error":"` + jsonEscape(message) + `"}`))
}

func jsonEscape(s string) string {
	var b bytes.Buffer
	for _, r := range s {
		if r == '"' || r == '\\' {
			b.WriteRune('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}
