ALTER TABLE shopping_requests
    ADD COLUMN IF NOT EXISTS synced_to_sheet_at TIMESTAMPTZ;
