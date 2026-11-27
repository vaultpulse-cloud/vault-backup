package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/kamilczarnecki/cloudbackup/internal/api"
	"github.com/kamilczarnecki/cloudbackup/internal/config"
	"github.com/kamilczarnecki/cloudbackup/internal/db"
	"github.com/kamilczarnecki/cloudbackup/internal/githubbackup"
	"github.com/kamilczarnecki/cloudbackup/internal/secure"
)

func main() {
	cfg := config.Load()
	if err := cfg.Validate(); err != nil {
		log.Fatalf("Configuration error: %v", err)
	}

	// Must be initialized before db.Init, since credential encryption for
	// CloudAccount rows (and the startup re-encryption sweep) depends on it.
	if err := secure.Init(cfg.CredentialsEncryptionKey); err != nil {
		log.Fatalf("Credential encryption initialization failed: %v", err)
	}

	// Initialize Postgres via GORM
	database, err := db.Init(cfg.DatabaseURL)
	if err != nil {
		log.Fatalf("Database connection failed: %v", err)
	}

	server := api.NewServer(database, cfg)
	router := api.NewRouter(server)
	handler := withStaticFiles(router, os.Getenv("PUBLIC_DIR"))

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	worker := githubbackup.New(database, cfg.GitHubAppID, cfg.GitHubAppPrivateKey)
	workerStopped := make(chan struct{})
	go func() {
		worker.StartWorker(ctx)
		close(workerStopped)
	}()

	addr := fmt.Sprintf(":%s", cfg.Port)
	log.Printf("Vault Backup server listening on :%s", cfg.Port)
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := httpServer.Shutdown(shutdownCtx); err != nil {
			log.Printf("HTTP server shutdown failed: %v", err)
		}
	}()
	if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		stop()
		<-workerStopped
		log.Fatalf("Server failed: %v", err)
	}
	stop()
	<-workerStopped
}

func withStaticFiles(apiHandler http.Handler, publicDir string) http.Handler {
	if publicDir == "" {
		return apiHandler
	}
	static := http.FileServer(http.Dir(publicDir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api" || strings.HasPrefix(r.URL.Path, "/api/") {
			apiHandler.ServeHTTP(w, r)
			return
		}
		static.ServeHTTP(w, r)
	})
}
