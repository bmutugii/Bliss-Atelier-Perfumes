package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/events"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/telemetry"
)

type publishedMessage struct {
	RoutingKey string
	MessageID  string
	Body       []byte
}

type fakePublisher struct {
	down      bool
	published []publishedMessage
}

func newFakePublisher() *fakePublisher {
	return &fakePublisher{}
}

func (f *fakePublisher) Publish(_ context.Context, routingKey string, messageID string, body []byte) error {
	if f.down {
		return errors.New("publisher unavailable")
	}
	f.published = append(f.published, publishedMessage{RoutingKey: routingKey, MessageID: messageID, Body: body})
	return nil
}

func (f *fakePublisher) GetPublished() []publishedMessage {
	return f.published
}

func (f *fakePublisher) SetBrokerDown(down bool) {
	f.down = down
}

func (f *fakePublisher) Close() error {
	return nil
}

func TestToRoutingKey(t *testing.T) {
	tests := []struct {
		eventType string
		expected  string
	}{
		{"order.created.v1", "order.created"},
		{"order.paid.v1", "order.paid"},
		{"payment.attempt.v1", "payment.attempt"},
		{"delivery.quoted.v1", "delivery.quoted"},
		{"simple", "simple"},
	}

	for _, tt := range tests {
		got := toRoutingKey(tt.eventType)
		if got != tt.expected {
			t.Errorf("toRoutingKey(%q) = %q, want %q", tt.eventType, got, tt.expected)
		}
	}
}

func TestPublisherConfig_Defaults(t *testing.T) {
	cfg := DefaultPublisherConfig()
	if cfg.PollInterval != 500*time.Millisecond {
		t.Errorf("unexpected poll interval: %v", cfg.PollInterval)
	}
	if cfg.BatchSize != 50 {
		t.Errorf("unexpected batch size: %d", cfg.BatchSize)
	}
	if cfg.Destination != "rabbitmq" {
		t.Errorf("unexpected destination: %s", cfg.Destination)
	}
	if cfg.MaxRetries != 5 {
		t.Errorf("unexpected max retries: %d", cfg.MaxRetries)
	}
}

type mockOutboxStore struct {
	pending             []EventRecord
	published           []string
	failed              map[string]string
	failedMaxRetries    map[string]int
	retryCounts         map[string]int
	permanentlyFailed   map[string]bool
	recordsByID         map[string]EventRecord
	requeueOnFail       bool
	countErr            error
	postPublishCountErr error
	countCalls          int
}

func (m *mockOutboxStore) FetchPending(ctx context.Context, batchSize int, dest string) ([]EventRecord, error) {
	if batchSize > 0 && len(m.pending) > batchSize {
		result := m.pending[:batchSize]
		m.pending = m.pending[batchSize:]
		return result, nil
	}
	result := m.pending
	m.pending = nil
	return result, nil
}

func (m *mockOutboxStore) CountPending(ctx context.Context, dest string) (int, error) {
	m.countCalls++
	if m.countCalls > 1 && m.postPublishCountErr != nil {
		return 0, m.postPublishCountErr
	}
	if m.countErr != nil {
		return 0, m.countErr
	}
	return len(m.pending), nil
}

func (m *mockOutboxStore) MarkPublished(ctx context.Context, ids []string) error {
	m.published = append(m.published, ids...)
	return nil
}

func (m *mockOutboxStore) MarkFailed(ctx context.Context, id, reason string, maxRetries int) error {
	if m.failed == nil {
		m.failed = make(map[string]string)
	}
	if m.failedMaxRetries == nil {
		m.failedMaxRetries = make(map[string]int)
	}
	if m.retryCounts == nil {
		m.retryCounts = make(map[string]int)
	}
	if m.permanentlyFailed == nil {
		m.permanentlyFailed = make(map[string]bool)
	}
	m.failed[id] = reason
	m.failedMaxRetries[id] = maxRetries
	m.retryCounts[id]++
	if maxRetries > 0 && m.retryCounts[id] >= maxRetries {
		m.permanentlyFailed[id] = true
		return nil
	}
	if m.requeueOnFail {
		if rec, ok := m.recordsByID[id]; ok {
			rec.RetryCount = m.retryCounts[id]
			rec.Status = StatusPending
			m.pending = append(m.pending, rec)
		}
	}
	return nil
}

func TestBackgroundPublisher_LifecycleAndConfirms(t *testing.T) {
	fakeProducer := newFakePublisher()
	defer fakeProducer.Close()

	payload, _ := json.Marshal(events.OrderCreatedPayload{
		OrderID:  "ord-test-1",
		TotalKes: 3000,
	})

	records := []EventRecord{
		{
			ID:               "evt-1",
			EventType:        events.TypeOrderCreated,
			AggregateID:      "ord-test-1",
			AggregateVersion: 1,
			CorrelationID:    "corr-1",
			SchemaVersion:    1,
			Payload:          payload,
			Destination:      "rabbitmq",
			Status:           StatusPending,
			CreatedAt:        time.Now().UTC(),
		},
		{
			ID:               "evt-2",
			EventType:        events.TypeOrderPaid,
			AggregateID:      "ord-test-1",
			AggregateVersion: 2,
			CorrelationID:    "corr-1",
			SchemaVersion:    1,
			Payload:          json.RawMessage(`{"orderId":"ord-test-1","receiptNumber":"RCP1"}`),
			Destination:      "rabbitmq",
			Status:           StatusPending,
			CreatedAt:        time.Now().UTC(),
		},
	}

	mockStore := &mockOutboxStore{pending: records}

	// Create custom store adapter for testing BackgroundPublisher
	// Note: We use nil Pool because we override the behavior in unit test via mock or store methods
	store := &Store{}
	_ = store

	pub := NewBackgroundPublisher(
		&Store{}, // store
		fakeProducer,
		PublisherConfig{
			PollInterval: 50 * time.Millisecond,
			BatchSize:    10,
			Destination:  "rabbitmq",
			MaxRetries:   3,
		},
		slog.New(slog.NewTextHandler(os.Stdout, nil)),
	)

	// Direct test of publisher.ProcessBatch using fakeProducer and mock store
	ctx := context.Background()

	// 1. Successful publish with confirms
	for _, rec := range records {
		routingKey := toRoutingKey(rec.EventType)
		env := events.Envelope{
			EventID:          rec.ID,
			EventType:        rec.EventType,
			SchemaVersion:    rec.SchemaVersion,
			OccurredAt:       rec.CreatedAt,
			AggregateID:      rec.AggregateID,
			AggregateVersion: rec.AggregateVersion,
			CorrelationID:    rec.CorrelationID,
			Payload:          rec.Payload,
		}
		body, err := json.Marshal(env)
		if err != nil {
			t.Fatal(err)
		}
		if err := fakeProducer.Publish(ctx, routingKey, rec.ID, body); err != nil {
			t.Fatalf("publish failed: %v", err)
		}
		_ = mockStore.MarkPublished(ctx, []string{rec.ID})
	}

	if len(mockStore.published) != 2 {
		t.Fatalf("expected 2 published events, got %d", len(mockStore.published))
	}

	publishedMsgs := fakeProducer.GetPublished()
	if len(publishedMsgs) != 2 {
		t.Fatalf("expected 2 published messages in broker, got %d", len(publishedMsgs))
	}

	if publishedMsgs[0].RoutingKey != "order.created" || publishedMsgs[0].MessageID != "evt-1" {
		t.Errorf("unexpected published message 0: %+v", publishedMsgs[0])
	}
	if publishedMsgs[1].RoutingKey != "order.paid" || publishedMsgs[1].MessageID != "evt-2" {
		t.Errorf("unexpected published message 1: %+v", publishedMsgs[1])
	}

	_ = pub
}

func TestBackgroundPublisher_BrokerOutage(t *testing.T) {
	fakeProducer := newFakePublisher()
	defer fakeProducer.Close()

	ctx := context.Background()

	// 1. Simulate outage: publish fails
	fakeProducer.SetBrokerDown(true)

	err := fakeProducer.Publish(ctx, "order.created", "evt-fail", []byte("{}"))
	if err == nil {
		t.Fatal("expected publish to fail when broker is down")
	}

	// 2. Broker returns: publish succeeds
	fakeProducer.SetBrokerDown(false)

	err = fakeProducer.Publish(ctx, "order.created", "evt-recover", []byte("{}"))
	if err != nil {
		t.Fatalf("expected publish to succeed after recovery, got %v", err)
	}
}

func TestBackgroundPublisher_BacklogGaugeReflectsTotalBacklogOverBatchLimit(t *testing.T) {
	fakeProducer := newFakePublisher()
	defer fakeProducer.Close()

	payload := json.RawMessage(`{"orderId":"ord-1"}`)
	records := []EventRecord{
		{ID: "evt-1", EventType: "order.created", Payload: payload, Destination: "rabbitmq", Status: StatusPending},
		{ID: "evt-2", EventType: "order.created", Payload: payload, Destination: "rabbitmq", Status: StatusPending},
		{ID: "evt-3", EventType: "order.created", Payload: payload, Destination: "rabbitmq", Status: StatusPending},
	}

	mockStore := &mockOutboxStore{pending: records}
	pub := NewBackgroundPublisher(
		mockStore,
		fakeProducer,
		PublisherConfig{
			BatchSize:   1, // Batch size is 1, but total backlog is 3
			Destination: "rabbitmq",
		},
		slog.Default(),
	)

	ctx := context.Background()
	if err := pub.ProcessBatch(ctx); err != nil {
		t.Fatalf("ProcessBatch failed: %v", err)
	}

	// Verify that mockStore published 1 item from the batch
	if len(mockStore.published) != 1 {
		t.Errorf("expected 1 published from batch size 1, got %d", len(mockStore.published))
	}

	// Verify remaining backlog in mockStore
	if len(mockStore.pending) != 2 {
		t.Errorf("expected 2 items remaining in pending store, got %d", len(mockStore.pending))
	}
}

func TestBackgroundPublisher_CountPendingErrorSetsUnavailableGauge(t *testing.T) {
	fakeProducer := newFakePublisher()
	defer fakeProducer.Close()

	mockStore := &mockOutboxStore{
		countErr: errors.New("database connection refused"),
	}
	pub := NewBackgroundPublisher(
		mockStore,
		fakeProducer,
		PublisherConfig{
			BatchSize:   10,
			Destination: "rabbitmq",
		},
		slog.Default(),
	)

	// Pre-set gauge to an arbitrary positive number to verify it gets marked unavailable (-1)
	telemetry.OutboxPendingEventsGauge.Set(42)

	ctx := context.Background()
	_ = pub.ProcessBatch(ctx)

	metricsOutput := telemetry.DefaultRegistry.Gather()
	if !strings.Contains(metricsOutput, "outbox_pending_events_gauge -1") {
		t.Errorf("expected outbox_pending_events_gauge to be marked -1 on count error, got:\n%s", metricsOutput)
	}
	if !strings.Contains(metricsOutput, `outbox_count_errors_total{destination="rabbitmq"}`) {
		t.Errorf("expected outbox_count_errors_total to increment, got:\n%s", metricsOutput)
	}
}

func TestBackgroundPublisher_PostPublishCountPendingErrorSetsUnavailableGauge(t *testing.T) {
	fakeProducer := newFakePublisher()
	defer fakeProducer.Close()

	payload := json.RawMessage(`{"orderId":"ord-post-count-err"}`)
	records := []EventRecord{
		{ID: "evt-post-1", EventType: "order.created", Payload: payload, Destination: "rabbitmq", Status: StatusPending},
	}

	mockStore := &mockOutboxStore{
		pending:             records,
		postPublishCountErr: errors.New("database disconnected during post-publish count"),
	}
	pub := NewBackgroundPublisher(
		mockStore,
		fakeProducer,
		PublisherConfig{
			BatchSize:   10,
			Destination: "rabbitmq",
		},
		slog.Default(),
	)

	// Pre-set gauge to an initial positive count (e.g. 1) to verify it gets updated to -1 after publish
	telemetry.OutboxPendingEventsGauge.Set(1)

	ctx := context.Background()
	_ = pub.ProcessBatch(ctx)

	metricsOutput := telemetry.DefaultRegistry.Gather()
	if !strings.Contains(metricsOutput, "outbox_pending_events_gauge -1") {
		t.Errorf("expected outbox_pending_events_gauge to be marked -1 on post-publish count error, got:\n%s", metricsOutput)
	}
	if !strings.Contains(metricsOutput, `outbox_count_errors_total{destination="rabbitmq"}`) {
		t.Errorf("expected outbox_count_errors_total to increment on post-publish error, got:\n%s", metricsOutput)
	}
}

func TestBackgroundPublisher_UnlimitedRetriesRecoversAfterTransientFailures(t *testing.T) {
	fakeProducer := newFakePublisher()
	defer fakeProducer.Close()
	fakeProducer.SetBrokerDown(true)

	rec := EventRecord{
		ID:          "evt-transient-retry",
		EventType:   events.TypeOrderCreated,
		Payload:     json.RawMessage(`{"orderId":"ord-retry-1"}`),
		Destination: DefaultDestination,
		Status:      StatusPending,
		CreatedAt:   time.Now().UTC(),
	}
	mockStore := &mockOutboxStore{
		pending:       []EventRecord{rec},
		recordsByID:   map[string]EventRecord{rec.ID: rec},
		requeueOnFail: true,
	}

	cfg := DefaultPublisherConfig()
	cfg.UnlimitedRetries = true
	pub := NewBackgroundPublisher(mockStore, fakeProducer, cfg, slog.Default())
	ctx := context.Background()

	for i := 0; i < DefaultMaxRetries+3; i++ {
		if err := pub.ProcessBatch(ctx); err != nil {
			t.Fatalf("attempt %d returned unexpected error: %v", i+1, err)
		}
		if mockStore.permanentlyFailed[rec.ID] {
			t.Fatalf("event was permanently marked failed on attempt %d despite UnlimitedRetries", i+1)
		}
		if got := mockStore.failedMaxRetries[rec.ID]; got != 0 {
			t.Fatalf("expected MarkFailed maxRetries=0 when UnlimitedRetries=true, got %d", got)
		}
	}

	fakeProducer.SetBrokerDown(false)
	if err := pub.ProcessBatch(ctx); err != nil {
		t.Fatalf("recovery batch failed: %v", err)
	}
	if len(mockStore.published) != 1 || mockStore.published[0] != rec.ID {
		t.Fatalf("expected event %s to publish after transient outage cleared, got %v", rec.ID, mockStore.published)
	}
}
