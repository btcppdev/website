CREATE INDEX insider_article_tips_paid_publication
  ON insider_article_tips (publication_id) INCLUDE (amount_sats)
  WHERE status = 'paid';
