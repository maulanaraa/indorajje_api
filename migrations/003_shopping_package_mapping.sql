-- 003_shopping_package_mapping.sql: Link shopping requests to warehouse package items

ALTER TABLE shopping_requests
    ADD COLUMN IF NOT EXISTS mapped_package_id UUID REFERENCES packages(id) ON DELETE SET NULL,
    ADD COLUMN IF NOT EXISTS item_status TEXT NOT NULL DEFAULT 'PENDING';

CREATE TABLE IF NOT EXISTS package_items (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    package_id UUID NOT NULL REFERENCES packages(id) ON DELETE CASCADE,
    shopping_request_id UUID REFERENCES shopping_requests(id) ON DELETE SET NULL,
    name TEXT NOT NULL,
    qty INT NOT NULL DEFAULT 1 CHECK (qty > 0),
    unit_price_usd NUMERIC(14, 2) NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX IF NOT EXISTS idx_package_items_package ON package_items(package_id);
CREATE UNIQUE INDEX IF NOT EXISTS idx_package_items_unique_sr ON package_items(package_id, shopping_request_id) WHERE shopping_request_id IS NOT NULL;
