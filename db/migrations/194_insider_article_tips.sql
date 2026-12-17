CREATE TABLE insider_article_tips (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    request_key_hash text NOT NULL UNIQUE,
    request_digest text NOT NULL,
    publication_id uuid NOT NULL,
    publication_slug text NOT NULL,
    canonical_url text NOT NULL,
    title text NOT NULL,
    authors jsonb NOT NULL CHECK (jsonb_typeof(authors) = 'array'),
    amount_sats bigint NOT NULL CHECK (amount_sats BETWEEN 21 AND 1000000),
    status text NOT NULL DEFAULT 'creating' CHECK (status IN ('creating','unpaid','paid','expired','failed','refunded')),
    charge_id text UNIQUE,
    invoice text NOT NULL DEFAULT '',
    expires_at timestamptz,
    created_at timestamptz NOT NULL DEFAULT now(),
    checked_at timestamptz,
    paid_at timestamptz
);
CREATE INDEX insider_article_tips_reconcile ON insider_article_tips (checked_at NULLS FIRST,created_at)
  WHERE charge_id IS NOT NULL AND status IN ('creating','unpaid','expired');

-- Provider observations are retained independently of the current status.
-- No author payout or membership entitlement is created by a tip.
CREATE TABLE insider_article_tip_events (
    tip_id uuid NOT NULL REFERENCES insider_article_tips(id),
    evidence_digest text NOT NULL,
    evidence jsonb NOT NULL,
    observed_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tip_id,evidence_digest)
);
