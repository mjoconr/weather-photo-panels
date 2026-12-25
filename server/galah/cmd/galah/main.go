// Command galah is the family photo-frame backend: a read-only WhatsApp listener,
// photo renderer and small HTTP API for the 10.1" ESP32-P4 frame.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/mjoconr/galah/internal/config"
	"github.com/mjoconr/galah/internal/photos"
	"github.com/mjoconr/galah/internal/store"
	"github.com/mjoconr/galah/internal/web"
	"github.com/mjoconr/galah/internal/whatsapp"
)

// version is overridden with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println("galah", version)
		return
	}
	if err := run(); err != nil {
		log.Fatalf("galah: %v", err)
	}
}

func run() error {
	cfg, err := config.Load()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	st, err := store.Open(filepath.Join(cfg.DataDir, "galah.db"))
	if err != nil {
		return err
	}
	defer st.Close()
	if err := st.EnsureDefaults(ctx); err != nil {
		return err
	}
	ing, err := photos.NewIngestor(st, cfg.DataDir)
	if err == nil {
		if loc, lerr := time.LoadLocation(cfg.Timezone); lerr == nil {
			ing.Loc = loc
		}
	}
	if err != nil {
		return err
	}

	// Fingerprint photos stored before duplicate detection existed, quietly in the background.
	go ing.BackfillSignatures(ctx, slog.Default())

	srv := &web.Server{Store: st, Ingest: ing, Timezone: cfg.Timezone, Logf: log.Printf,
		HealthToken: cfg.HealthToken, Version: version, Started: time.Now(), DataDir: cfg.DataDir}
	if cfg.HealthToken == "" {
		log.Printf("GALAH_HEALTH_TOKEN not set: /healthz answers only direct requests from this machine (loopback)")
	}
	if cfg.WhatsApp {
		wa, err := whatsapp.New(ctx, whatsapp.Options{
			DBPath: filepath.Join(cfg.DataDir, "whatsapp.db"), VideoDir: filepath.Join(cfg.DataDir, "videos"), LogLevel: cfg.WALogLvl, Logf: log.Printf,
		}, st, ing)
		if err != nil {
			return err
		}
		defer wa.Close()
		if err := wa.Start(ctx); err != nil {
			log.Printf("whatsapp start: %v (continuing; pair from /admin)", err)
		}
		srv.WA = wa
	} else {
		log.Printf("WhatsApp listener disabled (GALAH_WHATSAPP=off)")
	}
	if _, err := web.New(srv); err != nil {
		return err
	}

	hs := &http.Server{
		Addr:              cfg.Listen,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       2 * time.Minute, // manual uploads
		WriteTimeout:      2 * time.Minute,
		IdleTimeout:       2 * time.Minute,
	}
	errc := make(chan error, 1)
	go func() { errc <- hs.ListenAndServe() }()
	log.Printf("galah %s listening on %s (data %s)", version, cfg.Listen, cfg.DataDir)

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := hs.Shutdown(shutCtx); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
