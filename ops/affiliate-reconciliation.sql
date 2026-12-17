-- psql -X -v ON_ERROR_STOP=1 -f ops/affiliate-reconciliation.sql
-- Read-only. A legacy time match is a review aid, never authority to pay.
BEGIN ISOLATION LEVEL REPEATABLE READ READ ONLY;
SET LOCAL TIME ZONE 'UTC';
SET LOCAL statement_timeout = '20s';

-- Exact reconciliation for post-migration payments, including deleted codes.
SELECT to_regclass('public.ticket_discount_quotes') IS NOT NULL AS has_quotes \gset
\if :has_quotes
SELECT q.provider, left(md5(q.checkout_id), 8) AS payment, q.code_name_snapshot,
       q.tickets_count AS quoted, u.tickets_count AS credited,
       q.earned_sats AS expected_sats, u.earned_sats AS credited_sats
FROM ticket_discount_quotes q
LEFT JOIN affiliate_usages u ON u.ticket_discount_quote_id=q.id
WHERE q.settled_at IS NOT NULL AND q.affiliate_email IS NOT NULL
  AND (u.id IS NULL OR u.tickets_count<>q.tickets_count OR u.earned_sats<>q.earned_sats
       OR u.saved_sats<>q.saved_sats OR u.affiliate_email<>q.affiliate_email
       OR u.code_name_snapshot<>q.code_name_snapshot)
ORDER BY q.settled_at;
\endif

-- Legacy codes have no provider reference on their usages. For imported rows
-- use checkout time, for live rows use issuance time. Exclude old QR codes
-- replaced by transfers. Buyer-only splits still need a usage row.
WITH sales AS (
    SELECT r.discount_id,r.conference_id,r.platform,r.checkout_id,
           min(r.registered_at) AS started,min(r.created_at) AS issued,count(*) AS tickets
    FROM registrations r JOIN discounts d ON d.id=r.discount_id
    WHERE r.platform IN ('opennode','stripe') AND r.amount_paid>0
      AND r.registered_at>='2026-05-08' AND NOT r.revoked
      AND (d.affiliate_email IS NOT NULL OR d.affiliate_person_id IS NOT NULL
           OR EXISTS (SELECT 1 FROM affiliate_usages u WHERE u.discount_id=d.id))
      AND NOT EXISTS (SELECT 1 FROM ticket_transfers t WHERE t.registration_id=r.id AND t.accepted_at IS NOT NULL)
    GROUP BY 1,2,3,4
), candidates AS (
    SELECT s.*,u.id AS usage_id,u.tickets_count,u.earned_sats,
           count(s.checkout_id) OVER (PARTITION BY u.id) AS possible_sales
    FROM sales s LEFT JOIN affiliate_usages u
      ON u.discount_id=s.discount_id AND u.conference_id=s.conference_id AND u.tickets_count>0
      AND (abs(extract(epoch FROM s.issued-u.created_at))<300
           OR (s.started<'2026-06-05' AND abs(extract(epoch FROM s.started-u.created_at))<1800))
), summary AS (
    SELECT discount_id,conference_id,platform,checkout_id,started,issued,tickets,
           coalesce(sum(tickets_count),0) AS credited,coalesce(sum(earned_sats),0) AS earned,
           bool_or(usage_id IS NOT NULL AND possible_sales>1) AS ambiguous
    FROM candidates GROUP BY 1,2,3,4,5,6,7
)
SELECT c.tag,d.code_name,s.started::date AS sale_date,s.platform,left(md5(s.checkout_id),8) AS payment,
       s.tickets,s.credited,s.earned,s.ambiguous
FROM summary s JOIN conferences c ON c.id=s.conference_id JOIN discounts d ON d.id=s.discount_id
WHERE (s.tickets<>s.credited OR s.ambiguous)
\if :has_quotes
  AND NOT EXISTS (SELECT 1 FROM ticket_discount_quotes q
      WHERE q.provider=s.platform AND q.checkout_id=s.checkout_id AND q.discount_ref=s.discount_id)
\endif
ORDER BY s.started;
ROLLBACK;
