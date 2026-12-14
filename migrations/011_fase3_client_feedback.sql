-- Migration 011: Fase 3 Client Feedback (Assisted Shopping Brand/Color/Size/RejectReason/5-Day AutoCancel, Package Categories/CreatedBy/MissingDocs, Invoice Additional Fees)

ALTER TABLE shopping_requests
    ADD COLUMN IF NOT EXISTS brand TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS color TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS size TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS reject_reason TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS quoted_at TIMESTAMPTZ;

ALTER TABLE packages
    ADD COLUMN IF NOT EXISTS categories TEXT NOT NULL DEFAULT 'GENERAL CARGO',
    ADD COLUMN IF NOT EXISTS created_by_name TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS missing_docs_resolved BOOLEAN NOT NULL DEFAULT FALSE;

ALTER TABLE invoices
    ADD COLUMN IF NOT EXISTS additional_fees JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN IF NOT EXISTS package_contents TEXT NOT NULL DEFAULT '',
    ADD COLUMN IF NOT EXISTS shipment_date TEXT NOT NULL DEFAULT '';
