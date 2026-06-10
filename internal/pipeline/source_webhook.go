package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"sync"
)

// WebhookSource is the webhook receiver from elo_pipelines.md §4: an
// http.Handler that accumulates posted JSON events into a bounded buffer.
// Fetch drains the buffer — each engine pass consumes what arrived since the
// previous pass. Usable directly with httptest in tests.
type WebhookSource struct {
	// Limit bounds the buffer; 0 means DefaultWebhookBuffer. Posts beyond the
	// limit are rejected with 429 so the producer sees the backpressure.
	Limit int

	mu  sync.Mutex
	buf []map[string]any
}

// DefaultWebhookBuffer is the buffer bound when Limit is 0.
const DefaultWebhookBuffer = 1024

// ServeHTTP accepts POSTed JSON: either one object or an array of objects.
func (s *WebhookSource) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "webhook source accepts POST only", http.StatusMethodNotAllowed)
		return
	}
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read body: "+err.Error(), http.StatusBadRequest)
		return
	}
	rows, err := decodeWebhookBody(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	limit := s.Limit
	if limit <= 0 {
		limit = DefaultWebhookBuffer
	}
	if len(s.buf)+len(rows) > limit {
		http.Error(w, fmt.Sprintf("webhook buffer full (%d events)", limit), http.StatusTooManyRequests)
		return
	}
	s.buf = append(s.buf, rows...)
	w.WriteHeader(http.StatusAccepted)
}

// Fetch implements Source: it drains and returns the buffered events.
func (s *WebhookSource) Fetch(_ context.Context) ([]map[string]any, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.buf
	s.buf = nil
	return out, nil
}

// Pending returns the number of buffered events without draining them.
func (s *WebhookSource) Pending() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.buf)
}

func decodeWebhookBody(body []byte) ([]map[string]any, error) {
	var rows []map[string]any
	if err := json.Unmarshal(body, &rows); err == nil {
		return rows, nil
	}
	var one map[string]any
	if err := json.Unmarshal(body, &one); err != nil {
		return nil, fmt.Errorf("body is neither a JSON object nor an array of objects: %w", err)
	}
	return []map[string]any{one}, nil
}

func newWebhookSource(SourceConfig) (Source, error) {
	return &WebhookSource{}, nil
}
