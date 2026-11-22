package repository

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/text/unicode/norm"
)

// NormKey is how songs without an ISRC are recognized: lower-case title and first artist, accents and punctuation removed.
func NormKey(title, artist string) string {
	clean := func(s string) string {
		s = norm.NFD.String(strings.ToLower(s))
		var b strings.Builder
		for _, r := range s {
			if unicode.IsLetter(r) || unicode.IsDigit(r) {
				b.WriteRune(r)
			}
		}
		return b.String()
	}
	first := strings.FieldsFunc(artist, func(r rune) bool { return r == ',' || r == '&' || r == ';' })
	a := artist
	if len(first) > 0 {
		a = first[0]
	}
	return clean(title) + "|" + clean(a)
}

// FindOrCreateByMeta returns the track for a song without an ISRC, matching on the normalized
// title and artist with a duration within 3 s (or the same fingerprint), creating it when new (API-02).
func (r *TrackRepository) FindOrCreateByMeta(ctx context.Context, title, artist string, durationMs int, fingerprint string) (string, error) {
	key := NormKey(title, artist)
	var id string
	err := r.pool.QueryRow(ctx, `
		SELECT id::text FROM tracks
		WHERE (norm_key = $1 AND ($2 = 0 OR duration_ms IS NULL OR abs(duration_ms - $2) <= 3000))
		   OR ($3 <> '' AND fingerprint = $3)
		ORDER BY isrc IS NULL, created_at LIMIT 1
	`, key, durationMs, fingerprint).Scan(&id)
	if err == nil {
		return id, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return "", err
	}
	tx, err := r.pool.Begin(ctx)
	if err != nil {
		return "", err
	}
	defer tx.Rollback(ctx)
	var artistID string
	if err := tx.QueryRow(ctx, `INSERT INTO artists (name) VALUES ($1) ON CONFLICT (name) DO UPDATE SET name = EXCLUDED.name RETURNING id::text`, artist).Scan(&artistID); err != nil {
		return "", err
	}
	var dur any
	if durationMs > 0 {
		dur = durationMs
	}
	var fp any
	if fingerprint != "" {
		fp = fingerprint
	}
	if err := tx.QueryRow(ctx, `
		INSERT INTO tracks (isrc, primary_artist_id, title, duration_ms, norm_key, fingerprint)
		VALUES (NULL, $1, $2, $3, $4, $5) RETURNING id::text
	`, artistID, title, dur, key, fp).Scan(&id); err != nil {
		return "", err
	}
	return id, tx.Commit(ctx)
}

type TrackInfo struct {
	ISRC, Title, Artist string
}

func (r *TrackRepository) Info(ctx context.Context, id string) (TrackInfo, error) {
	var t TrackInfo
	err := r.pool.QueryRow(ctx, `
		SELECT coalesce(t.isrc, ''), t.title, coalesce(a.name, '') FROM tracks t LEFT JOIN artists a ON a.id = t.primary_artist_id WHERE t.id = $1
	`, id).Scan(&t.ISRC, &t.Title, &t.Artist)
	return t, err
}

type CurrentLyrics struct {
	ID, ContentHash, StorageURL, Source, Timing string
	Confidence                                  float64
}

func (r *LyricsRepository) Current(ctx context.Context, trackID, format, language string) (*CurrentLyrics, error) {
	var c CurrentLyrics
	err := r.pool.QueryRow(ctx, `
		SELECT id::text, coalesce(content_hash, ''), coalesce(storage_url, ''), source, timing, coalesce(confidence, 0)
		FROM lyrics WHERE track_id = $1 AND format = $2 AND language = $3
	`, trackID, format, language).Scan(&c.ID, &c.ContentHash, &c.StorageURL, &c.Source, &c.Timing, &c.Confidence)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	return &c, err
}

type LyricsMeta struct {
	Source, Model, Timing          string
	Confidence                     float64
	Agents                         any
	IsDuet, HasTranslation, HasRom bool
	RevisionID                     string
}

func (r *LyricsRepository) SetMeta(ctx context.Context, lyricsID string, m LyricsMeta) error {
	agents, _ := json.Marshal(m.Agents)
	var model, rev any
	if m.Model != "" {
		model = m.Model
	}
	if m.RevisionID != "" {
		rev = m.RevisionID
	}
	_, err := r.pool.Exec(ctx, `
		UPDATE lyrics SET source = $2, model = $3, timing = $4, confidence = $5, agents = $6::jsonb, is_duet = $7,
			has_translation = $8, has_romanization = $9, current_revision_id = $10::uuid WHERE id = $1
	`, lyricsID, m.Source, model, m.Timing, m.Confidence, string(agents), m.IsDuet, m.HasTranslation, m.HasRom, rev)
	return err
}

// EnsureRow creates an empty lyrics row so the first revision has something to point at, even before it is approved.
func (r *LyricsRepository) EnsureRow(ctx context.Context, trackID, format, language string) (string, error) {
	var id string
	err := r.pool.QueryRow(ctx, `
		INSERT INTO lyrics (track_id, format, language, status) VALUES ($1, $2, $3, 'pending')
		ON CONFLICT (track_id, format, language) DO UPDATE SET track_id = EXCLUDED.track_id
		RETURNING id::text
	`, trackID, format, language).Scan(&id)
	return id, err
}

type Revision struct {
	ID             string  `json:"id"`
	LyricsID       string  `json:"lyricsId"`
	SubmittedBy    string  `json:"submittedBy,omitempty"`
	Status         string  `json:"status"`
	Source         string  `json:"source,omitempty"`
	Model          string  `json:"model,omitempty"`
	Timing         string  `json:"timing,omitempty"`
	Confidence     float64 `json:"confidence,omitempty"`
	ContentHash    string  `json:"contentHash"`
	StorageURL     string  `json:"-"`
	StorageAccount string  `json:"-"`
	SizeBytes      int     `json:"sizeBytes,omitempty"`
	Note           string  `json:"note,omitempty"`
	SubmittedAt    string  `json:"submittedAt"`
}

func (r *RevisionRepository) InsertFull(ctx context.Context, rev Revision) (string, error) {
	var id string
	err := r.pool.QueryRow(ctx, `
		INSERT INTO lyrics_revisions (lyrics_id, submitted_by, status, content_hash, source, model, confidence, timing, storage_url, storage_account, size_bytes, note)
		VALUES ($1, nullif($2, ''), $3, $4, $5, nullif($6, ''), $7, $8, $9, $10, $11, nullif($12, '')) RETURNING id::text
	`, rev.LyricsID, rev.SubmittedBy, rev.Status, rev.ContentHash, rev.Source, rev.Model, rev.Confidence, rev.Timing, rev.StorageURL, rev.StorageAccount, rev.SizeBytes, rev.Note).Scan(&id)
	return id, err
}

func (r *RevisionRepository) Get(ctx context.Context, id string) (*Revision, error) {
	var v Revision
	err := r.pool.QueryRow(ctx, `
		SELECT id::text, lyrics_id::text, coalesce(submitted_by, ''), status, coalesce(source, ''), coalesce(model, ''), coalesce(timing, ''),
			coalesce(confidence, 0), coalesce(content_hash, ''), coalesce(storage_url, ''), coalesce(storage_account, ''), coalesce(size_bytes, 0), coalesce(note, ''), submitted_at::text
		FROM lyrics_revisions WHERE id = $1
	`, id).Scan(&v.ID, &v.LyricsID, &v.SubmittedBy, &v.Status, &v.Source, &v.Model, &v.Timing, &v.Confidence, &v.ContentHash, &v.StorageURL, &v.StorageAccount, &v.SizeBytes, &v.Note, &v.SubmittedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrNotFound
	}
	return &v, err
}

func (r *RevisionRepository) SetStatus(ctx context.Context, id, status, note string) error {
	_, err := r.pool.Exec(ctx, `UPDATE lyrics_revisions SET status = $2, note = coalesce(nullif($3, ''), note) WHERE id = $1`, id, status, note)
	return err
}

// LyricsTrack returns the track, format and language a lyrics row belongs to.
func (r *LyricsRepository) Owner(ctx context.Context, lyricsID string) (trackID, format, language string, err error) {
	err = r.pool.QueryRow(ctx, `SELECT track_id::text, format, language FROM lyrics WHERE id = $1`, lyricsID).Scan(&trackID, &format, &language)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return
}

// MarkApproved points the lyrics row at a revision's file and makes it current.
func (r *LyricsRepository) MarkApproved(ctx context.Context, lyricsID string, rev Revision, wordSynced bool) error {
	_, err := r.pool.Exec(ctx, `
		UPDATE lyrics SET content_hash = $2, storage_url = $3, storage_account = $4, size_bytes = $5, word_synced = $6, line_synced = TRUE,
			status = 'approved', source = $7, model = nullif($8, ''), timing = $9, confidence = $10, current_revision_id = $11::uuid
		WHERE id = $1
	`, lyricsID, rev.ContentHash, rev.StorageURL, rev.StorageAccount, rev.SizeBytes, wordSynced, rev.Source, rev.Model, rev.Timing, rev.Confidence, rev.ID)
	return err
}

// DeviceAdmin covers self-registration, bans and roles (API-05, RES-13).
type DeviceAdmin struct {
	pool *pgxpool.Pool
}

func NewDeviceAdmin(pool *pgxpool.Pool) *DeviceAdmin { return &DeviceAdmin{pool: pool} }

func (d *DeviceAdmin) Banned(ctx context.Context, patterns ...string) (bool, error) {
	var n int
	err := d.pool.QueryRow(ctx, `SELECT count(*) FROM device_bans WHERE pattern = ANY($1)`, patterns).Scan(&n)
	return n > 0, err
}

// SelfRegister adds a device or confirms it when the same key comes back; a different key for a known id is refused.
func (d *DeviceAdmin) SelfRegister(ctx context.Context, id, name string, publicKey []byte, ip string) (created bool, err error) {
	tag, err := d.pool.Exec(ctx, `
		INSERT INTO devices (id, name, public_key, status, registered_via, registered_ip) VALUES ($1, $2, $3, 'active', 'self', $4)
		ON CONFLICT (id) DO NOTHING
	`, id, name, publicKey, ip)
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() == 1 {
		return true, nil
	}
	var same bool
	if err := d.pool.QueryRow(ctx, `SELECT public_key = $2 FROM devices WHERE id = $1`, id, publicKey).Scan(&same); err != nil {
		return false, err
	}
	if !same {
		return false, ErrKeyMismatch
	}
	return false, nil
}

var ErrKeyMismatch = errors.New("device id already registered with another key")

func (d *DeviceAdmin) Role(ctx context.Context, id string) (role string, approved int, err error) {
	err = d.pool.QueryRow(ctx, `SELECT role, approved_uploads FROM devices WHERE id = $1`, id).Scan(&role, &approved)
	return
}

func (d *DeviceAdmin) CountApproved(ctx context.Context, id string) error {
	_, err := d.pool.Exec(ctx, `UPDATE devices SET approved_uploads = approved_uploads + 1 WHERE id = $1`, id)
	return err
}

func (d *DeviceAdmin) Ban(ctx context.Context, pattern, reason string) error {
	_, err := d.pool.Exec(ctx, `INSERT INTO device_bans (pattern, reason) VALUES ($1, $2) ON CONFLICT (pattern) DO UPDATE SET reason = EXCLUDED.reason`, pattern, reason)
	if err == nil {
		_, err = d.pool.Exec(ctx, `UPDATE devices SET status = 'revoked' WHERE id = $1 OR registered_ip = $1`, pattern)
	}
	return err
}
