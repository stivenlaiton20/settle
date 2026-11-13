package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestHTTPSinkPostsTheEventWithItsID(t *testing.T) {
	var (
		received      envelope
		authorization string
	)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		authorization = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("sink received a body that is not JSON: %v", err)
		}
		w.WriteHeader(http.StatusAccepted)
	}))
	defer server.Close()

	message := Message{
		ID:        uuid.New(),
		Type:      "transfer.posted",
		Payload:   json.RawMessage(`{"transfer_id":"t-1"}`),
		CreatedAt: time.Date(2026, 11, 13, 9, 30, 0, 0, time.UTC),
	}
	if err := NewHTTPSink(server.URL, "sink-token").Publish(context.Background(), message); err != nil {
		t.Fatalf("Publish: %v", err)
	}

	if authorization != "Bearer sink-token" {
		t.Errorf("Authorization = %q", authorization)
	}
	if received.ID != message.ID.String() || received.Type != message.Type {
		t.Errorf("envelope = %+v", received)
	}
	if string(received.Payload) != string(message.Payload) {
		t.Errorf("payload = %s, want %s", received.Payload, message.Payload)
	}
	if !received.OccurredAt.Equal(message.CreatedAt) {
		t.Errorf("occurred_at = %s, want %s", received.OccurredAt, message.CreatedAt)
	}
}

func TestHTTPSinkTreatsAnythingButSuccessAsAFailure(t *testing.T) {
	for _, status := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusServiceUnavailable} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
		}))
		err := NewHTTPSink(server.URL, "").Publish(context.Background(), Message{ID: uuid.New()})
		server.Close()

		if err == nil {
			t.Errorf("status %d was treated as delivered", status)
		}
	}
}

// scriptedSource plays back a fixed sequence of drain results and then
// reports an empty outbox forever.
type scriptedSource struct {
	results []drainResult
	calls   atomic.Int32
	drained chan struct{}
}

type drainResult struct {
	published int
	err       error
}

func (s *scriptedSource) Drain(context.Context, int, PublishFunc) (int, error) {
	call := int(s.calls.Add(1)) - 1
	if call >= len(s.results) {
		if call == len(s.results) {
			close(s.drained)
		}
		return 0, nil
	}
	return s.results[call].published, s.results[call].err
}

func TestRelayDrainsABacklogWithoutWaitingBetweenBatches(t *testing.T) {
	const batch = 10
	source := &scriptedSource{
		results: []drainResult{{batch, nil}, {batch, nil}, {batch, nil}, {3, nil}},
		drained: make(chan struct{}),
	}
	relay := &Relay{
		Source:   source,
		Batch:    batch,
		Interval: time.Hour,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
	}

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		relay.Run(ctx)
		close(done)
	}()

	// With an interval of an hour, only a relay that goes straight back
	// for more after a full batch gets through three of them in time.
	deadline := time.After(5 * time.Second)
	for source.calls.Load() < 4 {
		select {
		case <-deadline:
			t.Fatalf("relay made %d drains in 5s, want 4", source.calls.Load())
		case <-time.After(5 * time.Millisecond):
		}
	}

	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not stop when its context was cancelled")
	}
}

func TestRelayReportsEveryDrainToItsObserver(t *testing.T) {
	sinkDown := errors.New("sink is down")
	source := &scriptedSource{
		results: []drainResult{{2, nil}, {1, sinkDown}},
		drained: make(chan struct{}),
	}

	var published, failures atomic.Int32
	relay := &Relay{
		Source:   source,
		Interval: time.Millisecond,
		Log:      slog.New(slog.NewTextHandler(io.Discard, nil)),
		Observe: func(n int, err error) {
			published.Add(int32(n))
			if err != nil {
				failures.Add(1)
			}
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go relay.Run(ctx)

	select {
	case <-source.drained:
	case <-time.After(5 * time.Second):
		t.Fatal("relay did not retry after a failed drain")
	}
	if published.Load() != 3 || failures.Load() != 1 {
		t.Errorf("observer saw %d published and %d failures, want 3 and 1", published.Load(), failures.Load())
	}
}

func TestBackoffDoublesUpToACeiling(t *testing.T) {
	cases := []struct {
		failures int
		want     time.Duration
	}{
		{1, 2 * time.Second},
		{2, 4 * time.Second},
		{4, 16 * time.Second},
		{5, maxBackoff},
		{50, maxBackoff},
	}
	for _, tc := range cases {
		if got := backoff(time.Second, tc.failures); got != tc.want {
			t.Errorf("backoff after %d failures = %s, want %s", tc.failures, got, tc.want)
		}
	}
}
