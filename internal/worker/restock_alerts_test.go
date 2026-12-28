package worker

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/alerts"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/events"
)

type fakeRestockDispatcher struct {
	calledProductID string
	calledSiteURL   string
	calledSecret    string
	notifiedCount   int
	emailsSent      int
	err             error
}

func (f *fakeRestockDispatcher) ProcessProductRestock(_ context.Context, _ alerts.Mailer, publicSiteURL, tokenSecret, productID, _, _ string) (int, int, error) {
	f.calledProductID = productID
	f.calledSiteURL = publicSiteURL
	f.calledSecret = tokenSecret
	return f.notifiedCount, f.emailsSent, f.err
}

type fakeMailer struct{}

func (f *fakeMailer) SendRestockAlert(_ context.Context, _, _, _, _ string) error {
	return nil
}

func TestNotificationConsumer_ProductRestocked(t *testing.T) {
	inbox := NewMemoryInboxStore()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	nc := NewNotificationConsumerWithInbox(inbox, nil, logger)

	dispatcher := &fakeRestockDispatcher{
		notifiedCount: 2,
		emailsSent:    2,
	}
	mailer := &fakeMailer{}
	nc.SetRestockAlerts(dispatcher, mailer, "https://bliss.example.com", "secret-123")

	env, err := events.NewEvent(events.TypeCatalogProductRestocked, "p1", 1, "corr-1", events.CatalogProductRestockedPayload{
		ProductID:   "p1",
		ProductName: "Oud Royale",
		ProductSlug: "oud-royale",
		NewStock:    10,
		RestockedAt: time.Now().UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(env)
	if err := nc.Publish(context.Background(), env.EventType, env.EventID, body); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}
	if dispatcher.calledProductID != "p1" || dispatcher.calledSiteURL != "https://bliss.example.com" || dispatcher.calledSecret != "secret-123" {
		t.Fatalf("unexpected dispatcher invocation: %+v", dispatcher)
	}

	badEnv, _ := events.NewEvent(events.TypeCatalogProductRestocked, "p1", 1, "corr-2", events.CatalogProductRestockedPayload{
		ProductID: "",
	})
	badBody, _ := json.Marshal(badEnv)
	if err := nc.Publish(context.Background(), badEnv.EventType, badEnv.EventID, badBody); err != nil {
		t.Fatalf("expected poison payload quarantined cleanly, got %v", err)
	}
	rec, ok := inbox.Get(badEnv.EventID, ConsumerName)
	if !ok || rec.Status != InboxDeadLettered {
		t.Fatalf("expected poison restock payload in DLQ, got %+v ok=%v", rec, ok)
	}
}
