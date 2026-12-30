ALTER TABLE public.restock_subscription
    ADD COLUMN IF NOT EXISTS claim_token TEXT,
    ADD COLUMN IF NOT EXISTS claimed_until TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS email_sent_at TIMESTAMPTZ;

CREATE INDEX IF NOT EXISTS restock_subscription_claim_idx
    ON public.restock_subscription (product_id, claimed_until)
    WHERE status = 'active';
