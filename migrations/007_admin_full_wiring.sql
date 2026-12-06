-- 007_admin_full_wiring.sql: Tables & columns for full Admin operational wiring

ALTER TABLE shipments
    ADD COLUMN IF NOT EXISTS pieces JSONB NOT NULL DEFAULT '[]'::jsonb;

CREATE TABLE IF NOT EXISTS package_charges (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    package_id UUID NOT NULL REFERENCES packages(id) ON DELETE CASCADE,
    label TEXT NOT NULL,
    amount_usd NUMERIC(14, 2) NOT NULL DEFAULT 0,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS vendors (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT UNIQUE NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO vendors (name) VALUES
    ('Shopee'),
    ('Tokopedia'),
    ('Lazada'),
    ('Blibli'),
    ('JNE'),
    ('J&T Express')
ON CONFLICT (name) DO NOTHING;

CREATE TABLE IF NOT EXISTS pre_arrivals (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    suite_no TEXT NOT NULL,
    tracking_no TEXT NOT NULL,
    vendor TEXT NOT NULL DEFAULT '',
    courier TEXT NOT NULL DEFAULT '',
    eta_date TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'EXPECTED',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS shipment_exports (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    serial TEXT UNIQUE NOT NULL,
    mawb TEXT NOT NULL,
    dispatch_date TEXT NOT NULL DEFAULT '',
    to_country TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'EXPORT GENERATED',
    boxes JSONB NOT NULL DEFAULT '[]'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS shopping_pickups (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    order_no TEXT NOT NULL,
    customer_name TEXT NOT NULL,
    vendor TEXT NOT NULL DEFAULT '',
    location TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'SCHEDULED',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

ALTER TABLE package_charges ENABLE ROW LEVEL SECURITY;
ALTER TABLE vendors ENABLE ROW LEVEL SECURITY;
ALTER TABLE pre_arrivals ENABLE ROW LEVEL SECURITY;
ALTER TABLE shipment_exports ENABLE ROW LEVEL SECURITY;
ALTER TABLE shopping_pickups ENABLE ROW LEVEL SECURITY;
