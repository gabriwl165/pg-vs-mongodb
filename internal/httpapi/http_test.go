package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gabriwl165/pg-vs-mongodb/internal/items"
)

const knownID = "0123456789abcdef0123456789abcdef"

type stub struct {
	items.Repository
	item       items.Item
	err        error
	listCalls  int
	writeCalls int
}

func (s *stub) Create(_ context.Context, fields items.Fields) (items.Item, error) {
	s.writeCalls++
	s.item.Fields = fields
	return s.item, s.err
}
func (s *stub) List(_ context.Context, after string, limit int) ([]items.Item, error) {
	s.listCalls++
	if after == knownID {
		return nil, s.err
	}
	return []items.Item{s.item, {ID: "f" + knownID[1:]}}, s.err
}
func (s *stub) Get(context.Context, string) (items.Item, error) { return s.item, s.err }
func (s *stub) Update(_ context.Context, _ string, fields items.Fields) (items.Item, error) {
	s.writeCalls++
	s.item.Fields = fields
	return s.item, s.err
}

func TestPaginationValidation(t *testing.T) {
	for _, tt := range []struct {
		query  string
		status int
	}{
		{"", 200},
		{"?limit=1", 200},
		{"?after=" + knownID, 200},
		{"?limit=%ZZ", 400},
		{"?after=%ZZ", 400},
		{"?%ZZ=value", 400},
		{"?limit=1;after=" + knownID, 400},
		{"?limit=", 400},
		{"?limit", 400},
		{"?after=", 400},
		{"?after", 400},
	} {
		t.Run(tt.query, func(t *testing.T) {
			repo := &stub{item: items.Item{ID: knownID}}
			response := httptest.NewRecorder()
			New(repo, slog.New(slog.NewTextHandler(io.Discard, nil))).ServeHTTP(response,
				httptest.NewRequest("GET", "/items"+tt.query, nil))
			if response.Code != tt.status {
				t.Fatalf("HTTP %d %s, want %d", response.Code, response.Body, tt.status)
			}
			wantCalls := 0
			if tt.status == 200 {
				wantCalls = 1
			}
			if repo.listCalls != wantCalls {
				t.Fatalf("List called %d times, want %d", repo.listCalls, wantCalls)
			}
		})
	}
}

func TestJSONMemberValidation(t *testing.T) {
	for _, method := range []string{"POST", "PUT"} {
		for _, tt := range []struct {
			name, body string
			valid      bool
		}{
			{"lowercase", `{"name":"Notebook","description":"A5"}`, true},
			{"optional description", `{"name":"Notebook"}`, true},
			{"null description", `{"name":"Notebook","description":null}`, true},
			{"escaped member", `{"\u006eame":"Notebook"}`, true},
			{"capitalized name", `{"Name":"Notebook"}`, false},
			{"capitalized description", `{"name":"Notebook","Description":"A5"}`, false},
			{"uppercase name", `{"NAME":"Notebook"}`, false},
			{"duplicate name", `{"name":"First","name":"Second"}`, false},
			{"duplicate description", `{"name":"Notebook","description":"A5","description":"A4"}`, false},
			{"escaped duplicate", `{"name":"First","\u006eame":"Second"}`, false},
			{"unknown member", `{"name":"Notebook","color":"red"}`, false},
			{"top level null", `null`, false},
			{"top level array", `[]`, false},
			{"trailing value", `{"name":"Notebook"} {}`, false},
			{"incomplete object", `{"name":"Notebook"`, false},
			{"wrong value type", `{"name":"Notebook","description":42}`, false},
		} {
			t.Run(method+"/"+tt.name, func(t *testing.T) {
				repo := &stub{item: items.Item{ID: knownID}}
				path := "/items"
				if method == "PUT" {
					path += "/" + knownID
				}
				request := httptest.NewRequest(method, path, strings.NewReader(tt.body))
				request.Header.Set("Content-Type", "application/json")
				response := httptest.NewRecorder()
				New(repo, slog.New(slog.NewTextHandler(io.Discard, nil))).ServeHTTP(response, request)
				wantStatus, wantWrites := 400, 0
				if tt.valid {
					wantStatus, wantWrites = 200, 1
					if method == "POST" {
						wantStatus = 201
					}
				}
				if response.Code != wantStatus || repo.writeCalls != wantWrites {
					t.Fatalf("HTTP %d, writes %d: %s; want HTTP %d, writes %d",
						response.Code, repo.writeCalls, response.Body, wantStatus, wantWrites)
				}
			})
		}
	}
}
func (s *stub) Delete(context.Context, string) error { return s.err }
func (s *stub) Ping(context.Context) error           { return s.err }

func TestHTTPContract(t *testing.T) {
	tests := []struct {
		name, method, path, body, contentType string
		repoError                             error
		status                                int
		want                                  string
	}{
		{name: "create", method: "POST", path: "/items", body: `{"name":"  Notebook  "}`, contentType: "application/json", status: 201, want: `"name":"Notebook"`},
		{name: "get", method: "GET", path: "/items/" + knownID, status: 200, want: knownID},
		{name: "replace", method: "PUT", path: "/items/" + knownID, body: `{"name":"New","description":"Replacement"}`, contentType: "application/json", status: 200, want: `"description":"Replacement"`},
		{name: "delete", method: "DELETE", path: "/items/" + knownID, status: 204},
		{name: "paginate", method: "GET", path: "/items?limit=1", status: 200, want: `"next_cursor":"` + knownID + `"`},
		{name: "empty page", method: "GET", path: "/items?after=" + knownID, status: 200, want: `"items":[]`},
		{name: "unknown item", method: "GET", path: "/items/" + knownID, repoError: items.ErrNotFound, status: 404, want: "item not found"},
		{name: "unknown item update", method: "PUT", path: "/items/" + knownID, body: `{"name":"New"}`, contentType: "application/json", repoError: items.ErrNotFound, status: 404, want: "item not found"},
		{name: "unknown item delete", method: "DELETE", path: "/items/" + knownID, repoError: items.ErrNotFound, status: 404, want: "item not found"},
		{name: "bad ID", method: "DELETE", path: "/items/no", status: 400, want: "invalid item ID"},
		{name: "bad cursor", method: "GET", path: "/items?after=bad", status: 400, want: "invalid cursor"},
		{name: "bad limit", method: "GET", path: "/items?limit=101", status: 400, want: "limit must"},
		{name: "unknown field", method: "POST", path: "/items", body: `{"name":"Item","color":"red"}`, contentType: "application/json", status: 400, want: "one JSON item object"},
		{name: "missing name", method: "POST", path: "/items", body: `{"description":"Item"}`, contentType: "application/json", status: 400, want: "name must"},
		{name: "NUL rejected", method: "POST", path: "/items", body: `{"name":"Item","description":"x\u0000y"}`, contentType: "application/json", status: 400, want: "no NUL"},
		{name: "trailing object", method: "POST", path: "/items", body: `{"name":"Item"}{}`, contentType: "application/json", status: 400, want: "one JSON item object"},
		{name: "over cap", method: "POST", path: "/items", body: `{"name":"` + strings.Repeat("x", maxBody) + `"}`, contentType: "application/json", status: 413, want: "body exceeds"},
		{name: "wrong content type", method: "POST", path: "/items", body: `{"name":"Item"}`, contentType: "text/plain", status: 415, want: "Content-Type"},
		{name: "unsupported method", method: "PATCH", path: "/items/" + knownID, status: 405},
		{name: "database error", method: "GET", path: "/items/" + knownID, repoError: errors.New("secret"), status: 500, want: "database operation failed"},
		{name: "ready", method: "GET", path: "/readyz", status: 204},
		{name: "unready", method: "GET", path: "/readyz", repoError: errors.New("offline"), status: 503, want: "database unavailable"},
		{name: "live", method: "GET", path: "/healthz", repoError: errors.New("offline"), status: 204},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			repo := &stub{item: items.Item{ID: knownID}, err: tt.repoError}
			request := httptest.NewRequest(tt.method, tt.path, strings.NewReader(tt.body))
			if tt.contentType != "" {
				request.Header.Set("Content-Type", tt.contentType)
			}
			response := httptest.NewRecorder()
			New(repo, slog.New(slog.NewTextHandler(io.Discard, nil))).ServeHTTP(response, request)
			if response.Code != tt.status || !strings.Contains(response.Body.String(), tt.want) {
				t.Fatalf("got HTTP %d %s, want HTTP %d containing %q", response.Code, response.Body, tt.status, tt.want)
			}
			if tt.want != "" && (!json.Valid(response.Body.Bytes()) || response.Header().Get("Content-Type") != "application/json") {
				t.Fatal("expected JSON response")
			}
			if tt.status == 201 && response.Header().Get("Location") != "/items/"+knownID {
				t.Fatal("missing item Location")
			}
			if tt.status == 204 && response.Body.Len() != 0 {
				t.Fatal("204 response had a body")
			}
			if strings.Contains(response.Body.String(), "secret") {
				t.Fatal("leaked database error")
			}
		})
	}
}
