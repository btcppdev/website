-- One personal ticket discount per verified paid annual Insider term.
-- Uses are counted by ordinary ticket settlement; no checkout holds are added.
ALTER TABLE discounts ADD COLUMN insider_member_only boolean NOT NULL DEFAULT false;
CREATE TABLE insider_ticket_benefits (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 person_id uuid NOT NULL REFERENCES people(id) ON DELETE CASCADE,
 purchase_id uuid NOT NULL UNIQUE REFERENCES service_purchase_requests(id),
 attempt_id uuid NOT NULL REFERENCES service_payment_attempts(id),
 discount_id uuid NOT NULL UNIQUE REFERENCES discounts(id),
 starts_at timestamptz NOT NULL,
 ends_at timestamptz NOT NULL CHECK(ends_at > starts_at),
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(person_id,starts_at,ends_at)
);
CREATE INDEX insider_ticket_benefits_person ON insider_ticket_benefits(person_id,ends_at DESC);
