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

	"github.com/gabriwl165/pg-vs-mongodb/internal/config"
	"github.com/gabriwl165/pg-vs-mongodb/internal/httpapi"
	"github.com/gabriwl165/pg-vs-mongodb/internal/items"
	"github.com/gabriwl165/pg-vs-mongodb/internal/store/mongodb"
	"github.com/gabriwl165/pg-vs-mongodb/internal/store/postgres"
	"github.com/gabriwl165/pg-vs-mongodb/internal/telemetry"
	"github.com/jackc/pgx/v5/pgconn"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stderr, nil))
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, logger, os.Args[1:]); err != nil {
		logger.Error("items service stopped", "error", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, logger *slog.Logger, args []string) error {
	var backend *string
	flags := flag.NewFlagSet("items", flag.ContinueOnError)
	flags.Func("backend", "database `backend` (postgres or mongodb)", func(value string) error {
		backend = &value
		return nil
	})
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	cfg, err := config.Load(backend)
	if err != nil {
		return err
	}
	startup, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	stopTelemetry, err := telemetry.Setup(startup, cfg.Backend)
	if err != nil {
		return fmt.Errorf("initialize telemetry: %w", err)
	}
	defer func() {
		deadline, done := context.WithTimeout(context.Background(), 8*time.Second)
		defer done()
		if err := stopTelemetry(deadline); err != nil {
			logger.Error("flush telemetry", "error", err)
		}
	}()

	var repo items.Repository
	var system string
	switch cfg.Backend {
	case "postgres":
		db, err := postgres.Open(startup, cfg.PostgresDSN)
		if err != nil {
			var parseError *pgconn.ParseConfigError
			if errors.As(err, &parseError) {
				// Parser errors may retain credentials even after driver redaction.
				return errors.New("initialize PostgreSQL: invalid POSTGRES_DSN")
			}
			return fmt.Errorf("initialize PostgreSQL: %w", err)
		}
		defer db.Close()
		repo, system = db, "postgresql"
	case "mongodb":
		db, err := mongodb.Open(startup, cfg.MongoURI, cfg.MongoDatabase)
		if err != nil {
			return fmt.Errorf("initialize MongoDB: %w", err)
		}
		defer func() {
			deadline, done := context.WithTimeout(context.Background(), 3*time.Second)
			defer done()
			if err := db.Close(deadline); err != nil {
				logger.Error("disconnect from MongoDB", "error", err)
			}
		}()
		repo, system = db, "mongodb"
	}
	cancel()
	observed, err := telemetry.Observe(repo, system)
	if err != nil {
		return err
	}
	handler := httpapi.New(observed, logger)
	server := &http.Server{
		Addr: cfg.Addr, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			deadline, done := context.WithTimeout(r.Context(), 8*time.Second)
			defer done()
			handler.ServeHTTP(w, r.WithContext(deadline))
		}),
	}
	serverErr := make(chan error, 1)
	go func() { serverErr <- server.ListenAndServe() }()
	logger.Info("serving items", "address", cfg.Addr, "backend", cfg.Backend)
	select {
	case err := <-serverErr:
		return err
	case <-ctx.Done():
		deadline, done := context.WithTimeout(context.Background(), 10*time.Second)
		defer done()
		if err := server.Shutdown(deadline); err != nil {
			_ = server.Close()
			return err
		}
		if err := <-serverErr; !errors.Is(err, http.ErrServerClosed) {
			return err
		}
		return nil
	}
}
