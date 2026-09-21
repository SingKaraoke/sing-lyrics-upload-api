// Package handler holds the HTTP handlers for upload-api.
package handler

import (
	"encoding/json"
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

	opts := service.IngestOptions{
		ISRC:       r.PathValue("isrc"),
		Language:   r.Header.Get("X-Language"),
		WordSynced: r.Header.Get("X-Word-Synced") == "true",
		DeviceID:   deviceID,
	}

	result, err := h.ingest.Ingest(r.Context(), opts, body)
	if err != nil {
		writeIngestError(w, err)
		return
	}

	status := http.StatusCreated
	if result.Deduped {
		status = http.StatusOK
	}
	writeJSON(w, status, result)
}

func writeIngestError(w http.ResponseWriter, err error) {
	switch {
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
