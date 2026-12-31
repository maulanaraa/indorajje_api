-- Add brand and variation columns to package_items
ALTER TABLE package_items
    ADD COLUMN IF NOT EXISTS brand TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS variation TEXT NOT NULL DEFAULT '';
