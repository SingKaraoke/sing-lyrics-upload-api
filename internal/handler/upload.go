// Package handler holds the HTTP handlers for upload-api.
package handler

import (
	"encoding/base64"
	"encoding/json"
	"net"
	"regexp"
	"strconv"

	"github.com/SingKaraoke/sing-lyrics-upload-api/internal/repository"
	"errors"
	"log/slog"
	"net/http"

	"github.com/SingKaraoke/sing-lyrics-upload-api/internal/middleware"
	"github.com/SingKaraoke/sing-lyrics-upload-api/internal/service"
)

type UploadHandler struct {
	ingest *service.IngestService
}

func NewUploadHandler(ingest *service.IngestService) *UploadHandler {
	return &UploadHandler{ingest: ingest}
}

func (h *UploadHandler) Upload(w http.ResponseWriter, r *http.Request) {
	body := middleware.BodyFromContext(r.Context())
	deviceID := middleware.DeviceIDFromContext(r.Context())

	q := r.URL.Query()
	duration, _ := strconv.Atoi(q.Get("durationMs"))
	opts := service.IngestOptions{
		ISRC:        r.PathValue("isrc"),
		Language:    r.Header.Get("X-Language"),
		WordSynced:  r.Header.Get("X-Word-Synced") == "true",
		DeviceID:    deviceID,
		Title:       q.Get("title"),
		Artist:      q.Get("artist"),
		DurationMs:  duration,
		Fingerprint: r.Header.Get("X-Fingerprint"),
		Source:      r.Header.Get("X-Source"),
		Model:       r.Header.Get("X-Model"),
	}

	result, err := h.ingest.Ingest(r.Context(), opts, body)
	if err != nil {
		writeIngestError(w, err)
		return
	}

	status := http.StatusCreated
	if result.Deduped {
		status = http.StatusOK
	} else if result.Status == "pending" {
		status = http.StatusAccepted
	}
	writeJSON(w, status, result)
}

func writeIngestError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrForbidden):
		writeError(w, http.StatusForbidden, err.Error())
	case errors.Is(err, repository.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, service.ErrTrackNotFound):
		writeError(w, http.StatusNotFound, err.Error())
	case errors.Is(err, service.ErrInvalidISRC),
		errors.Is(err, service.ErrInvalidLang),
		errors.Is(err, service.ErrInvalidContent):
		writeError(w, http.StatusBadRequest, err.Error())
	default:
		slog.Error("ingest failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func writeJSON(w http.ResponseWriter, status int, v interface{}) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		slog.Error("failed to encode response", "error", err)
	}
}

func writeError(w http.ResponseWriter, status int, message string) {
	writeJSON(w, status, map[string]string{"error": message})
}

// Rollback restores an earlier revision (signed; the device that sent it or an admin).
func (h *UploadHandler) Rollback(w http.ResponseWriter, r *http.Request) {
	if err := h.ingest.Rollback(r.Context(), r.PathValue("revision"), middleware.DeviceIDFromContext(r.Context())); err != nil {
		writeIngestError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

// Moderate approves or rejects a pending revision (signed, admin devices only).
func (h *UploadHandler) Moderate(w http.ResponseWriter, r *http.Request) {
	approve := r.PathValue("decision") == "approve"
	if err := h.ingest.Moderate(r.Context(), r.PathValue("revision"), middleware.DeviceIDFromContext(r.Context()), approve); err != nil {
		writeIngestError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

type DeviceHandler struct {
	devices *repository.DeviceAdmin
}

func NewDeviceHandler(d *repository.DeviceAdmin) *DeviceHandler { return &DeviceHandler{devices: d} }

var deviceIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{7,63}$`)

// Register lets a Mac host register its own public key (API-05). Rate limited per IP by the
// caller's middleware; banned ids, IPs and keys are refused.
func (h *DeviceHandler) Register(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DeviceID  string `json:"deviceId"`
		PublicKey string `json:"publicKey"`
		Name      string `json:"name"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid body")
		return
	}
	key, err := base64.StdEncoding.DecodeString(body.PublicKey)
	if err != nil || len(key) != 32 || !deviceIDPattern.MatchString(body.DeviceID) {
		writeError(w, http.StatusBadRequest, "invalid device id or key")
		return
	}
	ip, _, _ := net.SplitHostPort(r.RemoteAddr)
	if fwd := r.Header.Get("X-Forwarded-For"); fwd != "" {
		ip = fwd
	}
	if banned, err := h.devices.Banned(r.Context(), body.DeviceID, ip, body.PublicKey); err != nil || banned {
		writeError(w, http.StatusForbidden, "registration refused")
		return
	}
	name := body.Name
	if len(name) > 80 {
		name = name[:80]
	}
	created, err := h.devices.SelfRegister(r.Context(), body.DeviceID, name, key, ip)
	if errors.Is(err, repository.ErrKeyMismatch) {
		writeError(w, http.StatusConflict, err.Error())
		return
	}
	if err != nil {
		slog.Error("device registration failed", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	writeJSON(w, status, map[string]string{"deviceId": body.DeviceID})
}
