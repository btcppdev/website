# Insider checkout presentation

Insider's focused checkout stays on Insider until the reader selects card or
Lightning. Card uses the existing Stripe Checkout adapter. For standalone articles
and fixed-term memberships paid through OpenNode, successful POST checkout responses
include `inline_checkout: true`. The hosted URL remains available for older clients
and JavaScript-free fallback.

`GET /api/internal/insider/checkouts/{request}?person_id=<uuid>` requires the same
Insider service bearer token as checkout creation. It looks up the request key and
person together before contacting the provider. The response contains product,
resource, order, amount and status; only a pending, unexpired, authenticated
OpenNode invoice includes `payment_request`, `amount_sats`, `expires_at`, and a
base64 PNG in `qr_png`. It never returns customer email or provider credentials.

New Insider OpenNode charges request a twenty-minute lifetime (`ttl: 20`). The
provider's returned invoice expiry controls display and payment availability;
this does not extend invoices that already exist or change other service products.

The view uses existing shared service orders and attempts. Authenticated OpenNode
lookup verifies the invoice's attempt and immutable USD quote. A paid charge goes
through normal reconciliation and the durable Insider fulfillment outbox; retries
remain idempotent. Insider separately waits for its local access grant before
returning the reader to the original article. This is not an access-authority API.

There is no schema change or new environment secret for this view. Deploy it before
the matching Insider UI; capability negotiation keeps older deployments using the
hosted checkout. Recurring configuration, sales restrictions, and tax policies are
unchanged. Rehearse real sandbox card/Lightning payments and callbacks before live
rollout; tests use mock providers and a migrated disposable PostgreSQL database.

Run the new database integration test with `INSIDER_CHECKOUT_TEST_DATABASE_URL` set
to the disposable database, then `go test -race ./internal/handlers -run
'^TestInsiderCheckoutViewPostgres$' -count=1`. It checks service authentication,
buyer isolation before provider access, PNG rendering, expiry, single settlement,
and one durable fulfillment delivery across repeated polls. Fixtures use fictional
people and purchases; the shared immutable payment records remain in that disposable
database for inspection.

## Memberships originating on articles

Insider may attach `contribution_publication_id` to monthly or annual membership
checkout requests. Fixed-term payments retain it in the immutable fulfillment
snapshot. Recurring Stripe checkouts freeze it in `CheckoutIntent`; changing it
on a retry conflicts. Only a verified `subscription_create` invoice receives that
snapshot, regardless of webhook arrival order. Renewal invoices carry no article
credit. The browser and Stripe metadata cannot choose the funding destination.

The normal settlement outbox delivers this attribution with the payment and tax
facts. Insider credits the membership subtotal and grants access together, then
returns the reader to their original article. Refund delivery preserves the
article and reviewed retain/revoke decision. This companion change requires
Insider's membership funding receiver and migration 029; there is no additional
btcpp.dev migration or secret for membership attribution.
