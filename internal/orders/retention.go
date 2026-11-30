package orders

import (
	"context"
	"fmt"
	"time"
)

const (
	// OperationalContactRetention matches R01: 90 days after completion.
	OperationalContactRetention = 90 * 24 * time.Hour
	// AdminAuditRetention matches R01: 12 months for non-financial security/admin audit logs.
	AdminAuditRetention = 365 * 24 * time.Hour
	// FinancialAuditRetention matches R01: 7 years for financial-supporting audit records.
	FinancialAuditRetention = 7 * 365 * 24 * time.Hour
	// RedactedPlaceholder marks scrubbed operational contact/location fields.
	RedactedPlaceholder = "[redacted]"
)

// RetentionSummary reports counts affected by a retention enforcement run.
type RetentionSummary struct {
	OrdersScrubbed       int64 `json:"ordersScrubbed"`
	AttemptsScrubbed     int64 `json:"attemptsScrubbed"`
	ExceptionsScrubbed   int64 `json:"exceptionsScrubbed"`
	AdminAuditLogsPurged int64 `json:"adminAuditLogsPurged"`
	ExpiredKeysPurged    int64 `json:"expiredKeysPurged"`
}

const eligibleRetentionOrdersFilter = `
	(f.status IN ('fulfilled', 'cancelled') OR o."paymentStatus" IN ('EXPIRED', 'FAILED'))
	AND COALESCE(f.updated_at, o."updatedAt") <= $2
	AND NOT EXISTS (
		SELECT 1 FROM public.payment_exception e
		WHERE e.order_id = o.id AND e.status = 'open'
	)
	AND NOT EXISTS (
		SELECT 1 FROM public.exchange_request x
		WHERE x.order_id = o.id AND x.status IN ('requested', 'inspected', 'approved')
	)
	AND NOT EXISTS (
		SELECT 1 FROM public.payment_attempt a
		WHERE a.order_id = o.id AND a.status IN ('created', 'initiating', 'accepted', 'unknown')
	)
`

// ApplyRetentionPolicy enforces R01 data-lifecycle rules in a single transaction:
//   - Scrubs operational customer contact/location fields on Order, payment_attempt.phone,
//     and payment_exception.customer_phone 90 days after completion, excluding orders with
//     open payment exceptions, active exchanges, or unresolved attempts.
//   - Preserves financial ledger/receipt/order-total records for the 7-year retention window.
//   - Purges admin_audit_log entries older than 12 months and stale expired idempotency keys.
func (s *Store) ApplyRetentionPolicy(ctx context.Context, now time.Time) (RetentionSummary, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	contactCutoff := now.Add(-OperationalContactRetention)
	auditCutoff := now.Add(-AdminAuditRetention)
	financialAuditCutoff := now.Add(-FinancialAuditRetention)
	idempCutoff := now.Add(-7 * 24 * time.Hour)

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		return RetentionSummary{}, fmt.Errorf("begin retention tx: %w", err)
	}
	defer rollback(tx)

	var summary RetentionSummary

	tag, err := tx.Exec(ctx, `
		UPDATE public."Order" o
		SET "customerName" = $1,
		    "customerPhone" = $1,
		    "deliveryLocation" = $1,
		    notes = NULL
		FROM public.order_fulfillment f
		WHERE f.order_id = o.id
		  AND (o."customerName" <> $1 OR o."customerPhone" <> $1 OR o."deliveryLocation" <> $1 OR o.notes IS NOT NULL)
		  AND `+eligibleRetentionOrdersFilter, RedactedPlaceholder, contactCutoff)
	if err != nil {
		return RetentionSummary{}, fmt.Errorf("scrub expired operational contact data: %w", err)
	}
	summary.OrdersScrubbed = tag.RowsAffected()

	attTag, err := tx.Exec(ctx, `
		UPDATE public.payment_attempt pa
		SET phone = $1
		FROM public."Order" o
		JOIN public.order_fulfillment f ON f.order_id = o.id
		WHERE pa.order_id = o.id
		  AND pa.phone <> $1
		  AND `+eligibleRetentionOrdersFilter, RedactedPlaceholder, contactCutoff)
	if err != nil {
		return RetentionSummary{}, fmt.Errorf("scrub expired payment attempt phones: %w", err)
	}
	summary.AttemptsScrubbed = attTag.RowsAffected()

	excTag, err := tx.Exec(ctx, `
		UPDATE public.payment_exception pe
		SET customer_phone = $1
		WHERE pe.status IN ('resolved', 'dismissed')
		  AND pe.customer_phone IS NOT NULL
		  AND pe.customer_phone <> $1
		  AND (
		      (pe.order_id IS NULL AND pe.updated_at <= $2)
		      OR EXISTS (
		          SELECT 1
		          FROM public."Order" o
		          JOIN public.order_fulfillment f ON f.order_id = o.id
		          WHERE o.id = pe.order_id
		            AND `+eligibleRetentionOrdersFilter+`
		      )
		  )`, RedactedPlaceholder, contactCutoff)
	if err != nil {
		return RetentionSummary{}, fmt.Errorf("scrub expired payment exception phones: %w", err)
	}
	summary.ExceptionsScrubbed = excTag.RowsAffected()

	auditTag, err := tx.Exec(ctx, `
		DELETE FROM public.admin_audit_log
		WHERE (
		    created_at <= $1
		    AND resource NOT IN (
		        'order',
		        'payment',
		        'payment_exception',
		        'payment_audit_ledger',
		        'exchange_request',
		        'catalog_product',
		        'stock_control',
		        'stock_batch'
		    )
		) OR created_at <= $2`, auditCutoff, financialAuditCutoff)
	if err != nil {
		return RetentionSummary{}, fmt.Errorf("purge expired admin audit logs: %w", err)
	}
	summary.AdminAuditLogsPurged = auditTag.RowsAffected()

	idempTag, err := tx.Exec(ctx, `DELETE FROM public.idempotency_key WHERE expires_at < $1`, idempCutoff)
	if err != nil {
		return RetentionSummary{}, fmt.Errorf("purge expired idempotency keys: %w", err)
	}
	summary.ExpiredKeysPurged = idempTag.RowsAffected()

	if err := tx.Commit(ctx); err != nil {
		return RetentionSummary{}, fmt.Errorf("commit retention tx: %w", err)
	}
	return summary, nil
}
