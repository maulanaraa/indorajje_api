-- Multi-item support for Assisted Shopping requests (1 request -> N items)
CREATE TABLE IF NOT EXISTS shopping_request_items (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    request_id UUID NOT NULL REFERENCES shopping_requests(id) ON DELETE CASCADE,
    product_name TEXT NOT NULL,
    product_url TEXT NOT NULL,
    qty INTEGER NOT NULL DEFAULT 1 CHECK (qty > 0),
    notes TEXT NOT NULL DEFAULT '',
    brand TEXT NOT NULL DEFAULT '',
    color TEXT NOT NULL DEFAULT '',
    size TEXT NOT NULL DEFAULT '',
    unit_price_usd NUMERIC(14, 2) NOT NULL DEFAULT 0,
    available BOOLEAN NOT NULL DEFAULT TRUE,
    item_status TEXT NOT NULL DEFAULT 'PENDING_QUOTE',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_shopping_request_items_request_id
    ON shopping_request_items(request_id);

ALTER TABLE shopping_request_items ENABLE ROW LEVEL SECURITY;
