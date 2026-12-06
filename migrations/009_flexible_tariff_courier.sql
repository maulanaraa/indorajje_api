-- 009_flexible_tariff_courier.sql: Allow adding custom expedition/courier names in tariffs

ALTER TABLE tariffs
    DROP CONSTRAINT IF EXISTS tariffs_courier_check;
