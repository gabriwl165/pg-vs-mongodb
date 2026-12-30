package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestMainRejectsInvalidPostgresDSN(t *testing.T) {
	if os.Getenv("ITEMS_STARTUP_TEST") == "1" {
		os.Args = os.Args[:1]
		main()
		return
	}
	for _, tt := range []struct {
		name, dsn, marker string
	}{
		{"escaped space", `host=localhost password=prefix\ SPACE_LEAK_MARKER sslmode=invalid`, "SPACE_LEAK_MARKER"},
		{"escaped quote", `host=localhost password='prefix\'QUOTE_LEAK_MARKER' sslmode=invalid`, "QUOTE_LEAK_MARKER"},
		{"escaped backslash", `host=localhost password=prefix\\BACKSLASH_LEAK_MARKER sslmode=invalid`, "BACKSLASH_LEAK_MARKER"},
		{"URL", `postgres://items:URL_LEAK_MARKER@localhost/items?sslmode=invalid`, "URL_LEAK_MARKER"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestMainRejectsInvalidPostgresDSN$")
			cmd.Env = append(os.Environ(), "ITEMS_STARTUP_TEST=1", "OTEL_SDK_DISABLED=true",
				"DB_BACKEND=postgres", "POSTGRES_DSN="+tt.dsn)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			err := cmd.Run()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 {
				t.Fatalf("startup error = %v, want exit code 1; stderr: %s", err, stderr.String())
			}
			if strings.Contains(stderr.String(), tt.marker) {
				t.Fatalf("startup stderr exposed a synthetic credential: %s", stderr.String())
			}
			if !strings.Contains(stderr.String(), "invalid POSTGRES_DSN") {
				t.Fatalf("missing safe configuration diagnostic: %s", stderr.String())
			}
		})
	}
}

func TestRunSelectsBackend(t *testing.T) {
	for _, tt := range []struct {
		name, env, arg, wantError string
	}{
		{"default", "", "", "POSTGRES_DSN is required"},
		{"environment", "mongodb", "", "MONGO_URI is required"},
		{"invalid environment", "sqlite", "", "DB_BACKEND must be postgres or mongodb"},
		{"flag selects PostgreSQL", "mongodb", "--backend=postgres", "POSTGRES_DSN is required"},
		{"flag selects MongoDB", "postgres", "--backend=mongodb", "MONGO_URI is required"},
		{"flag overrides invalid environment", "sqlite", "--backend=mongodb", "MONGO_URI is required"},
		{"invalid flag", "postgres", "--backend=sqlite", "--backend must be postgres or mongodb"},
		{"empty flag", "postgres", "--backend=", "--backend must be postgres or mongodb"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("DB_BACKEND", tt.env)
			t.Setenv("POSTGRES_DSN", "")
			t.Setenv("MONGO_URI", "")
			var args []string
			if tt.arg != "" {
				args = append(args, tt.arg)
			}
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))
			if err := run(t.Context(), logger, args); err == nil || err.Error() != tt.wantError {
				t.Fatalf("run error = %v, want %q", err, tt.wantError)
			}
		})
	}
}
