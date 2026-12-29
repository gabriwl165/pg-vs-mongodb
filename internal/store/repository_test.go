package store_test

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/gabriwl165/pg-vs-mongodb/internal/items"
	"github.com/gabriwl165/pg-vs-mongodb/internal/store/mongodb"
	"github.com/gabriwl165/pg-vs-mongodb/internal/store/postgres"
	"github.com/jackc/pgx/v5"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

func TestRepository(t *testing.T) {
	for _, backend := range []struct {
		name string
		open func(*testing.T, context.Context, string) items.Repository
	}{{"postgres", openPostgres}, {"mongodb", openMongo}} {
		t.Run(backend.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
			defer cancel()
			namespace := "it_" + strings.ToLower(rand.Text())
			repo := backend.open(t, ctx, namespace)
			if err := repo.Ping(ctx); err != nil {
				t.Fatal(err)
			}
			assertPage(t, ctx, repo, "", 5, []string{})
			fields := items.Fields{Name: "Notebook ✓", Description: "details"}
			ids := make([]string, 0, 3)
			for i := 0; i < 3; i++ {
				item, err := repo.Create(ctx, fields)
				if err != nil {
					t.Fatal(err)
				}
				got, err := repo.Get(ctx, item.ID)
				if err != nil || got.ID != item.ID || got.Fields != fields || got.CreatedAt.IsZero() ||
					!got.CreatedAt.Equal(item.CreatedAt) || !got.UpdatedAt.Equal(item.UpdatedAt) {
					t.Fatalf("round trip: got %+v, error %v, created %+v", got, err, item)
				}
				ids = append(ids, item.ID)
			}
			slices.Sort(ids)
			assertPage(t, ctx, repo, "", 2, ids[:2])
			assertPage(t, ctx, repo, ids[1], 2, ids[2:])
			assertPage(t, ctx, repo, ids[2], 2, []string{})

			before, err := repo.Get(ctx, ids[0])
			if err != nil {
				t.Fatal(err)
			}
			replacement := items.Fields{Name: "Replacement"}
			updated, err := repo.Update(ctx, ids[0], replacement)
			if err != nil || updated.Fields != replacement || updated.ID != before.ID ||
				!updated.CreatedAt.Equal(before.CreatedAt) || updated.UpdatedAt.Before(before.UpdatedAt) {
				t.Fatalf("update: got %+v, error %v, previous %+v", updated, err, before)
			}
			persisted, err := repo.Get(ctx, ids[0])
			if err != nil || persisted.Fields != replacement {
				t.Fatalf("persisted update: got %+v, error %v", persisted, err)
			}
			if err := repo.Delete(ctx, ids[0]); err != nil {
				t.Fatal(err)
			}
			assertPage(t, ctx, repo, "", 5, ids[1:])
			_, getErr := repo.Get(ctx, ids[0])
			_, updateErr := repo.Update(ctx, ids[0], replacement)
			deleteErr := repo.Delete(ctx, ids[0])
			for op, err := range map[string]error{"get": getErr, "update": updateErr, "delete": deleteErr} {
				if !errors.Is(err, items.ErrNotFound) {
					t.Errorf("%s after deletion: %v", op, err)
				}
			}
		})
	}
}

func assertPage(t *testing.T, ctx context.Context, repo items.Repository, after string, limit int, want []string) {
	t.Helper()
	page, err := repo.List(ctx, after, limit)
	if err != nil {
		t.Fatal(err)
	}
	got := make([]string, 0, len(page))
	for _, item := range page {
		got = append(got, item.ID)
	}
	if page == nil || !slices.Equal(got, want) {
		t.Fatalf("List(%q, %d) = %v, want %v; page must be non-nil", after, limit, got, want)
	}
}

func openPostgres(t *testing.T, ctx context.Context, namespace string) items.Repository {
	t.Helper()
	dsn := os.Getenv("TEST_POSTGRES_DSN")
	if dsn == "" {
		t.Skip("TEST_POSTGRES_DSN is unset")
	}
	target, err := url.Parse(dsn)
	if err != nil || (target.Scheme != "postgres" && target.Scheme != "postgresql") {
		t.Fatal("TEST_POSTGRES_DSN must be a PostgreSQL URL")
	}
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	schema := pgx.Identifier{namespace}.Sanitize()
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		defer conn.Close(cleanup)
		if _, err := conn.Exec(cleanup, "DROP SCHEMA IF EXISTS "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	if _, err := conn.Exec(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	query := target.Query()
	query.Set("search_path", namespace)
	target.RawQuery = query.Encode()
	repo, err := postgres.Open(ctx, target.String())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(repo.Close)
	// Reopening an initialized repository runs the same bootstrap.
	reopened, err := postgres.Open(ctx, target.String())
	if err != nil {
		t.Fatal(err)
	}
	reopened.Close()
	return repo
}

func openMongo(t *testing.T, ctx context.Context, namespace string) items.Repository {
	t.Helper()
	uri := os.Getenv("TEST_MONGO_URI")
	if uri == "" {
		t.Skip("TEST_MONGO_URI is unset")
	}
	client, err := mongo.Connect(options.Client().ApplyURI(uri))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		defer client.Disconnect(cleanup)
		if err := client.Database(namespace).Drop(cleanup); err != nil {
			t.Error(err)
		}
	})
	repo, err := mongodb.Open(ctx, uri, namespace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()
		if err := repo.Close(cleanup); err != nil {
			t.Error(err)
		}
	})
	reopened, err := mongodb.Open(ctx, uri, namespace)
	if err != nil {
		t.Fatal(err)
	}
	if err := reopened.Close(ctx); err != nil {
		t.Fatal(err)
	}
	return repo
}
