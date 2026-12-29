package httpapi

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gabriwl165/pg-vs-mongodb/internal/items"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel/trace"
)

const (
	maxBody    = 32 << 10
	collection = "/items"
	entry      = "/items/{id}"
)

type handler struct {
	repo   items.Repository
	logger *slog.Logger
}

func New(repo items.Repository, logger *slog.Logger) http.Handler {
	h := handler{repo: repo, logger: logger}
	mux := http.NewServeMux()
	register := func(method, path string, fn http.HandlerFunc) {
		mux.HandleFunc(method+" "+path, fn)
	}
	register("GET", "/healthz", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusNoContent) })
	register("GET", "/readyz", h.ready)
	register("POST", collection, h.create)
	register("GET", collection, h.list)
	register("GET", entry, h.get)
	register("PUT", entry, h.update)
	register("DELETE", entry, h.delete)
	return otelhttp.NewHandler(otelhttp.RouteMiddleware(mux), "items HTTP", otelhttp.WithRouteTracking())
}

func (h handler) ready(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), time.Second)
	defer cancel()
	if err := h.repo.Ping(ctx); err != nil {
		problem(w, http.StatusServiceUnavailable, "database unavailable")
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h handler) create(w http.ResponseWriter, r *http.Request) {
	fields, ok := decode(w, r)
	if !ok {
		return
	}
	item, err := h.repo.Create(r.Context(), fields)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	w.Header().Set("Location", collection+"/"+item.ID)
	reply(w, http.StatusCreated, item)
}

func (h handler) list(w http.ResponseWriter, r *http.Request) {
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		problem(w, http.StatusBadRequest, "invalid query parameters")
		return
	}
	after := query.Get("after")
	limit := 20
	if query.Has("limit") {
		value, err := strconv.Atoi(query.Get("limit"))
		if err != nil || value < 1 || value > 100 {
			problem(w, http.StatusBadRequest, "limit must be an integer from 1 to 100")
			return
		}
		limit = value
	}
	if query.Has("after") && !validID(after) {
		problem(w, http.StatusBadRequest, "invalid cursor")
		return
	}
	result, err := h.repo.List(r.Context(), after, limit+1)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	response := struct {
		Items []items.Item `json:"items"`
		Next  string       `json:"next_cursor,omitempty"`
	}{Items: result}
	if result == nil {
		response.Items = []items.Item{}
	}
	if len(result) > limit {
		response.Items = result[:limit]
		response.Next = result[limit-1].ID
	}
	reply(w, http.StatusOK, response)
}

func (h handler) get(w http.ResponseWriter, r *http.Request) {
	id, ok := itemID(w, r)
	if !ok {
		return
	}
	item, err := h.repo.Get(r.Context(), id)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, item)
}

func (h handler) update(w http.ResponseWriter, r *http.Request) {
	id, ok := itemID(w, r)
	if !ok {
		return
	}
	fields, ok := decode(w, r)
	if !ok {
		return
	}
	item, err := h.repo.Update(r.Context(), id, fields)
	if err != nil {
		h.fail(w, r, err)
		return
	}
	reply(w, http.StatusOK, item)
}

func (h handler) delete(w http.ResponseWriter, r *http.Request) {
	id, ok := itemID(w, r)
	if !ok {
		return
	}
	if err := h.repo.Delete(r.Context(), id); err != nil {
		h.fail(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h handler) fail(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, items.ErrNotFound) {
		problem(w, http.StatusNotFound, "item not found")
		return
	}
	// Driver errors can carry connection information or data values.
	h.logger.ErrorContext(r.Context(), "item operation failed", "method", r.Method, "route", r.Pattern,
		"trace_id", trace.SpanContextFromContext(r.Context()).TraceID().String())
	problem(w, http.StatusInternalServerError, "database operation failed")
}

func decode(w http.ResponseWriter, r *http.Request) (items.Fields, bool) {
	var fields items.Fields
	mediaType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "application/json" {
		problem(w, http.StatusUnsupportedMediaType, "Content-Type must be application/json")
		return fields, false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	body, err := readFields(decoder)
	if err == nil {
		if extra := decoder.Decode(new(any)); extra != io.EOF {
			if extra == nil {
				extra = errors.New("multiple JSON values")
			}
			err = extra
		}
	}
	var tooLarge *http.MaxBytesError
	switch {
	case errors.As(err, &tooLarge):
		problem(w, http.StatusRequestEntityTooLarge, "body exceeds 32 KiB")
	case err != nil || body == nil:
		problem(w, http.StatusBadRequest, "body must be one JSON item object")
	default:
		body.Name = strings.TrimSpace(body.Name)
		switch {
		case body.Name == "" || utf8.RuneCountInString(body.Name) > 100 || strings.ContainsRune(body.Name, 0):
			problem(w, http.StatusBadRequest, "name must contain 1 to 100 characters and no NUL")
		case utf8.RuneCountInString(body.Description) > 1000 || strings.ContainsRune(body.Description, 0):
			problem(w, http.StatusBadRequest, "description must contain at most 1000 characters and no NUL")
		default:
			return *body, true
		}
	}
	return fields, false
}

func readFields(decoder *json.Decoder) (*items.Fields, error) {
	opening, err := decoder.Token()
	if err != nil {
		return nil, err
	}
	if opening != json.Delim('{') {
		return nil, errors.New("expected JSON object")
	}
	var fields items.Fields
	seen := make(map[string]bool, 2)
	for decoder.More() {
		member, err := decoder.Token()
		if err != nil {
			return nil, err
		}
		key, ok := member.(string)
		if !ok || seen[key] {
			return nil, errors.New("invalid or duplicate JSON member")
		}
		seen[key] = true
		// Decode member values individually to enforce literal schema names.
		switch key {
		case "name":
			err = decoder.Decode(&fields.Name)
		case "description":
			err = decoder.Decode(&fields.Description)
		default:
			return nil, errors.New("unknown JSON member")
		}
		if err != nil {
			return nil, err
		}
	}
	if _, err := decoder.Token(); err != nil {
		return nil, err
	}
	return &fields, nil
}

func validID(id string) bool {
	if len(id) != 32 || strings.ToLower(id) != id {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil
}

func itemID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if !validID(id) {
		problem(w, http.StatusBadRequest, "invalid item ID")
		return "", false
	}
	return id, true
}

func problem(w http.ResponseWriter, status int, message string) {
	reply(w, status, map[string]string{"error": message})
}

func reply(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
