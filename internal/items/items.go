package items

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"time"
)

var ErrNotFound = errors.New("item not found")

type Fields struct {
	Name        string `json:"name" bson:"name"`
	Description string `json:"description" bson:"description"`
}

type Item struct {
	ID        string `json:"id" bson:"_id"`
	Fields    `bson:",inline"`
	CreatedAt time.Time `json:"created_at" bson:"created_at"`
	UpdatedAt time.Time `json:"updated_at" bson:"updated_at"`
}

type Repository interface {
	Create(context.Context, Fields) (Item, error)
	Get(context.Context, string) (Item, error)
	List(ctx context.Context, after string, limit int) ([]Item, error)
	Update(context.Context, string, Fields) (Item, error)
	Delete(context.Context, string) error
	Ping(context.Context) error
}

func New(fields Fields) Item {
	var bytes [16]byte
	rand.Read(bytes[:])
	now := Timestamp()
	return Item{ID: hex.EncodeToString(bytes[:]), Fields: fields, CreatedAt: now, UpdatedAt: now}
}

func Timestamp() time.Time {
	// BSON datetime has millisecond precision.
	return time.Now().UTC().Truncate(time.Millisecond)
}
