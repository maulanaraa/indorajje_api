CREATE TABLE IF NOT EXISTS package_categories (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO package_categories (name)
VALUES
    ('GENERAL CARGO'),
    ('FASHION & APPAREL'),
    ('COSMETICS & SKINCARE'),
    ('ELECTRONICS'),
    ('FOOD & BEVERAGES')
ON CONFLICT (name) DO NOTHING;
