package mongodb

import (
	"context"
	"errors"
	"strings"

	"github.com/gabriwl165/pg-vs-mongodb/internal/items"
	"github.com/gabriwl165/pg-vs-mongodb/internal/telemetry"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
	"go.mongodb.org/mongo-driver/v2/mongo/readpref"
)

type Repository struct {
	client     *mongo.Client
	collection *mongo.Collection
}

var _ items.Repository = (*Repository)(nil)

func Open(ctx context.Context, uri, name string) (*Repository, error) {
	opts, err := clientOptions(uri)
	if err != nil {
		return nil, err
	}
	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, err
	}
	if err := telemetry.CheckConnection(ctx, "mongodb", func(ctx context.Context) error {
		return client.Ping(ctx, readpref.Primary())
	}); err != nil {
		_ = client.Disconnect(context.WithoutCancel(ctx))
		return nil, err
	}
	database := client.Database(name)
	if err := database.CreateCollection(ctx, "items"); err != nil {
		var commandErr mongo.CommandError
		// A previous startup may already have bootstrapped the namespace.
		if !errors.As(err, &commandErr) || commandErr.Code != 48 {
			_ = client.Disconnect(context.WithoutCancel(ctx))
			return nil, err
		}
	}
	return &Repository{client: client, collection: database.Collection("items")}, nil
}

func clientOptions(uri string) (*options.ClientOptions, error) {
	// ApplyURI resolves SRV records synchronously without the startup context.
	// Reject unsupported schemes before handing the URI to the driver.
	if !strings.HasPrefix(uri, "mongodb://") {
		return nil, errors.New("MONGO_URI must use direct mongodb:// endpoints; SRV URIs are not supported")
	}
	opts := options.Client().ApplyURI(uri)
	if err := opts.Validate(); err != nil {
		return nil, err
	}
	if !opts.WriteConcern.Acknowledged() {
		return nil, errors.New("MONGO_URI must use acknowledged writes")
	}
	return opts, nil
}

func (r *Repository) Close(ctx context.Context) error { return r.client.Disconnect(ctx) }
func (r *Repository) Ping(ctx context.Context) error  { return r.client.Ping(ctx, nil) }

func (r *Repository) Create(ctx context.Context, fields items.Fields) (items.Item, error) {
	item := items.New(fields)
	_, err := r.collection.InsertOne(ctx, item)
	return item, err
}

func decode(result *mongo.SingleResult) (items.Item, error) {
	var item items.Item
	err := result.Decode(&item)
	if errors.Is(err, mongo.ErrNoDocuments) {
		return items.Item{}, items.ErrNotFound
	}
	return item, err
}

func (r *Repository) Get(ctx context.Context, id string) (items.Item, error) {
	return decode(r.collection.FindOne(ctx, bson.M{"_id": id}))
}

func (r *Repository) List(ctx context.Context, after string, limit int) ([]items.Item, error) {
	cursor, err := r.collection.Find(ctx, bson.M{"_id": bson.M{"$gt": after}}, options.Find().SetSort(bson.D{{Key: "_id", Value: 1}}).SetLimit(int64(limit)))
	if err != nil {
		return nil, err
	}
	result := make([]items.Item, 0)
	err = cursor.All(ctx, &result)
	return result, err
}

func (r *Repository) Update(ctx context.Context, id string, fields items.Fields) (items.Item, error) {
	update := bson.M{"$set": fields, "$max": bson.M{"updated_at": items.Timestamp()}}
	return decode(r.collection.FindOneAndUpdate(ctx, bson.M{"_id": id}, update, options.FindOneAndUpdate().SetReturnDocument(options.After)))
}

func (r *Repository) Delete(ctx context.Context, id string) error {
	result, err := r.collection.DeleteOne(ctx, bson.M{"_id": id})
	if err == nil && result.DeletedCount == 0 {
		return items.ErrNotFound
	}
	return err
}
