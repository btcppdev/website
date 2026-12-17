# Ticket affiliate settlement

Apply migration 198 before starting the new web binary. Check first for any
provider reference attached to multiple reservations. Resolve conflicting
references against payment records before creating the unique index.

```sql
SELECT provider, left(md5(provider_id), 8) AS payment, count(*)
FROM ticket_reservations WHERE provider_id <> ''
GROUP BY provider,provider_id HAVING count(*)>1;
```

## What commits together

Single-tier discounts and mixed carts store the eligible original and discounted
subtotals per code in `ticket_discount_quotes`. For affiliates the reservation
also saves the beneficiary, a CoinGecko price, quote time and sat amounts. The
price uses the application's existing ten-minute cache. A rate outage leaves no
unpriced affiliate reservation. Ordinary codes need no exchange rate.

The buyer's actual savings come out of 20% of the original eligible subtotal.
The calculation uses the current storefront prices, including any existing
whole-unit discount rounding. The calculation excludes tax, card processing,
add-ons and ineligible tickets. The pool and buyer share round to the nearest
sat. The affiliate gets the difference, floored at zero. A 20% buyer discount
still creates a usage record and counts the tickets.

Stripe and OpenNode call the same transaction for the reservation, registration
rows, discount counts, and affiliate usage. A retry after the commit sees the
fulfilled reservation. A failed transaction returns an error so the payment
provider can retry. A code rename, change of owner or deletion after reservation
leaves the quoted terms in place. A deleted code has no current counter to update.
Mail and merch work run after the ticket transaction and have separate failure
modes. A mail failure does not reverse the ticket settlement.

Existing issued tickets stay unchanged during migration. For a previously open
checkout without a quote the code uses the reservation or payment metadata, the
discount identified by UUID, and a separately marked callback-time price.
Missing pricing data causes an error. Look up the payment and reconcile it
manually if retries cannot resolve it. Never replay an old payment to generate
a historical commission. This change does not automate refunds or payouts.

## Read-only audit

Run `psql -X -v ON_ERROR_STOP=1 -f ops/affiliate-reconciliation.sql` with a
read-only connection to the target database. The script works before and after
migration 198. The first result after migration compares settled affiliate
quotes directly to usages. The legacy report compares ticket quantities by code,
event and time. It excludes superseded transfers and revoked tickets. Ambiguous
matches require provider review.

The May import used different identifiers and timestamps. A historical payment
can also lose its discount link when a code is deleted. The database-only
report cannot detect all such sales. Compare provider metadata and quantities
with the registrations, using the reservation lines for newer carts. Recheck
payment status, refunds, recipient, existing credits and counter totals before
any adjustment. Keep a record of the conversion basis when the original
CoinGecko price is unavailable.

In the December 2026 repair, missing OpenNode credits used the paid charge
ratio and the actual ticket savings. Corrected legacy rows can be traced to
their registrations by comparing the usage UUID with the expression below.
The duplicate Stripe entry retained its UUID with zero amounts and ticket
count. The audit event preserves its original figures.

```sql
SELECT md5('btcpp:affiliate-repair:v1:opennode:' || r.checkout_id || ':' ||
           r.discount_id::text)::uuid AS correction_id
FROM registrations r WHERE r.platform='opennode' AND r.discount_id IS NOT NULL;
```
