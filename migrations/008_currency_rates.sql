-- 008_currency_rates.sql: Editable currency conversion rates per 1 USD

CREATE TABLE IF NOT EXISTS currency_rates (
    code TEXT PRIMARY KEY CHECK (code IN ('IDR', 'MVR')),
    rate_per_usd NUMERIC(14, 4) NOT NULL CHECK (rate_per_usd > 0),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

INSERT INTO currency_rates (code, rate_per_usd) VALUES
    ('IDR', 15800.0000),
    ('MVR', 15.4200)
ON CONFLICT (code) DO NOTHING;

ALTER TABLE currency_rates ENABLE ROW LEVEL SECURITY;
