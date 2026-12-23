ALTER TABLE shopping_requests DROP CONSTRAINT IF EXISTS shopping_requests_status_check;
ALTER TABLE shopping_requests ADD CONSTRAINT shopping_requests_status_check
  CHECK (status IN ('PENDING_QUOTE', 'QUOTED', 'APPROVED', 'PAID', 'PURCHASED', 'IN_WAREHOUSE', 'REJECTED'));
