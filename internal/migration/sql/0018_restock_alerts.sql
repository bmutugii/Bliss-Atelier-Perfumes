CREATE TABLE IF NOT EXISTS public.restock_subscription (
    id TEXT PRIMARY KEY,
    product_id TEXT NOT NULL REFERENCES public.catalog_product(id) ON DELETE CASCADE,
    user_id TEXT REFERENCES public.app_user(id) ON DELETE CASCADE,
    email TEXT NOT NULL,
    status TEXT NOT NULL DEFAULT 'active',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    notified_at TIMESTAMPTZ,
    CONSTRAINT restock_subscription_status_check CHECK (status IN ('active', 'notified', 'cancelled')),
    CONSTRAINT restock_subscription_email_check CHECK (length(trim(email)) > 3)
);

CREATE UNIQUE INDEX IF NOT EXISTS restock_subscription_active_email_idx
    ON public.restock_subscription (product_id, lower(email))
    WHERE status = 'active';

CREATE UNIQUE INDEX IF NOT EXISTS restock_subscription_active_user_idx
    ON public.restock_subscription (product_id, user_id)
    WHERE status = 'active' AND user_id IS NOT NULL;

CREATE INDEX IF NOT EXISTS restock_subscription_product_status_idx
    ON public.restock_subscription (product_id, status);

CREATE INDEX IF NOT EXISTS restock_subscription_user_idx
    ON public.restock_subscription (user_id)
    WHERE user_id IS NOT NULL;

CREATE TABLE IF NOT EXISTS public.customer_notification (
    id TEXT PRIMARY KEY,
    user_id TEXT NOT NULL REFERENCES public.app_user(id) ON DELETE CASCADE,
    product_id TEXT REFERENCES public.catalog_product(id) ON DELETE SET NULL,
    kind TEXT NOT NULL,
    title TEXT NOT NULL,
    message TEXT NOT NULL,
    read_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CONSTRAINT customer_notification_kind_check CHECK (kind IN ('restock'))
);

CREATE INDEX IF NOT EXISTS customer_notification_user_created_idx
    ON public.customer_notification (user_id, created_at DESC);

CREATE INDEX IF NOT EXISTS customer_notification_user_unread_idx
    ON public.customer_notification (user_id)
    WHERE read_at IS NULL;

DO $$
BEGIN
    IF EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'bliss_runtime') THEN
        GRANT SELECT, INSERT, UPDATE, DELETE ON
            public.restock_subscription,
            public.customer_notification
        TO bliss_runtime;
    END IF;
END $$;
