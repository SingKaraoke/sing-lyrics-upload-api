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
	"strings"

	"github.com/SingKaraoke/sing-lyrics-pkg/ttml"
	"github.com/SingKaraoke/sing-lyrics-upload-api/internal/lines"
	"github.com/SingKaraoke/sing-lyrics-upload-api/internal/ttmlinfo"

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
	ISRC        string
	Language    string
	WordSynced  bool
	DeviceID    string
	Title       string // for songs without an ISRC
	Artist      string
	DurationMs  int
	Fingerprint string
	Source      string // human | provider | ai (X-Source), else read from the TTML
	Model       string
}

type IngestResult struct {
	LyricsID    string `json:"lyricsId"`
	RevisionID  string `json:"revisionId,omitempty"`
	ContentHash string `json:"contentHash"`
	StorageURL  string `json:"storageUrl"`
	Status      string `json:"status"` // approved | alternative | pending
	Deduped     bool   `json:"deduped"`
}

type IngestService struct {
	tracks        *repository.TrackRepository
	lyrics        *repository.LyricsRepository
	revisions     *repository.RevisionRepository
	devices       *repository.DeviceAdmin
	r2            *objectstorage.R2Client
	writerAccount string // name of the R2 account s.r2 points at (config.R2WriteAccount); recorded on every row this service writes
	meili         *search.Client
	lines         *lines.Client
}

func NewIngestService(
	tracks *repository.TrackRepository,
	lyrics *repository.LyricsRepository,
	revisions *repository.RevisionRepository,
	devices *repository.DeviceAdmin,
	r2 *objectstorage.R2Client,
	writerAccount string,
	meili *search.Client,
	lineIndex *lines.Client,
) *IngestService {
	return &IngestService{tracks: tracks, lyrics: lyrics, revisions: revisions, devices: devices, r2: r2, writerAccount: writerAccount, meili: meili, lines: lineIndex}
}

// newDeviceQuota is how many uploads a self-registered device makes before its AI uploads skip moderation.
const newDeviceQuota = 3

// Ingest stores every upload as a revision. It becomes the current version only when it ranks at least as
// high as the current one (API-04); uploads from new devices wait for an admin first (RES-13).
func (s *IngestService) Ingest(ctx context.Context, opts IngestOptions, body []byte) (*IngestResult, error) {
	if opts.ISRC != "" && !validation.IsValidISRC(opts.ISRC) {
		return nil, ErrInvalidISRC
	}
	if opts.ISRC == "" && (strings.TrimSpace(opts.Title) == "" || strings.TrimSpace(opts.Artist) == "") {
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

	var trackID string
	var err error
	if opts.ISRC != "" {
		trackID, err = s.tracks.IDByISRC(ctx, opts.ISRC)
		if errors.Is(err, repository.ErrNotFound) && opts.Title != "" && opts.Artist != "" {
			trackID, err = s.tracks.FindOrCreateByMeta(ctx, opts.Title, opts.Artist, opts.DurationMs, opts.Fingerprint)
		}
	} else {
		trackID, err = s.tracks.FindOrCreateByMeta(ctx, opts.Title, opts.Artist, opts.DurationMs, opts.Fingerprint)
	}
	if err != nil {
		if errors.Is(err, repository.ErrNotFound) {
			return nil, ErrTrackNotFound
		}
		return nil, err
	}

	info := ttmlinfo.Read(body)
	source := opts.Source
	if source == "" {
		source = info.Source
	}
	if source != "human" && source != "ai" {
		source = "provider"
	}
	model := opts.Model
	if model == "" {
		model = info.Model
	}

	sum := sha256.Sum256(body)
	contentHash := hex.EncodeToString(sum[:])
	current, err := s.lyrics.Current(ctx, trackID, format, language)
	if err != nil {
		return nil, err
	}
	if current != nil && current.ContentHash == contentHash && current.StorageURL != "" {
		return &IngestResult{LyricsID: current.ID, ContentHash: contentHash, StorageURL: current.StorageURL, Status: "approved", Deduped: true}, nil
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

	lyricsID, err := s.lyrics.EnsureRow(ctx, trackID, format, language)
	if err != nil {
		return nil, err
	}

	status := "approved"
	note := ""
	role, approvedCount, _ := s.devices.Role(ctx, opts.DeviceID)
	if role != "admin" && approvedCount < newDeviceQuota && source == "ai" {
		status, note = "pending", "new device: waiting for a moderator"
	} else if info.NeedsReview && role != "admin" {
		status, note = "pending", "marked as needing review by the uploader"
	} else if current != nil && current.StorageURL != "" &&
		ttmlinfo.Rank(source, info.Timing, info.Confidence) < ttmlinfo.Rank(current.Source, current.Timing, current.Confidence) {
		status, note = "alternative", "kept as an alternative: the current version ranks higher"
	}

	rev := repository.Revision{
		LyricsID: lyricsID, SubmittedBy: opts.DeviceID, Status: status, Source: source, Model: model, Timing: info.Timing,
		Confidence: info.Confidence, ContentHash: contentHash, StorageURL: key, StorageAccount: s.writerAccount, SizeBytes: len(body), Note: note,
	}
	revID, err := s.revisions.InsertFull(ctx, rev)
	if err != nil {
		return nil, err
	}
	rev.ID = revID

	if status == "approved" {
		if err := s.makeCurrent(ctx, trackID, lyricsID, rev, info, body); err != nil {
			return nil, err
		}
		_ = s.devices.CountApproved(ctx, opts.DeviceID)
	}
	return &IngestResult{LyricsID: lyricsID, RevisionID: revID, ContentHash: contentHash, StorageURL: key, Status: status}, nil
}

// makeCurrent points the lyrics row at a revision and refreshes both search indexes.
func (s *IngestService) makeCurrent(ctx context.Context, trackID, lyricsID string, rev repository.Revision, info ttmlinfo.Info, body []byte) error {
	wordSynced := rev.Timing == "word" || rev.Timing == "syllable"
	if err := s.lyrics.MarkApproved(ctx, lyricsID, rev, wordSynced); err != nil {
		return err
	}
	if body != nil {
		_ = s.lyrics.SetMeta(ctx, lyricsID, repository.LyricsMeta{
			Source: rev.Source, Model: rev.Model, Timing: rev.Timing, Confidence: rev.Confidence, Agents: info.Agents,
			IsDuet: info.IsDuet, HasTranslation: info.HasTranslation, HasRom: info.HasRoman, RevisionID: rev.ID,
		})
	}
	s.syncSearchIndex(ctx, trackID, wordSynced, true)
	if body != nil {
		s.indexLines(ctx, trackID, body)
	}
	return nil
}

func (s *IngestService) indexLines(ctx context.Context, trackID string, body []byte) {
	if s.lines == nil {
		return
	}
	plain, _, err := ttml.ExtractText(body)
	if err != nil {
		return
	}
	t, _ := s.tracks.Info(ctx, trackID)
	var docs []lines.Doc
	for i, l := range lines.Split(plain) {
		docs = append(docs, lines.Doc{ID: fmt.Sprintf("%s-%d", trackID, i), TrackID: trackID, ISRC: t.ISRC, Title: t.Title, Artist: t.Artist, Line: i, Text: l})
	}
	if err := s.lines.Replace(ctx, trackID, docs); err != nil {
		slog.Warn("failed to index lyric lines", "error", err, "track_id", trackID)
	}
}

var ErrForbidden = errors.New("only an admin device can do that")

// Rollback makes an earlier revision current again; the device that sent it or an admin may do it (API-06).
func (s *IngestService) Rollback(ctx context.Context, revisionID, deviceID string) error {
	rev, err := s.revisions.Get(ctx, revisionID)
	if err != nil {
		return err
	}
	role, _, _ := s.devices.Role(ctx, deviceID)
	if role != "admin" && rev.SubmittedBy != deviceID {
		return ErrForbidden
	}
	trackID, _, _, err := s.lyrics.Owner(ctx, rev.LyricsID)
	if err != nil {
		return err
	}
	if err := s.revisions.SetStatus(ctx, revisionID, "approved", "restored by "+deviceID); err != nil {
		return err
	}
	return s.makeCurrent(ctx, trackID, rev.LyricsID, *rev, ttmlinfo.Info{}, nil)
}

// Moderate approves or rejects a pending revision (admin devices only).
func (s *IngestService) Moderate(ctx context.Context, revisionID, deviceID string, approve bool) error {
	role, _, _ := s.devices.Role(ctx, deviceID)
	if role != "admin" {
		return ErrForbidden
	}
	rev, err := s.revisions.Get(ctx, revisionID)
	if err != nil {
		return err
	}
	if !approve {
		return s.revisions.SetStatus(ctx, revisionID, "rejected", "rejected by "+deviceID)
	}
	trackID, _, _, err := s.lyrics.Owner(ctx, rev.LyricsID)
	if err != nil {
		return err
	}
	if err := s.revisions.SetStatus(ctx, revisionID, "approved", "approved by "+deviceID); err != nil {
		return err
	}
	_ = s.devices.CountApproved(ctx, rev.SubmittedBy)
	return s.makeCurrent(ctx, trackID, rev.LyricsID, *rev, ttmlinfo.Info{}, nil)
}

// syncSearchIndex is a best-effort, synchronous partial update to Meilisearch
// (see docs/ARCHITECTURE.md §1b) - a failure here is logged, never returned
// to the client, since the Postgres write already succeeded.
func (s *IngestService) syncSearchIndex(ctx context.Context, trackID string, wordSynced, lineSynced bool) {
	if err := s.meili.MarkLyrics(ctx, trackID, wordSynced, lineSynced); err != nil {
		slog.Warn("failed to sync track to meilisearch (will be caught by reconciliation)", "error", err, "track_id", trackID)
	}
}
