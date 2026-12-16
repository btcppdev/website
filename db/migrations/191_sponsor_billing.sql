ALTER TABLE organizations ADD COLUMN billing_company text NOT NULL DEFAULT '', ADD COLUMN billing_address text NOT NULL DEFAULT '';
ALTER TABLE sponsorships ADD COLUMN contract_usd_cents bigint NOT NULL DEFAULT 0 CHECK(contract_usd_cents >= 0),
 ADD COLUMN billed_usd_cents bigint NOT NULL DEFAULT 0 CHECK(billed_usd_cents >= 0),
 ADD COLUMN received_usd_cents bigint NOT NULL DEFAULT 0 CHECK(received_usd_cents >= 0),
 ADD COLUMN billing_state text NOT NULL DEFAULT 'unbilled';
