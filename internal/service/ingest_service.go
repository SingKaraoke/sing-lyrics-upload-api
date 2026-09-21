// Package service holds upload-api's business logic: the ingestion pipeline
// described in docs/ARCHITECTURE.md §10 (verify -> validate -> hash -> store
// -> persist -> index). Signature verification itself happens in middleware,
// before a request ever reaches this package.
package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"

	"github.com/SingKaraoke/sing-lyrics-pkg/objectstorage"
	"github.com/SingKaraoke/sing-lyrics-pkg/search"
	"github.com/SingKaraoke/sing-lyrics-upload-api/internal/repository"
	"github.com/SingKaraoke/sing-lyrics-upload-api/internal/validation"
)

var (
	ErrTrackNotFound  = errors.New("track not found for isrc")
	ErrInvalidISRC    = errors.New("invalid isrc format")
	ErrInvalidLang    = errors.New("invalid language tag")
	ErrInvalidContent = errors.New("invalid ttml content")
)

const format = "ttml"

type IngestOptions struct {
	ISRC       string
	Language   string
	WordSynced bool
	DeviceID   string
}

type IngestResult struct {
	LyricsID    string `json:"lyricsId"`
	ContentHash string `json:"contentHash"`
	StorageURL  string `json:"storageUrl"`
	Status      string `json:"status"`
	Deduped     bool   `json:"deduped"`
}

type IngestService struct {
	tracks        *repository.TrackRepository
	lyrics        *repository.LyricsRepository
	revisions     *repository.RevisionRepository
	r2            *objectstorage.R2Client
	writerAccount string // name of the R2 account s.r2 points at (config.R2WriteAccount); recorded on every row this service writes
	meili         *search.Client
}

func NewIngestService(
	tracks *repository.TrackRepository,
	lyrics *repository.LyricsRepository,
	revisions *repository.RevisionRepository,
	r2 *objectstorage.R2Client,
	writerAccount string,
	meili *search.Client,
) *IngestService {
	return &IngestService{tracks: tracks, lyrics: lyrics, revisions: revisions, r2: r2, writerAccount: writerAccount, meili: meili}
}

func (s *IngestService) Ingest(ctx context.Context, opts IngestOptions, body []byte) (*IngestResult, error) {
	if !validation.IsValidISRC(opts.ISRC) {
		return nil, ErrInvalidISRC
	}
	if !validation.IsValidLanguage(opts.Language) {
		return nil, ErrInvalidLang
	}
	language := opts.Language
	if language == "" {
		language = "und"
	}

	if err := validation.ValidateTTML(body); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalidContent, err)
	}

	trackID, err := s.tracks.IDByISRC(ctx, opts.ISRC)
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrTrackNotFound
		}
		return nil, err
	}

	sum := sha256.Sum256(body)
	contentHash := hex.EncodeToString(sum[:])

	// Idempotent no-op if this exact content is already the current lyrics
	// for this track/format/language (see docs/ARCHITECTURE.md §10.4).
	existing, err := s.lyrics.Existing(ctx, trackID, format, language)
	if err != nil {
		return nil, err
	}
	if existing != nil && existing.ContentHash == contentHash && existing.StorageURL != "" {
		return &IngestResult{
			LyricsID:    existing.ID,
			ContentHash: contentHash,
			StorageURL:  existing.StorageURL,
			Status:      "approved",
			Deduped:     true,
		}, nil
	}

	key := objectstorage.KeyForHash(contentHash)
	alreadyStored, err := s.r2.Exists(ctx, key)
	if err != nil {
		return nil, err
	}
	if !alreadyStored {
		if err := s.r2.Put(ctx, key, bytes.NewReader(body), int64(len(body)), "application/ttml+xml"); err != nil {
			return nil, err
		}
	}

	lyricsID, err := s.lyrics.Upsert(ctx, repository.UpsertParams{
		TrackID:        trackID,
		Format:         format,
		Language:       language,
		WordSynced:     opts.WordSynced,
		LineSynced:     true,
		ContentHash:    contentHash,
		StorageURL:     key,
		StorageAccount: s.writerAccount,
		SizeBytes:      len(body),
	})
	if err != nil {
		return nil, err
	}

	if err := s.revisions.Insert(ctx, lyricsID, opts.DeviceID, "approved", contentHash); err != nil {
		// The lyrics row is already committed; losing the audit trail entry
		// is unfortunate but must not fail the upload itself.
		slog.Error("failed to record lyrics_revisions entry", "error", err, "lyrics_id", lyricsID)
	}

	s.syncSearchIndex(ctx, trackID, opts.WordSynced, true)

	return &IngestResult{
		LyricsID:    lyricsID,
		ContentHash: contentHash,
		StorageURL:  key,
		Status:      "approved",
		Deduped:     false,
	}, nil
}

// syncSearchIndex is a best-effort, synchronous partial update to Meilisearch
// (see docs/ARCHITECTURE.md §1b) - a failure here is logged, never returned
// to the client, since the Postgres write already succeeded.
func (s *IngestService) syncSearchIndex(ctx context.Context, trackID string, wordSynced, lineSynced bool) {
	if err := s.meili.MarkLyrics(ctx, trackID, wordSynced, lineSynced); err != nil {
		slog.Warn("failed to sync track to meilisearch (will be caught by reconciliation)", "error", err, "track_id", trackID)
	}
}
