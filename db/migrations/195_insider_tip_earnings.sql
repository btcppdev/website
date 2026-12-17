ALTER TABLE insider_article_tips ADD COLUMN allocation jsonb;

CREATE TABLE insider_tip_author_earnings (
    tip_id uuid NOT NULL REFERENCES insider_article_tips(id),
    person_id uuid NOT NULL,
    kind text NOT NULL CHECK (kind IN ('accrual','reversal')),
    amount_sats bigint NOT NULL,
    recorded_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (tip_id,person_id,kind),
    CHECK ((kind='accrual' AND amount_sats>=0) OR (kind='reversal' AND amount_sats<=0))
);
CREATE INDEX insider_tip_author_earnings_person ON insider_tip_author_earnings(person_id,recorded_at);
