-- A pending row freezes the exact Stripe creation request across retries.
-- Active subscription bindings remain independent, including their default cards.
CREATE TABLE service_stripe_customers (
    person_id uuid NOT NULL REFERENCES people(id) ON DELETE CASCADE,
    live boolean NOT NULL,
    request_id uuid NOT NULL DEFAULT gen_random_uuid() UNIQUE,
    customer_id text CHECK (customer_id ~ '^cus_[a-zA-Z0-9_-]+$'),
    pending_email text,
    created_at timestamptz NOT NULL DEFAULT now(),
    lease_until timestamptz,
    PRIMARY KEY (person_id, live),
    UNIQUE (live, customer_id),
    CHECK ((customer_id IS NULL) = (pending_email IS NOT NULL)),
    CHECK (customer_id IS NULL OR lease_until IS NULL)
);

-- These snapshots survive account deletion for reconciliation. NULL on previously
-- submitted checkouts means the original request used customer_email.
ALTER TABLE service_stripe_checkouts
    ADD COLUMN stripe_customer_id text,
    ADD COLUMN stripe_customer_live boolean NOT NULL DEFAULT false,
    ADD CHECK (stripe_customer_id IS NULL OR
        (stripe_customer_id ~ '^cus_[a-zA-Z0-9_-]+$' AND provider_started_at IS NOT NULL));

ALTER TABLE service_payment_attempts
    ADD COLUMN use_stripe_customer boolean NOT NULL DEFAULT false,
    ADD COLUMN stripe_customer_id text,
    ADD COLUMN stripe_customer_live boolean NOT NULL DEFAULT false,
    ADD CHECK (NOT use_stripe_customer OR provider='stripe'),
    ADD CHECK (stripe_customer_id IS NULL OR
        (use_stripe_customer AND stripe_customer_id ~ '^cus_[a-zA-Z0-9_-]+$'));

-- Once a request could have reached Stripe, retries must keep the same customer.
CREATE FUNCTION reject_service_customer_rewrite() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'Stripe customer identity cannot be rewritten' USING ERRCODE='23514';
END;
$$;

CREATE TRIGGER service_stripe_profile_protected
BEFORE UPDATE ON service_stripe_customers
FOR EACH ROW WHEN (OLD.person_id <> NEW.person_id OR OLD.live <> NEW.live
    OR OLD.request_id <> NEW.request_id OR OLD.created_at <> NEW.created_at
    OR (OLD.customer_id IS NOT NULL AND OLD.customer_id IS DISTINCT FROM NEW.customer_id)
    OR (NEW.customer_id IS NULL AND OLD.pending_email IS DISTINCT FROM NEW.pending_email))
EXECUTE FUNCTION reject_service_customer_rewrite();

CREATE TRIGGER service_stripe_checkout_customer_protected
BEFORE UPDATE OF stripe_customer_id, stripe_customer_live ON service_stripe_checkouts
FOR EACH ROW WHEN ((OLD.provider_started_at IS NOT NULL OR OLD.stripe_session_id IS NOT NULL)
    AND (OLD.stripe_customer_id IS DISTINCT FROM NEW.stripe_customer_id
         OR OLD.stripe_customer_live <> NEW.stripe_customer_live))
EXECUTE FUNCTION reject_service_customer_rewrite();

CREATE TRIGGER service_payment_customer_protected
BEFORE UPDATE OF use_stripe_customer, stripe_customer_id, stripe_customer_live ON service_payment_attempts
FOR EACH ROW WHEN (OLD.use_stripe_customer <> NEW.use_stripe_customer
    OR ((OLD.stripe_customer_id IS NOT NULL OR OLD.provider_reference IS NOT NULL)
        AND (OLD.stripe_customer_id IS DISTINCT FROM NEW.stripe_customer_id
             OR OLD.stripe_customer_live <> NEW.stripe_customer_live)))
EXECUTE FUNCTION reject_service_customer_rewrite();
