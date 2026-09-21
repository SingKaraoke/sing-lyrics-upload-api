// Package repository holds upload-api's Postgres writes.
package repository

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var ErrNotFound = errors.New("not found")

type TrackRepository struct {
	pool *pgxpool.Pool
}

func NewTrackRepository(pool *pgxpool.Pool) *TrackRepository {
	return &TrackRepository{pool: pool}
}

// IDByISRC returns the internal track id for an ISRC, or ErrNotFound - by
// design, upload-api never creates tracks, only lyrics for tracks that
// already exist (see docs/ARCHITECTURE.md §10.4).
func (r *TrackRepository) IDByISRC(ctx context.Context, isrc string) (string, error) {
	var id string
	err := r.pool.QueryRow(ctx, `SELECT id::text FROM tracks WHERE isrc = $1`, isrc).Scan(&id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", err
	}
	return id, nil
}

type ExistingLyrics struct {
	ID          string
	ContentHash string
	StorageURL  string
}

type LyricsRepository struct {
	pool *pgxpool.Pool
}

func NewLyricsRepository(pool *pgxpool.Pool) *LyricsRepository {
	return &LyricsRepository{pool: pool}
}

// Existing returns the current lyrics row for (track, format, language), if any.
func (r *LyricsRepository) Existing(ctx context.Context, trackID, format, language string) (*ExistingLyrics, error) {
	var e ExistingLyrics
	err := r.pool.QueryRow(ctx, `
		SELECT id::text, coalesce(content_hash, ''), coalesce(storage_url, '')
		FROM lyrics WHERE track_id = $1 AND format = $2 AND language = $3
	`, trackID, format, language).Scan(&e.ID, &e.ContentHash, &e.StorageURL)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}
	return &e, nil
}

type UpsertParams struct {
	TrackID        string
	Format         string
	Language       string
	WordSynced     bool
	LineSynced     bool
	ContentHash    string
	StorageURL     string
	StorageAccount string
	SizeBytes      int
}

// Upsert inserts or updates the lyrics row for (track, format, language) and
// returns its id. Auto-approved by design (see docs/ARCHITECTURE.md §10.5) -
// the audit trail lives in lyrics_revisions, inserted separately by the caller.
func (r *LyricsRepository) Upsert(ctx context.Context, p UpsertParams) (string, error) {
	var id string
	err := r.pool.QueryRow(ctx, `
		INSERT INTO lyrics (track_id, format, language, word_synced, line_synced, content_hash, storage_url, storage_account, size_bytes, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, 'approved')
		ON CONFLICT (track_id, format, language) DO UPDATE SET
			word_synced = EXCLUDED.word_synced,
			line_synced = EXCLUDED.line_synced,
			content_hash = EXCLUDED.content_hash,
			storage_url = EXCLUDED.storage_url,
			storage_account = EXCLUDED.storage_account,
			size_bytes = EXCLUDED.size_bytes,
			status = 'approved'
		RETURNING id::text
	`, p.TrackID, p.Format, p.Language, p.WordSynced, p.LineSynced, p.ContentHash, p.StorageURL, p.StorageAccount, p.SizeBytes).Scan(&id)
	return id, err
}

type RevisionRepository struct {
	pool *pgxpool.Pool
}

func NewRevisionRepository(pool *pgxpool.Pool) *RevisionRepository {
	return &RevisionRepository{pool: pool}
}

func (r *RevisionRepository) Insert(ctx context.Context, lyricsID, deviceID, status, contentHash string) error {
	_, err := r.pool.Exec(ctx, `
		INSERT INTO lyrics_revisions (lyrics_id, submitted_by, status, content_hash)
		VALUES ($1, $2, $3, $4)
	`, lyricsID, deviceID, status, contentHash)
	return err
}
