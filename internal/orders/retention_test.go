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

	// Attach a resolved payment exception (should be scrubbed) and an open payment exception (should be preserved).
	resolvedPhone := "254711111111"
	openPhone := "254722222222"
	resolvedBy := "owner-1"
	resolvedAction := "dismissed_duplicate"
	note := "needs review"
	if _, err := store.RecordPaymentException(ctx, PaymentException{
		OrderID:          &oldOrder.ID,
		ExceptionType:    ExceptionDuplicateReceipt,
		Status:           ExceptionStatusResolved,
		CustomerPhone:    &resolvedPhone,
		ResolutionAction: &resolvedAction,
		ResolvedBy:       &resolvedBy,
		Evidence:         &note,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := store.RecordPaymentException(ctx, PaymentException{
		OrderID:           &excOrder.ID,
		ExceptionType:     ExceptionAmountMismatch,
		Status:            ExceptionStatusOpen,
		CustomerPhone:     &openPhone,
		ReceivedAmountKes: &excOrder.TotalKes,
		ExpectedAmountKes: &excOrder.TotalKes,
		Evidence:          &note,
	}); err != nil {
		t.Fatal(err)
	}
	// Mark oldOrder's initial payment_attempt as failed so oldOrder is eligible for scrubbing.
	if _, err := pool.Exec(ctx, `UPDATE public.payment_attempt SET status = 'failed' WHERE order_id = $1`, oldOrder.ID); err != nil {
		t.Fatal(err)
	}

	// Insert one expired (>365d) non-financial audit log, one >365d financial-supporting audit log, and one recent row.
	if _, err := pool.Exec(ctx, `INSERT INTO public.admin_audit_log (id, user_id, actor_role, action, resource, resource_id, ip_address, metadata, created_at) VALUES ('aud-old-sec', NULL, 'owner', 'test_old_sec', 'session', 'ses-1', '127.0.0.1', '{}'::jsonb, $2), ('aud-old-fin', NULL, 'owner', 'resolve_payment_exception', 'payment_exception', $1, '127.0.0.1', '{}'::jsonb, $2), ('aud-new-sec', NULL, 'owner', 'test_new', 'session', 'ses-2', '127.0.0.1', '{}'::jsonb, $3)`, oldOrder.ID, now.Add(-370*24*time.Hour), now.Add(-5*24*time.Hour)); err != nil {
		t.Fatal(err)
	}

	summary, err := store.ApplyRetentionPolicy(ctx, now)
	if err != nil {
		t.Fatalf("ApplyRetentionPolicy failed: %v", err)
	}
	if summary.OrdersScrubbed != 1 || summary.AttemptsScrubbed != 1 || summary.ExceptionsScrubbed != 1 {
		t.Fatalf("expected 1 order, 1 attempt, and 1 resolved exception scrubbed, got %+v", summary)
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

	// Verify oldOrder's payment_attempt and resolved payment_exception phones are redacted, while excOrder's are preserved.
	var attPhone, excPhone string
	if err := pool.QueryRow(ctx, `SELECT phone FROM public.payment_attempt WHERE order_id = $1 LIMIT 1`, oldOrder.ID).Scan(&attPhone); err != nil || attPhone != RedactedPlaceholder {
		t.Fatalf("expected redacted payment_attempt phone, got %q (%v)", attPhone, err)
	}
	if err := pool.QueryRow(ctx, `SELECT customer_phone FROM public.payment_exception WHERE order_id = $1 LIMIT 1`, oldOrder.ID).Scan(&excPhone); err != nil || excPhone != RedactedPlaceholder {
		t.Fatalf("expected redacted resolved payment_exception phone, got %q (%v)", excPhone, err)
	}
	if err := pool.QueryRow(ctx, `SELECT customer_phone FROM public.payment_exception WHERE order_id = $1 LIMIT 1`, excOrder.ID).Scan(&excPhone); err != nil || excPhone == RedactedPlaceholder {
		t.Fatalf("open exception phone should not have been scrubbed, got %q (%v)", excPhone, err)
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

	// Verify aud-old-fin (7y financial audit) and aud-new-sec survived, while aud-old-sec was purged.
	var auditCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM public.admin_audit_log`).Scan(&auditCount); err != nil || auditCount != 2 {
		t.Fatalf("expected 2 surviving audit logs (financial + recent), got %d (%v)", auditCount, err)
	}
	var finExists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM public.admin_audit_log WHERE id = 'aud-old-fin')`).Scan(&finExists); err != nil || !finExists {
		t.Fatalf("expected financial-supporting admin_audit_log aud-old-fin to be preserved for 7 years (%v)", err)
	}
}
