package outbox

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"time"
)

// HTTPSink publishes messages by POSTing them to an event ingestion
// endpoint. The body carries the event id so that the receiver can discard a
// redelivery.
type HTTPSink struct {
	URL    string
	Token  string
	Client *http.Client
}

// NewHTTPSink returns a sink with a short timeout. Drain holds row locks
// while it publishes, so a sink that hangs must be given up on quickly.
func NewHTTPSink(url, token string) *HTTPSink {
	return &HTTPSink{
		URL:    url,
		Token:  token,
		Client: &http.Client{Timeout: 5 * time.Second},
	}
}

type envelope struct {
	ID         string          `json:"id"`
	Type       string          `json:"type"`
	OccurredAt time.Time       `json:"occurred_at"`
	Payload    json.RawMessage `json:"payload"`
}

func (s *HTTPSink) Publish(ctx context.Context, m Message) error {
	body, err := json.Marshal(envelope{
		ID:         m.ID.String(),
		Type:       m.Type,
		OccurredAt: m.CreatedAt,
		Payload:    m.Payload,
	})
	if err != nil {
		return fmt.Errorf("encoding event %s: %w", m.ID, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if s.Token != "" {
		req.Header.Set("Authorization", "Bearer "+s.Token)
	}

	resp, err := s.Client.Do(req)
	if err != nil {
		return fmt.Errorf("publishing event %s: %w", m.ID, err)
	}
	defer resp.Body.Close()
	// Reading the body to the end lets the connection go back to the pool.
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))

	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return fmt.Errorf("publishing event %s: sink answered %s", m.ID, resp.Status)
	}
	return nil
}
