package worker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/alerts"
	"github.com/dev-bramwel/Bliss-Atelier-Perfumes/internal/events"
)

type fakeRestockDispatcher struct {
	calledProductID string
	subscribers     []alerts.NotifiedSubscriber
	err             error
}

func (f *fakeRestockDispatcher) DispatchRestock(_ context.Context, productID, _, _ string) ([]alerts.NotifiedSubscriber, error) {
	f.calledProductID = productID
	return f.subscribers, f.err
}

type fakeMailer struct {
	sent    []string
	urls    []string
	failFor string
}

func (f *fakeMailer) SendRestockAlert(_ context.Context, toEmail, _, productURL string) error {
	if toEmail == f.failFor {
		return errors.New("smtp 550 mailbox unavailable")
	}
	f.sent = append(f.sent, toEmail)
	f.urls = append(f.urls, productURL)
	return nil
}

func TestNotificationConsumer_ProductRestocked(t *testing.T) {
	inbox := NewMemoryInboxStore()
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	nc := NewNotificationConsumerWithInbox(inbox, nil, logger)

	dispatcher := &fakeRestockDispatcher{
		subscribers: []alerts.NotifiedSubscriber{
			{SubscriptionID: "sub_1", UserID: "u1", Email: "fail@example.com"},
			{SubscriptionID: "sub_2", UserID: "u2", Email: "ok@example.com"},
		},
	}
	mailer := &fakeMailer{failFor: "fail@example.com"}
	nc.SetRestockAlerts(dispatcher, mailer, "https://bliss.example.com")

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
	if dispatcher.calledProductID != "p1" {
		t.Fatalf("expected dispatcher called for p1, got %q", dispatcher.calledProductID)
	}
	if len(mailer.sent) != 1 || mailer.sent[0] != "ok@example.com" || mailer.urls[0] != "https://bliss.example.com/products/oud-royale" {
		t.Fatalf("unexpected mailer deliveries: sent=%v urls=%v", mailer.sent, mailer.urls)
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
