package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"dumbdrop/internal/config"
	"dumbdrop/internal/server"
	"dumbdrop/internal/upload"
)

func main() {
	healthcheck := flag.Bool("healthcheck", false, "run HTTP healthcheck against local server and exit")
	flag.Parse()

	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintf(os.Stderr, "config error: %v\n", err)
		os.Exit(1)
	}

	if *healthcheck {
		os.Exit(runHealthcheck(cfg.Port))
	}

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	mgr, err := upload.NewManager(cfg, logger)
	if err != nil {
		logger.Error("failed to initialize upload manager", "err", err)
		os.Exit(1)
	}
	defer mgr.Close()

	srv, err := server.New(cfg, mgr, logger)
	if err != nil {
		logger.Error("failed to initialize server", "err", err)
		os.Exit(1)
	}

	httpServer := &http.Server{
		Addr:              fmt.Sprintf(":%d", cfg.Port),
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	// Periodic background cleanup for abandoned .part files and rate-limit buckets.
	go func() {
		ticker := time.NewTicker(15 * time.Minute)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				mgr.CleanupStale(2 * time.Hour)
				srv.CleanupMaintenance()
			}
		}
	}()

	// Optional TTL-based auto-cleanup for uploaded files (disabled by default).
	if cfg.AutoCleanupEnabled && cfg.AutoCleanupAfter > 0 {
		go func() {
			mgr.CleanupExpiredFiles()
			ticker := time.NewTicker(cfg.AutoCleanupInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					mgr.CleanupExpiredFiles()
				}
			}
		}()
	}

	errCh := make(chan error, 1)
	go func() {
		logger.Info("DumbDrop started",
			"version", server.Version,
			"port", cfg.Port,
			"upload_dir", cfg.UploadDir,
			"max_file_size_mb", cfg.MaxFileSizeMB,
			"pin_enabled", cfg.PIN != "",
			"auto_cleanup_enabled", cfg.AutoCleanupEnabled,
			"auto_cleanup_after", cfg.AutoCleanupAfter.String(),
		)
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
		close(errCh)
	}()

	select {
	case err := <-errCh:
		if err != nil {
			logger.Error("server exited with error", "err", err)
			os.Exit(1)
		}
	case <-ctx.Done():
		logger.Info("shutting down gracefully...")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			logger.Error("graceful shutdown failed", "err", err)
		}
	}
}

func runHealthcheck(port int) int {
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
	if err != nil {
		return 1
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusOK {
		return 0
	}
	return 1
}
