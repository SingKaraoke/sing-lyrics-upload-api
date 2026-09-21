package main

import (
	"context"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/SingKaraoke/sing-lyrics-pkg/auth"
	"github.com/SingKaraoke/sing-lyrics-pkg/config"
	"github.com/SingKaraoke/sing-lyrics-pkg/db"
	"github.com/SingKaraoke/sing-lyrics-pkg/objectstorage"
	"github.com/SingKaraoke/sing-lyrics-pkg/search"
	"github.com/SingKaraoke/sing-lyrics-upload-api/internal/handler"
	"github.com/SingKaraoke/sing-lyrics-upload-api/internal/middleware"
	"github.com/SingKaraoke/sing-lyrics-upload-api/internal/repository"
	"github.com/SingKaraoke/sing-lyrics-upload-api/internal/service"
)

func main() {
	if err := run(); err != nil {
		slog.Error("fatal", "error", err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	cfg, err := config.Load()
	if err != nil {
		return err
	}

	pool, err := db.NewPool(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()

	writeAccount := cfg.R2Accounts[cfg.R2WriteAccount] // presence already validated by config.Load
	r2, err := objectstorage.NewR2Client(writeAccount.Endpoint(), writeAccount.AccessKeyID, writeAccount.SecretAccessKey, writeAccount.Bucket)
	if err != nil {
		return err
	}
	if err := r2.CheckAccess(ctx); err != nil {
		return err // fail fast at startup, not on every upload (see docs/ARCHITECTURE.md §10)
	}

	meili := search.NewClient(cfg.MeiliURL, cfg.MeiliKey)

	devices := auth.NewDeviceStore(pool)
	nonces := auth.NewNonceStore(cfg.SignatureMaxSkew)

	trackRepo := repository.NewTrackRepository(pool)
	lyricsRepo := repository.NewLyricsRepository(pool)
	revisionRepo := repository.NewRevisionRepository(pool)

	ingestSvc := service.NewIngestService(trackRepo, lyricsRepo, revisionRepo, r2, cfg.R2WriteAccount, meili)
	uploadHandler := handler.NewUploadHandler(ingestSvc)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("POST /v1/lyrics/{isrc}", uploadHandler.Upload)

	sigVerify := middleware.NewSignatureVerifier(devices, nonces, cfg.SignatureMaxSkew)
	rateLimit := middleware.NewRateLimit(5, 20) // 5 req/s sustained, burst 20, per device/IP
	bodyLimit := middleware.BodyLimit(cfg.MaxUploadBytes)

	var h http.Handler = mux
	h = sigVerify.Middleware(h)
	h = bodyLimit(h)
	h = rateLimit.Middleware(h)
	h = middleware.Logging(h)

	srv := &http.Server{
		Addr:         cfg.HTTPAddr,
		Handler:      h,
		ReadTimeout:  10 * time.Second,
		WriteTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()

	slog.Info("upload-api listening", "addr", cfg.HTTPAddr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		return err
	}
	return nil
}
