package migration

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// RuntimeReady checks the catalog and a restricted local deployment attestation.
// The runtime cannot read or modify migration history directly.
func RuntimeReady(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return errors.New("schema unavailable")
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = tx.Rollback(cleanup)
	}()
	if _, err = tx.Exec(ctx, "SET LOCAL search_path=public"); err != nil {
		return errors.New("schema unavailable")
	}
	actual, err := inspect(ctx, tx)
	if err != nil {
		return errors.New("schema unavailable")
	}
	expected := map[string]json.RawMessage{}
	if json.Unmarshal([]byte(read("schema-v19.json")), &expected) != nil {
		return errors.New("schema unavailable")
	}
	for _, name := range []string{"Order", "MpesaTransaction", "bliss_schema_migrations", "catalog_settings", "catalog_product", "stock_control", "stock_batch", "stock_entry", "stock_approval", "order_item", "stock_reservation", "stock_reservation_item", "order_fulfillment", "delivery_quote", "guest_order_access", "idempotency_key", "payment_attempt", "outbox_event", "inbox_message", "payment_exception", "payment_audit_ledger", "app_user", "login_transaction", "user_session", "admin_audit_log", "order_assignment", "exchange_request", "exchange_item", "analytics_funnel_event", "analytics_consumer_dedup", "analytics_consumer_checkpoint", "analytics_order_fact", "analytics_exchange_fact", "analytics_payment_correction_fact", "restock_subscription", "customer_notification"} {
		if !sameJSON(actual[name], expected[name]) {
			return errors.New("schema unavailable")
		}
	}
	for name, body := range actual {
		if !sameJSON(body, expected[name]) {
			return errors.New("schema unavailable")
		}
	}
	var ready bool
	if tx.QueryRow(ctx, `SELECT bliss_ops.schema_ready() AND bool_and(
 has_table_privilege(name,'SELECT') AND has_table_privilege(name,'INSERT') AND
 has_table_privilege(name,'UPDATE') AND has_table_privilege(name,'DELETE'))
 FROM unnest(ARRAY['public."Order"','public."MpesaTransaction"','public.order_item','public.stock_reservation','public.stock_reservation_item','public.order_fulfillment','public.delivery_quote','public.guest_order_access','public.idempotency_key','public.payment_attempt','public.outbox_event','public.inbox_message','public.payment_exception','public.payment_audit_ledger','public.login_transaction','public.user_session','public.order_assignment','public.restock_subscription','public.customer_notification']) AS tables(name)`).Scan(&ready) != nil || !ready {
		return errors.New("schema unavailable")
	}
	var appUserReady bool
	if tx.QueryRow(ctx, `SELECT bool_and(
 has_table_privilege(name,'SELECT') AND has_table_privilege(name,'INSERT') AND
 has_table_privilege(name,'UPDATE'))
 FROM unnest(ARRAY['public.app_user']) AS tables(name)`).Scan(&appUserReady) != nil || !appUserReady {
		return errors.New("schema unavailable")
	}
	var auditLogReady bool
	if tx.QueryRow(ctx, `SELECT bool_and(
 has_table_privilege(name,'SELECT') AND has_table_privilege(name,'INSERT'))
 FROM unnest(ARRAY['public.admin_audit_log']) AS tables(name)`).Scan(&auditLogReady) != nil || !auditLogReady {
		return errors.New("schema unavailable")
	}
	var ledgerReady bool
	if tx.QueryRow(ctx, `SELECT bool_and(has_table_privilege(name,'INSERT'))
 FROM unnest(ARRAY['public.stock_batch','public.stock_entry']) AS tables(name)`).Scan(&ledgerReady) != nil || !ledgerReady {
		return errors.New("schema unavailable")
	}
	return nil
}

// BaselineChecksum supplies the local deployment's exact ledger expectation.
func BaselineChecksum() string { return checksum(steps()[0].sql) }

// LedgerPredicate is used only by the local deployment attestation.
func LedgerPredicate() string {
	parts := []string{}
	for _, s := range steps() {
		parts = append(parts, fmt.Sprintf("(version=%d AND checksum='%s' AND origin IN ('empty','prisma'))", s.version, checksum(s.sql)))
	}
	return fmt.Sprintf("count(*)=%d AND coalesce(bool_and(%s),false)", len(parts), strings.Join(parts, " OR "))
}

func ensureRuntimeGrants(ctx context.Context, tx pgx.Tx) error {
	predicate := LedgerPredicate()
	sql := `CREATE SCHEMA IF NOT EXISTS bliss_ops;
 REVOKE ALL ON SCHEMA bliss_ops FROM PUBLIC;
 CREATE OR REPLACE FUNCTION bliss_ops.schema_ready() RETURNS boolean
 LANGUAGE sql STABLE SECURITY DEFINER SET search_path=pg_catalog AS $$
 SELECT ` + predicate + `
 FROM public.bliss_schema_migrations $$;
 REVOKE ALL ON FUNCTION bliss_ops.schema_ready() FROM PUBLIC;
 DO $$
 BEGIN
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'bliss_runtime') THEN
   GRANT USAGE ON SCHEMA public TO bliss_runtime;
   GRANT SELECT, INSERT, UPDATE, DELETE ON
    public."Order",
    public."MpesaTransaction",
    public.order_item,
    public.stock_reservation,
    public.stock_reservation_item,
    public.order_fulfillment,
    public.delivery_quote,
    public.guest_order_access,
    public.idempotency_key,
    public.payment_attempt,
    public.outbox_event,
    public.inbox_message,
    public.payment_exception,
    public.payment_audit_ledger,
    public.login_transaction,
    public.user_session,
    public.order_assignment,
    public.analytics_consumer_dedup,
    public.analytics_consumer_checkpoint,
    public.analytics_order_fact,
    public.analytics_exchange_fact,
    public.analytics_payment_correction_fact,
    public.restock_subscription,
    public.customer_notification
   TO bliss_runtime;
   GRANT SELECT, INSERT, UPDATE ON
    public.app_user,
    public.exchange_request,
    public.exchange_item
   TO bliss_runtime;
   GRANT SELECT, INSERT ON public.admin_audit_log TO bliss_runtime;
   GRANT SELECT, INSERT, DELETE ON public.analytics_funnel_event TO bliss_runtime;
   GRANT SELECT, UPDATE(stock) ON public.catalog_product TO bliss_runtime;
   GRANT SELECT, UPDATE(reconciled_until) ON public.stock_control TO bliss_runtime;
   GRANT SELECT ON public.catalog_settings TO bliss_runtime;
   GRANT INSERT ON public.stock_batch, public.stock_entry TO bliss_runtime;
   GRANT USAGE ON SCHEMA bliss_ops TO bliss_runtime;
   GRANT EXECUTE ON FUNCTION bliss_ops.schema_ready() TO bliss_runtime;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'bliss_catalog') THEN
   GRANT USAGE ON SCHEMA public TO bliss_catalog;
   GRANT SELECT ON public.catalog_product, public.catalog_settings, public.stock_control TO bliss_catalog;
   GRANT USAGE ON SCHEMA bliss_ops TO bliss_catalog;
   GRANT EXECUTE ON FUNCTION bliss_ops.schema_ready() TO bliss_catalog;
  END IF;
  IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'bliss_stock_operator') THEN
   GRANT USAGE ON SCHEMA public TO bliss_stock_operator;
   GRANT SELECT ON public.catalog_product, public.stock_control, public.stock_batch, public.stock_entry, public.stock_approval, public.stock_reservation, public.stock_reservation_item TO bliss_stock_operator;
   GRANT SELECT(id, email, role, is_active, can_manage_inventory) ON public.app_user TO bliss_stock_operator;
   GRANT UPDATE(stock, opened) ON public.catalog_product TO bliss_stock_operator;
   GRANT UPDATE ON public.stock_control TO bliss_stock_operator;
   GRANT INSERT ON public.stock_batch, public.stock_entry, public.stock_approval TO bliss_stock_operator;
  END IF;
 END $$;`
	_, err := tx.Exec(ctx, sql)
	return err
}
