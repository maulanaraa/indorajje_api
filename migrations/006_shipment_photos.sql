-- 006_shipment_photos.sql: Store uploaded photo object keys on shipments

ALTER TABLE shipments
    ADD COLUMN IF NOT EXISTS photo_keys JSONB NOT NULL DEFAULT '[]'::jsonb;
