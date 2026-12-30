package telemetry

import (
	"context"
	"errors"
	"time"

	"github.com/gabriwl165/pg-vs-mongodb/internal/items"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/metric"
	"go.opentelemetry.io/otel/trace"
)

const databaseScope = "github.com/gabriwl165/pg-vs-mongodb/internal/items"

// CheckConnection traces a startup ping using the caller's deadline.
func CheckConnection(ctx context.Context, system string, ping func(context.Context) error) error {
	ctx, span := otel.Tracer(databaseScope).Start(ctx, "db.connect", trace.WithSpanKind(trace.SpanKindClient),
		trace.WithAttributes(attribute.String("db.system", system), attribute.String("db.system.name", system)))
	defer span.End()

	err := ping(ctx)
	if err != nil {
		span.SetStatus(codes.Error, "database connection failed")
		span.SetAttributes(attribute.String("error.type", "database_error"))
	}
	return err
}

type Repository struct {
	repo     items.Repository
	system   string
	tracer   trace.Tracer
	duration metric.Float64Histogram
}

func Observe(repo items.Repository, system string) (*Repository, error) {
	duration, err := otel.Meter(databaseScope).Float64Histogram("db.client.operation.duration",
		metric.WithUnit("s"),
		metric.WithDescription("Elapsed time around an item repository database call, including driver work."),
		metric.WithExplicitBucketBoundaries(.001, .005, .01, .025, .05, .1, .25, .5, 1, 2.5, 5, 10))
	if err != nil {
		return nil, err
	}
	return &Repository{repo: repo, system: system, tracer: otel.Tracer(databaseScope), duration: duration}, nil
}

func (r *Repository) start(ctx context.Context, operation string) (context.Context, func(error)) {
	started := time.Now()
	attrs := []attribute.KeyValue{
		attribute.String("db.system.name", r.system),
		attribute.String("db.operation.name", operation),
	}
	ctx, span := r.tracer.Start(ctx, operation+" items", trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
	return ctx, func(err error) {
		if err != nil && !errors.Is(err, items.ErrNotFound) {
			span.SetStatus(codes.Error, "database operation failed")
			span.SetAttributes(attribute.String("error.type", "database_error"))
			attrs = append(attrs, attribute.String("error.type", "database_error"))
		}
		r.duration.Record(ctx, time.Since(started).Seconds(), metric.WithAttributes(attrs...))
		span.End()
	}
}

func (r *Repository) Create(ctx context.Context, fields items.Fields) (item items.Item, err error) {
	ctx, end := r.start(ctx, "create")
	defer func() { end(err) }()
	return r.repo.Create(ctx, fields)
}

func (r *Repository) Get(ctx context.Context, id string) (item items.Item, err error) {
	ctx, end := r.start(ctx, "get")
	defer func() { end(err) }()
	return r.repo.Get(ctx, id)
}

func (r *Repository) List(ctx context.Context, after string, limit int) (result []items.Item, err error) {
	ctx, end := r.start(ctx, "list")
	defer func() { end(err) }()
	return r.repo.List(ctx, after, limit)
}

func (r *Repository) Update(ctx context.Context, id string, fields items.Fields) (item items.Item, err error) {
	ctx, end := r.start(ctx, "update")
	defer func() { end(err) }()
	return r.repo.Update(ctx, id, fields)
}

func (r *Repository) Delete(ctx context.Context, id string) (err error) {
	ctx, end := r.start(ctx, "delete")
	defer func() { end(err) }()
	return r.repo.Delete(ctx, id)
}

func (r *Repository) Ping(ctx context.Context) (err error) {
	ctx, end := r.start(ctx, "ping")
	defer func() { end(err) }()
	return r.repo.Ping(ctx)
}
