-- A provider payment can fulfill at most one reservation. Pre-reservation
-- checkouts are protected by the existing conference lock and registrations.
CREATE UNIQUE INDEX ticket_reservations_payment_key
    ON ticket_reservations(provider,provider_id) WHERE provider_id <> '';

ALTER TABLE ticket_reservations ADD COLUMN discounts_quoted boolean NOT NULL DEFAULT false;

-- One row per eligible code, including ordinary (non-affiliate) discounts.
-- Keep the original discount UUID even if the owner deletes their code.
CREATE TABLE ticket_discount_quotes (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    reservation_id uuid REFERENCES ticket_reservations(id) ON DELETE SET NULL,
    provider text NOT NULL CHECK (provider IN ('stripe','opennode')),
    checkout_id text CHECK (checkout_id <> ''),
    discount_ref uuid NOT NULL,
    code_name_snapshot citext NOT NULL,
    affiliate_email citext,
    affiliate_person_id uuid REFERENCES people(id) ON DELETE SET NULL,
    tickets_count integer NOT NULL CHECK (tickets_count > 0),
    currency text NOT NULL CHECK (currency <> ''),
    original_cents bigint NOT NULL CHECK (original_cents >= 0),
    discounted_cents bigint NOT NULL CHECK (discounted_cents >= 0),
    saved_cents bigint NOT NULL CHECK (saved_cents >= 0),
    earned_cents bigint NOT NULL CHECK (earned_cents >= 0),
    saved_sats bigint NOT NULL CHECK (saved_sats >= 0),
    earned_sats bigint NOT NULL CHECK (earned_sats >= 0),
    btc_price numeric CHECK (btc_price > 0),
    rate_source text,
    quoted_at timestamptz NOT NULL DEFAULT now(),
    settled_at timestamptz,
    UNIQUE (reservation_id,discount_ref),
    UNIQUE (provider,checkout_id,discount_ref),
    CHECK ((checkout_id IS NULL) = (settled_at IS NULL)),
    CHECK (affiliate_email IS NULL OR (btc_price IS NOT NULL AND rate_source IS NOT NULL))
);

ALTER TABLE affiliate_usages
    ADD COLUMN ticket_discount_quote_id uuid UNIQUE REFERENCES ticket_discount_quotes(id);
