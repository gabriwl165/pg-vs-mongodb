package postgres

import (
	"context"
	_ "embed"
	"errors"

	"github.com/gabriwl165/pg-vs-mongodb/internal/items"
	"github.com/gabriwl165/pg-vs-mongodb/internal/telemetry"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed 001_items.sql
var schema string

type Repository struct{ pool *pgxpool.Pool }

var _ items.Repository = (*Repository)(nil)

func Open(ctx context.Context, dsn string) (*Repository, error) {
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	if err := telemetry.CheckConnection(ctx, "postgresql", pool.Ping); err != nil {
		pool.Close()
		return nil, err
	}
	// A transaction-scoped advisory lock serializes concurrent schema bootstrap.
	err = pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "SELECT pg_advisory_xact_lock(39928001)"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, schema)
		return err
	})
	if err != nil {
		pool.Close()
		return nil, err
	}
	return &Repository{pool: pool}, nil
}

func (r *Repository) Close()                         { r.pool.Close() }
func (r *Repository) Ping(ctx context.Context) error { return r.pool.Ping(ctx) }

const columns = "id, name, description, created_at, updated_at"

func scan(row pgx.Row) (items.Item, error) {
	var item items.Item
	err := row.Scan(&item.ID, &item.Name, &item.Description, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return items.Item{}, items.ErrNotFound
	}
	item.CreatedAt = item.CreatedAt.UTC()
	item.UpdatedAt = item.UpdatedAt.UTC()
	return item, err
}

func (r *Repository) Create(ctx context.Context, fields items.Fields) (items.Item, error) {
	item := items.New(fields)
	_, err := r.pool.Exec(ctx, "INSERT INTO items ("+columns+") VALUES ($1,$2,$3,$4,$5)", item.ID, item.Name, item.Description, item.CreatedAt, item.UpdatedAt)
	return item, err
}

func (r *Repository) Get(ctx context.Context, id string) (items.Item, error) {
	return scan(r.pool.QueryRow(ctx, "SELECT "+columns+" FROM items WHERE id=$1", id))
}

func (r *Repository) List(ctx context.Context, after string, limit int) ([]items.Item, error) {
	rows, err := r.pool.Query(ctx, "SELECT "+columns+" FROM items WHERE id > $1 ORDER BY id LIMIT $2", after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]items.Item, 0)
	for rows.Next() {
		item, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (r *Repository) Update(ctx context.Context, id string, fields items.Fields) (items.Item, error) {
	return scan(r.pool.QueryRow(ctx, "UPDATE items SET name=$2, description=$3, updated_at=GREATEST(updated_at,$4) WHERE id=$1 RETURNING "+columns, id, fields.Name, fields.Description, items.Timestamp()))
}

func (r *Repository) Delete(ctx context.Context, id string) error {
	result, err := r.pool.Exec(ctx, "DELETE FROM items WHERE id=$1", id)
	if err == nil && result.RowsAffected() == 0 {
		return items.ErrNotFound
	}
	return err
}
