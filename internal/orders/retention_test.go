package orders

import (
	"context"
	"testing"
	"time"
)

func TestApplyRetentionPolicy(t *testing.T) {
	pool := testPool(t)
	store := &Store{Pool: pool}
	ctx := context.Background()
	setupCatalogFixture(t, pool, "p1", 10, true, nil)

	now := time.Now().UTC().Truncate(time.Second)
	oldCompletedAt := now.Add(-95 * 24 * time.Hour)
	recentCompletedAt := now.Add(-10 * 24 * time.Hour)

	oldOrder, err := store.CreateOrder(ctx, validReq("p1", 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ConfirmPayment(ctx, oldOrder.ID, "RCPT-OLD-1", oldOrder.TotalKes); err != nil {
		t.Fatal(err)
	}

	excOrder, err := store.CreateOrder(ctx, validReq("p1", 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ConfirmPayment(ctx, excOrder.ID, "RCPT-EXC-1", excOrder.TotalKes); err != nil {
		t.Fatal(err)
	}

	recentOrder, err := store.CreateOrder(ctx, validReq("p1", 1))
	if err != nil {
		t.Fatal(err)
	}
	if err := store.ConfirmPayment(ctx, recentOrder.ID, "RCPT-REC-1", recentOrder.TotalKes); err != nil {
		t.Fatal(err)
	}

	// Mark oldOrder and excOrder fulfilled 95 days ago, recentOrder 10 days ago.
	if _, err := pool.Exec(ctx, `UPDATE public.order_fulfillment SET status = 'fulfilled', updated_at = $1 WHERE order_id IN ($2, $3)`, oldCompletedAt, oldOrder.ID, excOrder.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE public.order_fulfillment SET status = 'fulfilled', updated_at = $1 WHERE order_id = $2`, recentCompletedAt, recentOrder.ID); err != nil {
		t.Fatal(err)
	}

	// Attach an open payment exception to excOrder so retention preserves its contact details.
	note := "needs review"
	if _, err := store.RecordPaymentException(ctx, PaymentException{
		OrderID:           &excOrder.ID,
		ExceptionType:     ExceptionAmountMismatch,
		Status:            ExceptionStatusOpen,
		ReceivedAmountKes: &excOrder.TotalKes,
		ExpectedAmountKes: &excOrder.TotalKes,
		Evidence:          &note,
	}); err != nil {
		t.Fatal(err)
	}

	// Insert one expired (>365d) and one recent admin_audit_log row.
	if _, err := pool.Exec(ctx, `INSERT INTO public.admin_audit_log (id, user_id, actor_role, action, resource, resource_id, ip_address, metadata, created_at) VALUES ('aud-old', NULL, 'owner', 'test_old', 'order', $1, '127.0.0.1', '{}'::jsonb, $2), ('aud-new', NULL, 'owner', 'test_new', 'order', $1, '127.0.0.1', '{}'::jsonb, $3)`, oldOrder.ID, now.Add(-370*24*time.Hour), now.Add(-5*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	summary, err := store.ApplyRetentionPolicy(ctx, now)
	if err != nil {
		t.Fatalf("ApplyRetentionPolicy failed: %v", err)
	}
	if summary.OrdersScrubbed != 1 {
		t.Fatalf("expected 1 order scrubbed, got %+v", summary)
	}
	if summary.AdminAuditLogsPurged != 1 {
		t.Fatalf("expected 1 admin audit log purged, got %+v", summary)
	}

	// Verify oldOrder PII is redacted while financial total & receipt remain intact.
	var name, phone, loc string
	var total int
	if err := pool.QueryRow(ctx, `SELECT "customerName", "customerPhone", "deliveryLocation", "totalKes" FROM public."Order" WHERE id = $1`, oldOrder.ID).Scan(&name, &phone, &loc, &total); err != nil {
		t.Fatal(err)
	}
	if name != RedactedPlaceholder || phone != RedactedPlaceholder || loc != RedactedPlaceholder {
		t.Fatalf("expected redacted fields, got name=%q phone=%q loc=%q", name, phone, loc)
	}
	if total != oldOrder.TotalKes {
		t.Fatalf("expected preserved totalKes %d, got %d", oldOrder.TotalKes, total)
	}
	var receipt string
	if err := pool.QueryRow(ctx, `SELECT "mpesaReceiptNumber" FROM public."MpesaTransaction" WHERE "orderId" = $1`, oldOrder.ID).Scan(&receipt); err != nil || receipt != "RCPT-OLD-1" {
		t.Fatalf("expected preserved receipt RCPT-OLD-1, got %q (%v)", receipt, err)
	}

	// Verify excOrder and recentOrder were NOT scrubbed.
	for _, id := range []string{excOrder.ID, recentOrder.ID} {
		var p string
		if err := pool.QueryRow(ctx, `SELECT "customerPhone" FROM public."Order" WHERE id = $1`, id).Scan(&p); err != nil {
			t.Fatal(err)
		}
		if p == RedactedPlaceholder {
			t.Fatalf("order %s should not have been scrubbed", id)
		}
	}

	// Verify aud-new survived.
	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.admin_audit_log`).Scan(&auditCount); err != nil || auditCount != 1 {
		t.Fatalf("expected 1 surviving audit log, got %d (%v)", auditCount, err)
	}
}
