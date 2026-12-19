-- Freeze the gross USD funding credit separately from the unchanged satoshi
-- tip and author earnings ledgers. Delivery survives closed browser sessions.
CREATE TABLE insider_tip_funding (
    tip_id uuid PRIMARY KEY REFERENCES insider_article_tips(id) ON DELETE CASCADE,
    contributor_id text NOT NULL DEFAULT '',
    amount_cents bigint NOT NULL CHECK (amount_cents BETWEEN 0 AND 100000000),
    rate_usd numeric NOT NULL CHECK (rate_usd > 0),
    quoted_at timestamptz NOT NULL,
    settled_at timestamptz,
    reversed_at timestamptz,
    settlement_accepted_at timestamptz,
    reversal_accepted_at timestamptz,
    attempts bigint NOT NULL DEFAULT 0,
    next_attempt_at timestamptz NOT NULL DEFAULT now(),
    lease_until timestamptz NOT NULL DEFAULT '-infinity',
    CHECK (reversed_at IS NULL OR settled_at IS NOT NULL),
    CHECK (reversal_accepted_at IS NULL OR settlement_accepted_at IS NOT NULL)
);
CREATE INDEX insider_tip_funding_due ON insider_tip_funding(next_attempt_at,tip_id)
    WHERE settled_at IS NOT NULL AND (settlement_accepted_at IS NULL OR
      (reversed_at IS NOT NULL AND reversal_accepted_at IS NULL));
