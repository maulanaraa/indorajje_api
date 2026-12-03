-- IndoRaajje Initial PostgreSQL Schema (Fresh Database, UTC TIMESTAMPTZ, NUMERIC Precision)

CREATE EXTENSION IF NOT EXISTS "pgcrypto";

-- Atomic Sequences (Anti Race Condition)
CREATE SEQUENCE IF NOT EXISTS suite_no_seq START 1050;
CREATE SEQUENCE IF NOT EXISTS package_no_seq START 100;
CREATE SEQUENCE IF NOT EXISTS shipment_no_seq START 100;
CREATE SEQUENCE IF NOT EXISTS shopping_no_seq START 100;
CREATE SEQUENCE IF NOT EXISTS invoice_no_seq START 100;

CREATE TABLE IF NOT EXISTS users (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    suite_no TEXT UNIQUE NOT NULL,
    name TEXT NOT NULL,
    email TEXT UNIQUE NOT NULL,
    phone TEXT NOT NULL DEFAULT '',
    password_hash TEXT NOT NULL DEFAULT '',
    auth_provider TEXT NOT NULL DEFAULT 'LOCAL' CHECK (auth_provider IN ('LOCAL', 'GOOGLE')),
    google_sub TEXT UNIQUE,
    role TEXT NOT NULL DEFAULT 'CUSTOMER' CHECK (role IN ('CUSTOMER', 'ADMIN', 'SUPER_ADMIN')),
    verified BOOLEAN NOT NULL DEFAULT FALSE,
    active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS customer_addresses (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    label TEXT NOT NULL,
    country TEXT NOT NULL,
    city TEXT NOT NULL,
    address_line TEXT NOT NULL,
    postal_code TEXT NOT NULL DEFAULT '',
    is_default BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS racks (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    code TEXT UNIQUE NOT NULL,
    zone TEXT NOT NULL DEFAULT 'MAIN',
    capacity INT NOT NULL DEFAULT 50,
    active BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS tariffs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    country_code TEXT NOT NULL,
    country_name TEXT NOT NULL,
    zone INT,
    courier TEXT NOT NULL CHECK (courier IN ('DHL', 'EMS', 'GOORITA', 'REDBOX')),
    package_type TEXT NOT NULL DEFAULT 'PACKAGE' CHECK (package_type IN ('PACKAGE', 'DOCUMENT')),
    weight_kg NUMERIC(10, 2) NOT NULL,
    price_idr NUMERIC(14, 2) NOT NULL,
    addon_half_kg_idr NUMERIC(14, 2),
    eta_days TEXT NOT NULL,
    active BOOLEAN NOT NULL DEFAULT TRUE
);

CREATE TABLE IF NOT EXISTS extra_charges (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    name TEXT NOT NULL,
    amount_usd NUMERIC(14, 2) NOT NULL,
    charge_type TEXT NOT NULL DEFAULT 'FIXED',
    active BOOLEAN NOT NULL DEFAULT TRUE
);

CREATE TABLE IF NOT EXISTS shopping_requests (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    order_no TEXT UNIQUE NOT NULL,
    user_id UUID NOT NULL REFERENCES users(id),
    product_name TEXT NOT NULL,
    product_url TEXT NOT NULL,
    qty INT NOT NULL CHECK (qty > 0),
    notes TEXT NOT NULL DEFAULT '',
    item_price_usd NUMERIC(14, 2),
    margin_usd NUMERIC(14, 2),
    total_quote_usd NUMERIC(14, 2),
    status TEXT NOT NULL DEFAULT 'PENDING_QUOTE'
        CHECK (status IN ('PENDING_QUOTE', 'QUOTED', 'PAID', 'PURCHASED', 'IN_WAREHOUSE', 'REJECTED')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS packages (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    package_no TEXT UNIQUE NOT NULL,
    user_id UUID NOT NULL REFERENCES users(id),
    rack_id UUID REFERENCES racks(id),
    source TEXT NOT NULL CHECK (source IN ('ASSISTED', 'SELF')),
    local_tracking_no TEXT NOT NULL DEFAULT '',
    courier_local TEXT NOT NULL DEFAULT '',
    vendor_name TEXT NOT NULL DEFAULT '',
    description TEXT NOT NULL DEFAULT '',
    declared_value_usd NUMERIC(14, 2) NOT NULL DEFAULT 0,
    actual_weight_kg NUMERIC(10, 2) NOT NULL DEFAULT 0,
    length_cm NUMERIC(10, 2) NOT NULL DEFAULT 0,
    width_cm NUMERIC(10, 2) NOT NULL DEFAULT 0,
    height_cm NUMERIC(10, 2) NOT NULL DEFAULT 0,
    vol_weight_kg NUMERIC(10, 2) NOT NULL DEFAULT 0,
    invoice_file_key TEXT NOT NULL DEFAULT '',
    invoice_verify_status TEXT NOT NULL DEFAULT 'PENDING_REVIEW'
        CHECK (invoice_verify_status IN ('PENDING_REVIEW', 'APPROVED', 'REJECTED')),
    reject_reason TEXT NOT NULL DEFAULT '',
    photo_keys JSONB NOT NULL DEFAULT '[]'::jsonb,
    status TEXT NOT NULL DEFAULT 'DRAFT'
        CHECK (status IN ('DRAFT', 'ACTION_REQUIRED', 'READY_TO_SEND', 'SHIP_REQUESTED', 'SHIPPED', 'DISCARDED')),
    storage_warning_sent_at TIMESTAMPTZ,
    received_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at TIMESTAMPTZ
);

CREATE TABLE IF NOT EXISTS shipments (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    shipment_no TEXT UNIQUE NOT NULL,
    tracking_code TEXT UNIQUE NOT NULL,
    user_id UUID NOT NULL REFERENCES users(id),
    address_id UUID NOT NULL REFERENCES customer_addresses(id),
    courier TEXT NOT NULL CHECK (courier IN ('DHL', 'EMS', 'GOORITA', 'REDBOX')),
    courier_awb TEXT NOT NULL DEFAULT '',
    to_country TEXT NOT NULL,
    total_weight_kg NUMERIC(10, 2) NOT NULL DEFAULT 0,
    shipping_fee_usd NUMERIC(14, 2) NOT NULL DEFAULT 0,
    locked BOOLEAN NOT NULL DEFAULT FALSE,
    status TEXT NOT NULL DEFAULT 'SHIP_REQUEST'
        CHECK (status IN ('SHIP_REQUEST', 'PENDING_PAYMENT', 'READY_TO_SHIP', 'SHIPPED')),
    payment_status TEXT NOT NULL DEFAULT 'UNPAID'
        CHECK (payment_status IN ('UNPAID', 'PENDING_APPROVAL', 'PAID')),
    idempotency_key TEXT UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    deleted_at TIMESTAMPTZ
);

-- One package can belong to at most one shipment
CREATE TABLE IF NOT EXISTS shipment_packages (
    shipment_id UUID NOT NULL REFERENCES shipments(id) ON DELETE CASCADE,
    package_id UUID UNIQUE NOT NULL REFERENCES packages(id),
    PRIMARY KEY (shipment_id, package_id)
);

-- Currency rates (IDR, USD, MVR) are locked at invoice creation time
CREATE TABLE IF NOT EXISTS invoices (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    invoice_no TEXT UNIQUE NOT NULL,
    user_id UUID NOT NULL REFERENCES users(id),
    type TEXT NOT NULL CHECK (type IN ('ASSISTED_PURCHASE', 'SHIPPING_FREIGHT')),
    reference_id UUID NOT NULL,
    amount_idr NUMERIC(14, 2) NOT NULL,
    amount_usd NUMERIC(14, 2) NOT NULL,
    amount_mvr NUMERIC(14, 2) NOT NULL,
    proof_file_key TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL DEFAULT 'UNPAID'
        CHECK (status IN ('UNPAID', 'PENDING_APPROVAL', 'PAID', 'REJECTED')),
    idempotency_key TEXT UNIQUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS tracking_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    shipment_id UUID NOT NULL REFERENCES shipments(id) ON DELETE CASCADE,
    timestamp_utc TIMESTAMPTZ NOT NULL,
    location TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN (
        'WAREHOUSE_RECEIVED', 'IN_TRANSIT', 'CUSTOMS_CLEARANCE',
        'OUT_FOR_DELIVERY', 'DELIVERED', 'EXCEPTION_HOLD'
    )),
    description TEXT NOT NULL,
    source TEXT NOT NULL CHECK (source IN ('DHL_API', '17TRACK', 'MANUAL_ADMIN')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS audit_logs (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    actor_user_id UUID NOT NULL REFERENCES users(id),
    action TEXT NOT NULL,
    entity_type TEXT NOT NULL,
    entity_id UUID NOT NULL,
    before_data JSONB,
    after_data JSONB,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS notifications (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    title TEXT NOT NULL,
    body TEXT NOT NULL DEFAULT '',
    href TEXT NOT NULL DEFAULT '',
    is_read BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS email_verifications (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT UNIQUE NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    verified_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS password_resets (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT UNIQUE NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    used_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS refresh_tokens (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id UUID NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    token_hash TEXT UNIQUE NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    revoked BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

-- Required Indexes
CREATE INDEX IF NOT EXISTS idx_users_suite_no ON users(suite_no);
CREATE INDEX IF NOT EXISTS idx_packages_user_status ON packages(user_id, status) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_shipments_tracking_code ON shipments(tracking_code);
CREATE INDEX IF NOT EXISTS idx_shipments_user_status ON shipments(user_id, status) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS idx_tracking_events_shipment_ts ON tracking_events(shipment_id, timestamp_utc DESC);
CREATE INDEX IF NOT EXISTS idx_notifications_user_unread ON notifications(user_id, is_read, created_at DESC);
CREATE INDEX IF NOT EXISTS idx_tariffs_lookup ON tariffs(country_code, courier, package_type, weight_kg) WHERE active = TRUE;
