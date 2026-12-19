-- Aggregate service subscription evidence only. No emails, account IDs or Stripe IDs.
-- Missing mode is flagged in both rows. Unbound checkouts have no mode yet.
BEGIN READ ONLY;
WITH links AS (
 SELECT c.person_id, c.product_family, CASE WHEN jsonb_typeof(s.binding->'Live')='boolean' THEN s.binding->>'Live' END AS mode,
        s.binding->>'CustomerID' AS customer,
        s.binding->>'PersonID' AS owner, c.closed_at IS NULL AS current_checkout,
        s.binding->>'SubscriptionID'=s.subscription_id AND s.binding->>'IntentID'=c.id::text AS verified
 FROM service_stripe_subscriptions s JOIN service_stripe_checkouts c ON c.id=s.checkout_id
), accounts AS (
 SELECT mode,person_id,count(DISTINCT customer) AS customers,count(DISTINCT product_family) AS products
 FROM links WHERE person_id IS NOT NULL GROUP BY mode,person_id
), customers AS (
 SELECT mode,customer,count(DISTINCT owner) AS owners
 FROM links GROUP BY mode,customer
)
SELECT CASE m.mode WHEN 'true' THEN 'live' ELSE 'test' END AS stripe_mode,
 (SELECT count(*) FROM links WHERE mode=m.mode AND product_family='alerts') AS alerts,
 (SELECT count(*) FROM links WHERE mode=m.mode AND product_family='insider') AS insider,
 (SELECT count(*) FROM links WHERE mode=m.mode AND current_checkout) AS current_checkouts,
 (SELECT count(*) FROM accounts WHERE mode=m.mode AND customers=1) AS single_customer_accounts,
 (SELECT count(*) FROM accounts WHERE mode=m.mode AND customers>1) AS multiple_customer_accounts,
 (SELECT count(*) FROM accounts WHERE mode=m.mode AND products>1) AS both_products,
 (SELECT count(*) FROM customers WHERE mode=m.mode AND owners>1) AS multiple_owner_customers,
 (SELECT count(*) FROM links WHERE mode=m.mode AND person_id IS NULL) AS deleted_accounts_bindings,
 (SELECT count(*) FROM links WHERE (mode=m.mode OR mode IS NULL) AND
  (mode IS NULL OR verified IS NOT TRUE OR owner IS DISTINCT FROM person_id::text OR customer IS NULL OR customer !~ '^cus_[a-zA-Z0-9_-]+$')) AS review_bindings,
 (SELECT count(*) FROM service_stripe_checkouts c WHERE c.closed_at IS NULL AND NOT EXISTS
  (SELECT 1 FROM service_stripe_subscriptions s WHERE s.checkout_id=c.id)) AS unbound_open_all_modes
FROM (VALUES ('true'),('false')) m(mode);
ROLLBACK;
