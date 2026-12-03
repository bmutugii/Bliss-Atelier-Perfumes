UPDATE public.stock_control
SET authority = 'replacement',
    reconciled_until = NOW() + interval '7 days';

UPDATE public.catalog_product
SET stock = CASE WHEN id = 'p23' THEN 1 ELSE 10000 END,
    opened = true
WHERE id ~ '^p([1-9]|1[0-9]|2[0-3])$';

INSERT INTO public."Order" (
    id,
    "createdAt",
    "updatedAt",
    "customerName",
    "customerPhone",
    "deliveryLocation",
    "deliveryOption",
    notes,
    "paymentMethod",
    "paymentStatus",
    "totalKes",
    items
)
SELECT
    format('ord_r30_%05s', gs),
    NOW() - ((gs % 720) || ' minutes')::interval,
    NOW() - ((gs % 720) || ' minutes')::interval,
    format('Synthetic Shopper %s', gs),
    format('254700%06s', gs % 1000000),
    'Bliss Atelier showroom',
    'showroom_pickup',
    'synthetic-r30-seed',
    CASE WHEN gs % 2 = 0 THEN 'pay_now' ELSE 'on_delivery' END,
    CASE WHEN gs % 3 = 0 THEN 'PAID' ELSE 'PENDING' END,
    2500,
    '[{"id":"p1","name":"Arabian Wood","qty":1,"unitPriceKes":2500}]'::jsonb
FROM generate_series(1, 10000) AS gs
ON CONFLICT (id) DO NOTHING;

INSERT INTO public.order_item (
    id,
    order_id,
    product_id,
    product_name,
    product_size,
    unit_price_kes,
    quantity,
    subtotal_kes,
    created_at
)
SELECT
    ('00000000-0000-4000-8000-' || lpad(gs::text, 12, '0'))::uuid,
    format('ord_r30_%05s', gs),
    'p1',
    'Arabian Wood',
    '100ml',
    2500,
    1,
    2500,
    NOW() - ((gs % 720) || ' minutes')::interval
FROM generate_series(1, 10000) AS gs
ON CONFLICT (id) DO NOTHING;

INSERT INTO public."MpesaTransaction" (
    id,
    "createdAt",
    "updatedAt",
    "orderId",
    "merchantRequestId",
    "checkoutRequestId",
    "resultCode",
    "resultDesc",
    "mpesaReceiptNumber",
    "transactionDate",
    "phoneNumber",
    status
)
SELECT
    format('mp_r30_%05s', gs),
    NOW() - ((gs % 720) || ' minutes')::interval,
    NOW() - ((gs % 720) || ' minutes')::interval,
    format('ord_r30_%05s', gs),
    format('mr_r30_%05s', gs),
    format('cr_r30_%05s', gs),
    CASE WHEN gs % 3 = 0 THEN '0' ELSE NULL END,
    CASE WHEN gs % 3 = 0 THEN 'Synthetic settled' ELSE NULL END,
    CASE WHEN gs % 3 = 0 THEN format('R30RCPT%05s', gs) ELSE NULL END,
    CASE WHEN gs % 3 = 0 THEN '20261202200000' ELSE NULL END,
    format('254700%06s', gs % 1000000),
    CASE WHEN gs % 3 = 0 THEN 'PAID' ELSE 'PENDING' END
FROM generate_series(1, 10000) AS gs
ON CONFLICT ("orderId") DO NOTHING;
