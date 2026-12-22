ALTER TABLE packages DROP CONSTRAINT IF EXISTS packages_status_check;
ALTER TABLE packages ADD CONSTRAINT packages_status_check CHECK (
    status = ANY (ARRAY['DRAFT'::text, 'ACTION_REQUIRED'::text, 'IN_REVIEW'::text, 'READY_TO_SEND'::text, 'SHIP_REQUESTED'::text, 'SHIPPED'::text, 'DISCARDED'::text])
);
