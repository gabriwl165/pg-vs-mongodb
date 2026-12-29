package mongodb

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
)

func TestOpenRejectsUnacknowledgedWrites(t *testing.T) {
	for _, query := range []string{"w=0", "w=0&journal=false", "w=%30"} {
		t.Run(query, func(t *testing.T) {
			// An invalid write concern must be rejected before attempting bootstrap,
			// even when the startup context is already canceled.
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			repo, err := Open(ctx, "mongodb://127.0.0.1:1/?"+query, "items")
			if repo != nil || err == nil || err.Error() != "MONGO_URI must use acknowledged writes" {
				t.Fatalf("Open returned %v, %v; want unacknowledged write rejection", repo, err)
			}
		})
	}
}

func TestClientOptionsPreserveAcknowledgedWriteConcern(t *testing.T) {
	for _, tt := range []struct {
		query   string
		w       any
		journal *bool
	}{
		{"", nil, nil},
		{"w=1", 1, nil},
		{"w=2", 2, nil},
		{"w=majority", "majority", nil},
		{"w=customTag", "customTag", nil},
		{"w=majority&journal=true", "majority", boolPointer(true)},
		{"w=1&journal=false", 1, boolPointer(false)},
	} {
		t.Run(tt.query, func(t *testing.T) {
			opts, err := clientOptions("mongodb://127.0.0.1:27017/?retryWrites=false&" + tt.query)
			if err != nil {
				t.Fatal(err)
			}
			if !opts.WriteConcern.Acknowledged() {
				t.Fatal("acknowledged write concern was lost")
			}
			if tt.w == nil {
				if opts.WriteConcern != nil {
					t.Fatalf("default write concern was overridden: %+v", opts.WriteConcern)
				}
			} else if opts.WriteConcern == nil || opts.WriteConcern.W != tt.w {
				t.Fatalf("write concern = %+v, want w=%v", opts.WriteConcern, tt.w)
			}
			if tt.journal != nil && (opts.WriteConcern.Journal == nil || *opts.WriteConcern.Journal != *tt.journal) {
				t.Fatalf("journal option was overridden: %+v", opts.WriteConcern)
			}
			if opts.RetryWrites == nil || *opts.RetryWrites {
				t.Fatal("unrelated retryWrites option was overridden")
			}
		})
	}
}

func boolPointer(value bool) *bool { return &value }

func TestOpenRejectsUnsupportedURIsBeforeDNS(t *testing.T) {
	var lookups atomic.Int64
	original := net.DefaultResolver
	net.DefaultResolver = &net.Resolver{
		PreferGo: true,
		Dial: func(context.Context, string, string) (net.Conn, error) {
			lookups.Add(1)
			return nil, errors.New("unexpected DNS lookup")
		},
	}
	t.Cleanup(func() { net.DefaultResolver = original })
	for _, uri := range []string{
		"mongodb+srv://cluster.invalid/items",
		"mongodb+srv://user:synthetic-password@cluster.invalid/items",
		"http://localhost:27017",
		"localhost:27017",
		"",
	} {
		t.Run(uri, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			repo, err := Open(ctx, uri, "items")
			if repo != nil || err == nil || err.Error() != "MONGO_URI must use direct mongodb:// endpoints; SRV URIs are not supported" {
				t.Fatalf("Open returned %v, %v; want unsupported URI rejection", repo, err)
			}
		})
	}
	if got := lookups.Load(); got != 0 {
		t.Fatalf("unsupported URIs triggered %d DNS lookups", got)
	}
}

func TestClientOptionsAcceptDirectEndpoints(t *testing.T) {
	for _, uri := range []string{
		"mongodb://127.0.0.1:27017/items",
		"mongodb://localhost:27017,localhost:27018/items?replicaSet=rs0",
		"mongodb://user:password@localhost:27017/items?authSource=admin&tls=true",
	} {
		t.Run(uri, func(t *testing.T) {
			if _, err := clientOptions(uri); err != nil {
				t.Fatalf("direct endpoint rejected: %v", err)
			}
		})
	}
}
