-- 005_commercial_invoice_fields.sql: Add detail, brand, and unit columns for Commercial Invoice / Packing List PDF

ALTER TABLE package_items
    ADD COLUMN IF NOT EXISTS detail TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS brand TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS unit TEXT NOT NULL DEFAULT 'PCS';
