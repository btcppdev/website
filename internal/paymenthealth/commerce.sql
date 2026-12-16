-- Each UNION branch owns its records. Invoices, upgrades, service orders and
-- linked mixed carts are excluded from their generic order branch to avoid
-- counting the same payment twice. No provider calls or raw PII are needed.
WITH services AS MATERIALIZED (
 SELECT r.id,r.order_id,r.request_key,r.quote_snapshot,r.created_at,
        o.status,o.updated_at,o.checkout_expires_at,o.payment_provider,
        a.id attempt_id,a.provider,coalesce(a.provider_reference,'') reference,a.settled_at,
        a.settled_at IS NOT NULL paid,
        (x.attempt_id IS NOT NULL OR (o.status='cancelled' AND a.id IS NULL)) closed,
        (o.status IN ('refunded','partially_refunded') OR EXISTS(
          SELECT 1 FROM service_payment_refunds f WHERE f.attempt_id=a.id)) refunded,
        CASE
         WHEN a.settled_at IS NOT NULL AND o.status NOT IN ('paid','refunded','partially_refunded') THEN 'settlement_not_applied'
         WHEN a.settled_at IS NOT NULL AND o.status='paid' AND j.state='review' THEN 'fulfillment_review'
         WHEN a.settled_at<=$2::timestamptz-interval '2 minutes' AND o.status='paid' AND (
           j.state='pending' OR
           (j.attempt_id IS NULL AND (r.quote_snapshot->>'product_code' LIKE 'insider.%'
             OR r.quote_snapshot->>'product_code' LIKE 'expedition.%'
             OR r.quote_snapshot->>'product_code' LIKE 'seasonpass.%')) OR
           (r.quote_snapshot->>'product_code' LIKE 'alerts.%' AND NOT EXISTS(
             SELECT 1 FROM service_entitlements e WHERE e.purchase_id=r.id))) THEN 'fulfillment_pending'
         ELSE '' END fulfillment_issue
 FROM service_purchase_requests r JOIN shop_orders o ON o.id=r.order_id
 LEFT JOIN service_payment_attempts a ON a.purchase_id=r.id
 LEFT JOIN service_payment_checkout_expirations x ON x.attempt_id=a.id
 LEFT JOIN service_fulfillment_jobs j ON j.attempt_id=a.id
), first_invoice AS MATERIALIZED (
 -- The initial subscription record owns the first locally recorded invoice.
 -- Later invoices are observations, not a complete count of renewal attempts.
 SELECT DISTINCT ON(checkout_id) * FROM service_stripe_invoices ORDER BY checkout_id,starts_at,invoice_id
), records(id,product_code,kind,provider,created_at,observed_at,cohort_at,eligible_at,
           paid,closed,failed,refunded,rate_known,reason,since) AS (
 -- Standard ticket reservations, including linked ticket + merchandise carts.
 SELECT 'ticket:'||r.id, CASE WHEN o.id IS NULL THEN 'tickets' ELSE 'mixed' END,'checkout',r.provider,
        r.created_at,greatest(r.updated_at,o.updated_at),r.created_at,r.created_at+interval '35 minutes',
        r.status='fulfilled' OR o.paid_at IS NOT NULL,r.status='released' AND o.paid_at IS NULL,false,
        coalesce(o.status IN ('refunded','partially_refunded'),false),true,
        CASE
         WHEN o.id IS NOT NULL AND (o.paid_at IS NOT NULL OR r.status='fulfilled') AND
           (r.status<>'fulfilled' OR o.status NOT IN ('paid','refunded','partially_refunded')) THEN 'mixed_fulfillment_pending'
         WHEN r.status='pending' AND r.provider_id='' AND r.created_at<=$2::timestamptz-interval '2 minutes' THEN 'checkout_unlinked'
         WHEN r.status='pending' AND r.provider_id<>'' AND r.created_at<=$2::timestamptz-interval '35 minutes' THEN 'checkout_overdue'
         ELSE '' END,r.created_at
 FROM ticket_reservations r LEFT JOIN shop_orders o
   ON r.provider_id<>'' AND o.payment_provider=r.provider AND o.payment_provider_id=r.provider_id
   AND o.checkout_kind IN ('ticket','mixed')

 UNION ALL
 -- All shop orders, including organization shops, POS, manual and unknown types.
 -- Services and invoices have their own authoritative payment evidence below.
 SELECT 'shop:'||o.id, CASE o.checkout_kind WHEN 'mixed' THEN 'mixed' WHEN 'ticket' THEN 'tickets'
          WHEN 'merch' THEN 'shop' ELSE 'other' END,'checkout',coalesce(nullif(o.payment_provider,''),'unknown'),
        o.created_at,o.updated_at,o.created_at,coalesce(o.checkout_expires_at,o.created_at+interval '30 minutes')+interval '5 minutes',
        o.paid_at IS NOT NULL OR o.status IN ('paid','refunded','partially_refunded'),o.status='cancelled',false,
        o.status IN ('refunded','partially_refunded'),true,
        CASE WHEN o.status='pending' AND o.source='online' AND o.payment_provider IN ('stripe','opennode')
          AND o.payment_provider_id='' AND o.created_at<=$2::timestamptz-interval '2 minutes' THEN 'checkout_unlinked'
         WHEN o.status='pending' AND coalesce(o.checkout_expires_at,o.created_at+interval '30 minutes')<=$2::timestamptz-interval '5 minutes' THEN 'checkout_overdue'
         ELSE '' END,o.created_at
 FROM shop_orders o
 WHERE NOT EXISTS(SELECT 1 FROM service_purchase_requests p WHERE p.order_id=o.id)
   AND NOT EXISTS(SELECT 1 FROM service_stripe_invoices i WHERE i.order_id=o.id)
   AND NOT EXISTS(SELECT 1 FROM alerts_stripe_increase_payments i WHERE i.order_id=o.id)
   AND NOT EXISTS(SELECT 1 FROM ticket_reservations r WHERE r.provider_id<>'' AND r.provider=o.payment_provider
      AND r.provider_id=o.payment_provider_id AND o.checkout_kind IN ('ticket','mixed'))

 UNION ALL
 -- One-off services, prepaid plans, article purchases/gifts and future products.
 SELECT 'purchase:'||s.id,coalesce(s.quote_snapshot->>'product_code','other'),
        CASE WHEN coalesce(s.quote_snapshot->>'alerts_renew_order_id','')<>'' THEN 'prepaid_renewal' ELSE 'purchase' END,
        coalesce(s.provider,nullif(s.payment_provider,''),'unknown'),s.created_at,s.updated_at,s.created_at,
        coalesce(s.checkout_expires_at,s.created_at+interval '30 minutes')+interval '5 minutes',
        s.paid,s.closed,false,s.refunded,true,
        CASE WHEN s.fulfillment_issue<>'' THEN s.fulfillment_issue
         WHEN NOT s.paid AND NOT s.closed AND s.reference='' AND s.created_at<=$2::timestamptz-interval '2 minutes' THEN 'checkout_unlinked'
         WHEN NOT s.paid AND NOT s.closed AND coalesce(s.checkout_expires_at,s.created_at+interval '30 minutes')<=$2::timestamptz-interval '5 minutes' THEN 'checkout_overdue'
         ELSE '' END,coalesce(s.settled_at,s.created_at)
 FROM services s
 WHERE NOT EXISTS(SELECT 1 FROM service_stripe_invoices i WHERE i.order_id=s.order_id)
   AND NOT EXISTS(SELECT 1 FROM alerts_stripe_increase_payments i WHERE i.order_id=s.order_id)
   AND NOT EXISTS(SELECT 1 FROM expedition_installments i WHERE s.request_key='expedition:'||i.reservation_id||':'||i.number)

 UNION ALL
 -- Booking deposits/full payments and later installments use accepted dates.
 -- Future and released unpaid obligations do not enter the due-payment cohort.
 SELECT 'expedition:'||e.id||':'||i.number,'antarctica',CASE WHEN i.number=1 THEN 'booking' ELSE 'installment' END,e.provider,
        coalesce(s.created_at,e.created_at),coalesce(s.updated_at,e.confirmed_at,e.created_at),
        CASE WHEN i.number=1 THEN e.created_at ELSE i.due_at END,
        CASE WHEN i.number=1 THEN e.hold_expires_at+interval '5 minutes' ELSE i.due_at END,
        coalesce(s.paid,false) OR i.paid_order_id IS NOT NULL,
        e.state IN ('cancelled','expired','abandoned') OR coalesce(s.closed,false),false,coalesce(s.refunded,false),true,
        CASE WHEN coalesce(s.fulfillment_issue,'')<>'' THEN s.fulfillment_issue
         WHEN e.state='review' AND i.number=1 THEN 'booking_review'
         WHEN e.state NOT IN ('cancelled','expired','abandoned') AND NOT coalesce(s.paid,false) AND i.paid_order_id IS NULL THEN
          CASE WHEN s.id IS NOT NULL AND NOT s.closed AND s.reference='' AND s.created_at<=$2::timestamptz-interval '2 minutes' THEN 'checkout_unlinked'
           WHEN i.number>1 AND e.state='confirmed' AND i.due_at<=$2 THEN 'installment_overdue'
           WHEN i.number=1 AND e.hold_expires_at<=$2::timestamptz-interval '5 minutes' THEN 'checkout_overdue' ELSE '' END
         ELSE '' END,
        CASE WHEN coalesce(s.fulfillment_issue,'')<>'' THEN coalesce(s.settled_at,s.created_at)
          WHEN i.number>1 THEN i.due_at ELSE e.hold_expires_at END
 FROM expedition_reservations e JOIN expedition_installments i ON i.reservation_id=e.id
 LEFT JOIN services s ON s.request_key='expedition:'||e.id||':'||i.number
 WHERE i.number=1 OR e.state IN ('confirmed','review') OR i.paid_order_id IS NOT NULL OR coalesce(s.paid,false)

 UNION ALL
 -- Binding a Stripe subscription is not payment. Its first recorded paid invoice
 -- supplies settlement; a completed browser redirect does not.
 SELECT 'subscription:'||c.id,c.product_code,'subscription_start','stripe',c.created_at,
        greatest(c.created_at,coalesce(s.updated_at,c.created_at)),c.created_at,c.created_at+interval '125 minutes',
        f.invoice_id IS NOT NULL,c.closed_at IS NOT NULL AND f.invoice_id IS NULL,false,coalesce(s.refunded,false),true,
        CASE WHEN coalesce(s.fulfillment_issue,'')<>'' THEN s.fulfillment_issue
         WHEN f.invoice_id IS NULL AND c.closed_at IS NULL AND c.stripe_session_id IS NULL AND c.created_at<=$2::timestamptz-interval '2 minutes' THEN 'checkout_unlinked'
         WHEN f.invoice_id IS NULL AND c.closed_at IS NULL AND c.created_at<=$2::timestamptz-interval '125 minutes' THEN 'checkout_overdue'
         ELSE '' END,coalesce(s.settled_at,c.created_at)
 FROM service_stripe_checkouts c LEFT JOIN first_invoice f ON f.checkout_id=c.id
 LEFT JOIN services s ON s.order_id=f.order_id

 UNION ALL
 SELECT 'invoice:'||md5(i.invoice_id),c.product_code,'renewal','stripe',i.created_at,coalesce(s.updated_at,i.created_at),
        i.starts_at,i.starts_at,true,false,false,coalesce(s.refunded,false),false,
        coalesce(s.fulfillment_issue,''),coalesce(s.settled_at,i.created_at)
 FROM service_stripe_invoices i JOIN service_stripe_checkouts c ON c.id=i.checkout_id
 JOIN first_invoice f ON f.checkout_id=i.checkout_id LEFT JOIN services s ON s.order_id=i.order_id
 WHERE i.invoice_id<>f.invoice_id

 UNION ALL
 -- These failures have invoice evidence; later payment wins over stale failures.
 SELECT 'renewal:'||md5(r.invoice_id),c.product_code,'renewal','stripe',r.due_at,r.observed_at,r.due_at,r.due_at,
        false,r.state IN ('cancelled','paused','expired','refunded','disputed'),r.state='failed',false,false,
        CASE WHEN r.state='failed' THEN 'verified_renewal_failure' ELSE '' END,r.due_at
 FROM alerts_stripe_renewals r JOIN service_stripe_checkouts c ON c.id=r.checkout_id
 WHERE NOT EXISTS(SELECT 1 FROM service_stripe_invoices i WHERE i.invoice_id=r.invoice_id)

 UNION ALL
 -- Upgrade orders are projections of these payment attempts, not new checkouts.
 SELECT 'upgrade:'||u.quote_id,c.product_code,'upgrade','stripe',u.created_at,u.updated_at,u.created_at,
        q.expires_at+interval '5 minutes',p.invoice_id IS NOT NULL,u.state='expired',false,coalesce(s.refunded,false),true,
        CASE WHEN coalesce(s.fulfillment_issue,'')<>'' THEN s.fulfillment_issue
         WHEN u.state='review' THEN 'upgrade_review'
         WHEN u.state='pending' AND q.expires_at<=$2::timestamptz-interval '5 minutes' THEN 'upgrade_pending'
         ELSE '' END,coalesce(s.settled_at,u.created_at)
 FROM alerts_stripe_increases u JOIN alerts_stripe_increase_quotes q ON q.id=u.quote_id
 JOIN service_stripe_checkouts c ON c.id=u.checkout_id
 LEFT JOIN alerts_stripe_increase_payments p ON p.quote_id=u.quote_id LEFT JOIN services s ON s.order_id=p.order_id

 UNION ALL
 -- Current subscription observations are review signals, not extra payments.
 -- They do not establish invoice failure or a renewal success denominator.
 SELECT 'subscription-health:'||c.id,c.product_code,'subscription_health','stripe',c.created_at,
        coalesce(v.observed_at,c.created_at),$1::timestamptz-interval '1 second',c.created_at,
        false,false,false,false,false,
        CASE WHEN v.checkout_id IS NULL AND c.created_at<=$2::timestamptz-interval '15 minutes' THEN 'subscription_observation_missing'
         WHEN v.snapshot->>'state' IN ('initial_unpaid','renewal_unpaid')
          AND NOT EXISTS(SELECT 1 FROM service_stripe_invoices i WHERE i.invoice_id=v.snapshot->>'latestInvoice')
          AND NOT EXISTS(SELECT 1 FROM alerts_stripe_renewals r WHERE r.invoice_id=v.snapshot->>'latestInvoice') THEN 'renewal_unpaid_observation'
         WHEN v.snapshot->>'state' NOT IN ('cancelled','expired') AND v.observed_at<=$2::timestamptz-interval '15 minutes' THEN 'subscription_observation_stale'
         ELSE '' END,coalesce(v.observed_at,c.created_at)
 FROM service_stripe_checkouts c JOIN service_stripe_subscriptions b ON b.checkout_id=c.id
 LEFT JOIN service_stripe_subscription_state v ON v.checkout_id=c.id

 UNION ALL
 -- Historic paid ticket receipts without a modern reservation or shop order.
 -- Group attendees sharing a checkout, and do not invent missing attempts.
 SELECT 'legacy-ticket:'||min(r.id::text),'tickets','recorded_receipt',lower(coalesce(nullif(r.platform,''),'unknown')),
        min(coalesce(r.registered_at,r.created_at)),max(r.updated_at),min(coalesce(r.registered_at,r.created_at)),min(r.created_at),
        true,false,false,false,false,'',min(r.created_at)
 FROM registrations r
 WHERE r.amount_paid>0
   AND NOT EXISTS(SELECT 1 FROM ticket_reservations t WHERE t.provider_id<>'' AND t.provider_id=r.checkout_id AND t.provider=lower(r.platform))
   AND NOT EXISTS(SELECT 1 FROM shop_orders o WHERE o.payment_provider_id<>'' AND o.payment_provider_id=r.checkout_id AND o.payment_provider=lower(r.platform))
 GROUP BY lower(coalesce(nullif(r.platform,''),'unknown')),coalesce(nullif(r.checkout_id,''),r.id::text)

 UNION ALL
 -- Refunds are a separate flow. They never erase the original paid evidence.
 SELECT 'refund:'||r.id,coalesce(s.quote_snapshot->>'product_code',CASE o.checkout_kind WHEN 'mixed' THEN 'mixed' WHEN 'ticket' THEN 'tickets' WHEN 'merch' THEN 'shop' ELSE 'other' END),
        'refund',coalesce(nullif(r.provider,''),'unknown'),r.created_at,coalesce(r.completed_at,r.created_at),r.created_at,r.created_at,
        r.status='succeeded',r.status='cancelled',r.status='failed',false,false,
        CASE WHEN r.status='failed' THEN 'refund_failed' WHEN r.status='pending' AND r.created_at<=$2::timestamptz-interval '7 days' THEN 'refund_pending' ELSE '' END,r.created_at
 FROM refunds r JOIN shop_orders o ON o.id=r.order_id LEFT JOIN services s ON s.order_id=o.id
 WHERE NOT EXISTS(SELECT 1 FROM service_payment_refunds f WHERE f.provider=r.provider AND f.refund_reference=r.provider_refund_id)

 UNION ALL
 SELECT 'service-refund:'||md5(f.provider||':'||f.refund_reference),coalesce(s.quote_snapshot->>'product_code','other'),
        'refund',f.provider,f.recorded_at,f.recorded_at,f.refunded_at,f.refunded_at,true,false,false,false,false,'',f.refunded_at
 FROM service_payment_refunds f JOIN services s ON s.attempt_id=f.attempt_id
), normalized AS (
 SELECT id,CASE
  WHEN product_code IN ('tickets','mixed','shop','antarctica') THEN product_code
  WHEN product_code LIKE 'expedition.antarctica%' THEN 'antarctica'
  WHEN product_code LIKE 'alerts.%' THEN 'alerts'
  WHEN product_code LIKE 'insider.%' THEN 'insider'
  WHEN product_code LIKE 'seasonpass.%' THEN 'season_pass'
  ELSE 'other' END product,
  kind,CASE WHEN provider IN ('stripe','opennode','cash','manual','free') THEN provider ELSE 'other' END provider,
  created_at,observed_at,cohort_at,eligible_at,paid,NOT paid AND NOT closed AND NOT failed pending,
  closed AND NOT paid closed,failed AND NOT paid failed,refunded,rate_known,reason,since
 FROM records
)
SELECT * FROM normalized WHERE created_at<=$2 AND ($3='all' OR product=$3)
 AND ((cohort_at>=$1 AND cohort_at<=$2) OR reason<>'')
