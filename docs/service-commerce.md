# Shared service commerce

## Shared Stripe customers

Migration 209 adds a Stripe customer profile for each bitcoin++ account and
Stripe mode. Alerts subscriptions, Insider memberships and Insider one-time
card checkouts use it. It does not enable any disabled product, change the
card used by a subscription, or authorize a new charge.

Run [the read-only audit](../ops/stripe-customer-audit.sql) before rollout.
It counts subscription bindings in the application database, including closed
checkouts. It cannot find Stripe customers created outside this ledger.
The unbound checkout count spans both modes. Resolve ownership conflicts
before choosing a preferred customer. Never link customers by email.

Apply the migration before the new checkout code. The Stripe key needs
permission to create customers. No bulk import is required. On the first new
checkout the server reuses an unambiguous historical customer or creates one
with the account's verified email. Old checkout requests keep their original
parameters. The checkout records the expected customer before the Stripe
request and checks that customer again on return and during reconciliation.
Subscription checkout keeps billing address collection enabled and uses
[Stripe's address update option](https://docs.stripe.com/tax/checkout/page)
for automatic tax.

Customer creation uses a 30-second lease and a durable request ID shared
across services. A failed request can be retried with the same parameters.
After 23 hours, an unresolved request requires review because
[Stripe can prune idempotency keys after 24 hours](https://docs.stripe.com/api/idempotent_requests).
For a pending profile, compare its request ID with Stripe's
`customer_request` metadata and verify the account ID and mode before
reconciling. For conflicting historical owners, check the original subscription
and checkout records. Preserve the existing subscription bindings and card
assignments. Account deletion removes the reusable profile while retaining
the checkout evidence needed for cancellation.

In Stripe test mode, start one Alerts checkout and one Insider checkout for
the same verified account. Check that both sessions have the same customer,
that the billing address produces the expected tax, and that replaying a
checkout returns the same session. Repeat with an account that already has
a subscription and verify its renewal payment method is unchanged.

## Optional card saving at checkout

New Alerts subscriptions, Insider Edition memberships and Insider one-time
card purchases use [Stripe Checkout's save checkbox](https://docs.stripe.com/payments/checkout/save-during-payment?ui=full-page).
Stripe keeps the card details and records the buyer's choice. Checkout can
offer cards saved on the shared customer with `allow_redisplay=always` in
either service. The buyer confirms each new purchase.

Leaving the box unchecked on a new subscription still allows renewals.
Cards retained only for renewals stay out of the list for new purchases.
Existing cards keep their permissions. Subscription card updates and retries
of older email-only checkouts do not offer the checkbox.

To check both choices in Stripe test mode, use two fresh bitcoin++ accounts
and enter a new test card for each. Avoid using a wallet or Link.

1. Complete an Alerts subscription with the box checked. Start an Insider
   membership on the same account. Verify the saved card is offered and no
   purchase completes until the buyer confirms.
2. With the second account, complete an Insider membership with the box
   unchecked. Verify the subscription has a renewal payment method and
   the card is absent when starting an Alerts checkout.

## Managing cards and recovering payments

The private [Payment methods](https://btcpp.dev/dashboard/payment-methods)
page is available from the profile, account settings and Purchases & billing.
Insider and Alerts can link to it with `?from=insider`, `?from=beta` or
`?from=alerts` for a fixed link back. The signed-in bitcoin++ account owns
every action. The origin only chooses the return link.

Opening the page reads Stripe's current cards and subscriptions. It can
read an unambiguous historical customer before the first shared checkout.
Conflicting owners or customer IDs require review. No card details are
stored locally and no new migration is needed beyond 209.

- **Add a card** requires explicit consent. Stripe Checkout runs in setup
  mode and records the consent version and account on the SetupIntent.
  The return opens the profile again to show Stripe's current state.
  Adding a card leaves the invoice default and renewal assignments intact.
- **Change renewal card** updates only the selected subscription's
  `default_payment_method`. The current card reflects Stripe's
  [subscription override and invoice fallback](https://docs.stripe.com/api/subscriptions/object).
  Only unexpired cards saved for reuse are offered as replacements. To
  change a card used by two subscriptions, select the replacement separately
  for each. Scheduled subscription changes can temporarily block this action.
- **Remove** requires confirmation because [Stripe detachment is permanent](https://docs.stripe.com/api/payment_methods/detach).
  The server checks current Stripe subscriptions, including any still missing
  from the local ledger. Active assignments, pending subscription changes
  and open or draft invoices prevent removal.
- **Review payment** opens Stripe's [hosted invoice page](https://docs.stripe.com/invoicing/hosted-invoice-page)
  for a verified, outstanding initial or renewal invoice. Buyers can pay or
  complete bank verification there. The shared webhook and reconciliation
  workers verify settlement and update access. Partially paid invoices,
  prorations and mismatched billing evidence require separate review.

Deploy the shared page before the Insider shortcut. Use the same Stripe
account and mode as checkout. The server needs access to customer and
payment method reads, customer and setup session creation, payment method
detachment, invoice and subscription reads, and subscription updates.
In test mode, try replacing one of two renewal assignments on the same
card. Confirm that the other keeps its original card and blocks removal.
Check a failed renewal with bank verification and confirm that a canceled
or abandoned payment leaves the invoice outstanding.

## Service pricing

Alerts card subscriptions renew annually at $24 per additional repository, tax
inclusive, with three free repositories. Increases are prorated and decreases
apply at annual renewal. Deploy this pricing change together with the Alerts UI
before enabling checkout; existing local monthly test subscriptions are not
converted. Insider pricing and Bitcoin prepaid term lengths are unchanged.

Migration note: the incremental, unpublished Alerts migrations described in the
implementation history below are consolidated into `128_alerts_service_billing.sql`.
Deploy this migration after the existing bitcoin++ master migrations. Development
databases containing the earlier migration sequence must be recreated separately;
do not rewrite their recorded migration checksums.

Migration 102 extends existing `shop_orders` and `shop_order_items` for
`service` and `digital` purchases. It follows Alerts newsletter migration 101
and does not conflict with Insider migrations 096–100.

## Product boundary and convergence status

This branch is based directly on the committed Alerts commerce implementation;
it does not replay Insider's earlier copies of migrations 102–105. Alerts'
migrations 106–108 and its OpenNode reconciliation, tax, account-revision, and
payment-time behavior remain the shared implementation. A blank database has
been migrated through the combined sequence and the focused Alerts and Insider
PostgreSQL commerce tests run together.

Shared commerce owns provider credentials, immutable quotes, orders, attempts,
settlement/refund evidence, tax facts, reconciliation, and canonical financial
receipt facts. Product adapters may choose server-side prices and validate their
own resource identifiers. The generic quote stores an opaque fulfillment
payload, and the generic external-fulfillment path dispatches verified settlement
without interpreting that payload or creating a second product ledger.

Insider remains authoritative for memberships, article access, policy grants,
open-access campaigns, subscriber consent, streams, cadence, and its customer
interface. Bitcoin++ stores only the versioned `none`/`free`/`paid` dashboard
projection and the delivery-provider records necessary to transport mail. The
renamed migration `096_insider_subscriber_projection` makes that limited role
explicit.

The old Insider-only refund draft is intentionally excluded. Recurring Stripe
invoice/subscription state, refunds, and provider-object mappings must be added
once here as generic commerce primitives and then dispatched to each product.
The account-merge manifest includes newsletter consent, service purchases, and
service entitlements. Their `person_id` fields are current account links that may
move through that audited merge workflow; immutable quote, order, product,
amount, period, settlement, and revocation evidence remains protected.

Service lines carry a server-selected product code and an explicit start/end
period. Digital lines carry a product code and exact resource identifier, with
no subscription period. Both exclude merchandise variants and conference
fulfillment. Service/digital line tax is included in the line total. Existing
physical item defaults remain valid.

This is a commerce foundation, not a working service checkout. `CreateShopOrder`
explicitly rejects service/digital orders and items, including mixed carts,
so callers must use the dedicated service purchase transaction. No new payment
endpoint or entitlement grant is exposed by this change.

Next work:

1. Connect product pricing to account subscription state, tax allocation and expiring quotes.
2. Connect authenticated provider adapters to payment attempts and settlement records.
3. Subscription/prepaid state, product API integration and reconciliation workers.
4. Receipts, refunds and migration of Insider membership fulfillment.
5. Alerts quantity changes and tax-inclusive proration.

Order item periods describe the purchased interval; they are not themselves an
access grant. Access must depend on verified settlement and product fulfillment.
Migration 103 adds immutable `service_purchase_requests` quote snapshots linked
to the account and order. `CreateServicePurchase` writes the pending order, item,
and snapshot atomically. Its trusted server quote is not a public request DTO:
product adapters must resolve prices and taxes before calling it. It validates
product/period shape, amounts, provider, expiration and verified account email.
Account-scoped keys serialize concurrent requests; an exact retry returns the
original order, and a changed quote conflicts. No provider calls or access grants
occur in this transaction.

Migration 104 adds durable payment attempts and immutable settlement events.
`BeginServicePayment` checks account ownership and creates one attempt per
purchase before a provider call; that UUID is the provider idempotency key.
Subsequent calls retrieve the same attempt. `CanCreateCharge=false` means lookup
or reconciliation only, including an expired quote, canceled order, or existing
provider reference. Adapters must respect that flag and provider idempotency;
an ambiguous timeout must not create a new charge. Retry with a different order
is not a substitute for resolving the old payment attempt.

`BindServicePayment` stores an authenticated provider charge reference once,
with a unique provider/reference pair. `RecordServicePayment` accepts trusted
adapter output after successful provider verification, checks immutable quoted
amount/currency/provider and the bound reference, then atomically records the
event and settlement. It marks an unchanged pending order paid. Duplicate events
cannot overwrite a refund; reused event IDs with different content conflict.
Canceled or edited orders retain settlement evidence for reconciliation
without being marked paid. Product access is never granted here.

Settlement also requires exactly one order item matching the immutable quote's
product, resource, quantity, price, tax, name, fulfillment method and access period.
Existing item rows are locked during validation. Missing or altered lines appear
as `order_item_mismatch` in reconciliation; the paid financial event remains
recorded. Access fulfillment revalidates the immutable snapshot because legacy
order items remain editable after settlement.

Migration 105 adds durable service access grants. `FulfillServicePurchase` locks
the order and items, requires verified settlement and an unchanged paid purchase,
then creates one grant per purchase and marks its item fulfilled atomically.
Unpaid, canceled, refunded, expired, altered or partially processed purchases need
review. Retrying fulfillment returns the original grant without reactivating it.
Grant fields cannot be rewritten; revocation requires a recorded actor and reason.

`ActiveServiceEntitlements` returns only the requesting account's grants within
their purchased periods, with an exclusive end boundary. Revoked grants and orders
in refund states provide no access. Partial refunds currently withhold access
pending product-specific quantity reconciliation; that lifecycle must be finished
before partial refunds are exposed. Account removal clears the grant's account
reference but preserves financial evidence.

No worker invokes fulfillment yet and neither
Alerts' allowance cache nor Insider's OAuth membership/article claims consume the
new grants. Subscription renewals, quantity changes and provider switching still
need the product-level state machine. Tests cover concurrent fulfillment, period
boundaries, account isolation, refunded purchases and replay after revocation.

## Account access API

`GET /api/v1/me/entitlements` requires `entitlements:self:read` on an OAuth access
token or personal access token. The explicit consent label covers purchased service
and article access. Identity/profile/newsletter scopes alone do not grant access.
The response uses the standard API envelope:

```json
{"data":{"accountId":"account-uuid","asOf":"2026-09-14T12:00:00Z","entitlements":[]},"meta":{"request_id":"..."}}
```

Each grant includes `id`, `productCode`, `resourceId`, `quantity`, `startsAt` and
`endsAt`. Article grants have null time boundaries and an exact publication ID.
Only active grants are returned; an empty array means no current purchased access.
This is not a subscription history, upcoming-renewal schedule or total repository
allowance: Alerts must add its free allowance and apply product billing state.

`accountId` is the stable token-owner ID; consumers must match it to the local
signed-in account before accepting access. The account and evaluation time come
from authentication and the server clock;
query parameters cannot override either. Responses are private/no-store. Consumers
must respect end times and refresh for refunds/revocations; they must not treat a
successful old response as indefinite access. OAuth clients need the new scope
registered and consented before calling this route. Product integration and live
OAuth verification remain to implement.

There are no public service payment handlers or live provider calls yet. Failed
attempt transitions, safe replacement after confirmed provider cancellation,
reconciliation actions, access fulfillment, BTC/satoshi settlement amounts and
receipt generation remain to implement. The event ledger currently records
verified USD settlement amounts, not a complete Bitcoin payment receipt.

`ReviewServicePayments` supplies a read-only, cursor-paginated operator/worker
report (100 rows per page). It identifies payments received after cancellation,
settled orders with changed financial totals, settlement not applied to an order,
paid purchases whose account was removed, paid orders awaiting item fulfillment,
and attempts unresolved after 15 minutes. References and amounts are included;
buyer emails/names and raw provider payloads are not. A report entry authorizes no
money movement or access grant. Global admins can view the report at
`/admin/service-payments`, linked from the Orders page. The route uses the existing
global-admin authorization, private/no-store responses, validated UUID cursors,
and escaped HTML rendering. No mutation actions are offered. There is no provider
lookup/reconciliation worker consuming it yet. Authentication redirect and template
escaping tests pass; browser layout and a real authenticated admin session still
need verification before deployment.

Fully refunded orders do not re-enter paid-order fulfillment checks. Unsettled
attempts still need investigation even if the local order was canceled: local
cancellation does not prove that a provider charge was canceled. Scan all pages
and then start a fresh scan to find rows whose state changed behind the cursor.

Snapshots cannot be edited or deleted through ordinary SQL; account deletion
clears the account reference and retains purchase evidence. Existing order/item
columns remain mutable for legacy commerce: future settlement and receipt code
must use and verify the immutable snapshot rather than trust those mutable values.
Retention and anonymization of financial history still need final policy review.

## Alerts pricing

`internal/servicebilling` now calculates gross USD prices for annual Stripe
slots ($24 per year, tax inclusive) and 12/24/120-month OpenNode terms
($24/$48/$240 per paid slot).
Its slot input excludes the three free repositories. Amounts are checked against
the existing order schema's integer range before multiplication.

Calendar periods use UTC and clamp an anniversary to the last day of its target
month. Renewal scheduling must retain the original anchor: do not repeatedly add
months to a previously clamped February date.

An increase uses the fraction of elapsed time remaining in the original paid
period, with the original expiry unchanged. The implementation rounds half up
to a cent per slot before multiplying by added slots. Integer arithmetic avoids
floating-point drift and ten-year intermediate overflow. This rounding convention
is an implementation choice to expose in checkout terms before paid launch.
Zero-cent results stay zero; the current purchase transaction only accepts positive
orders, so zero-value adjustments and provider minimum charges need an explicit
lifecycle path before enabling increases. Decreases still require scheduling at
renewal in the subscription layer.

These calculations are not wired to a public checkout yet. Server-side tax
allocation, subscription revision checks, quote expiry, and provider reconciliation
remain necessary. Stripe integration must reconcile its charged proration with
the confirmed quote rather than assume its default calculation is identical.

Pricing tests cover all supported terms, leap years, month ends, half-cent
rounding, invalid periods and quantities, unchanged expiry and zero-price edges:

```sh
go test -race ./internal/servicebilling
```

Validation: migration 102 applied transactionally to the disposable PostgreSQL
database containing the combined Alerts/Insider migrations. Migration 103 and
purchase tests were also verified there, including eight concurrent retries,
changed quotes, account isolation, immutable evidence and injected rollback.
Alerts Bitcoin checkout now starts at `/services/alerts/prepay?account=...&slots=...&months=...`.
GET preserves the account and 12/24/120-month choice through login, verifies account
ownership and shows the billing-address form. Its CSRF-protected POST derives
tax-inclusive pricing from central billing state and stores a quote for the existing
review/confirm/order/OpenNode flow. Browser prices, tax amounts and query-string
overrides are ignored. Preparing a quote does not start payment or grant access.
Both OpenNode and Stripe tax credentials are required. Real-session PostgreSQL
tests with a local Stripe tax fixture verify ownership, CSRF, inclusive SaaS tax,
the stored term, and absence of orders at quote preparation. The same HTTP test
now continues through quote review, repeated order confirmation, repeated hosted
checkout handoff, signed callback, authenticated unpaid/paid lookup, tax transaction
recording, account-access projection and the paid receipt. Forged callback payment
fields cannot grant access; retries create one charge, payment event and grant,
with exactly the purchased quantity and term. This uses local provider fixtures,
not real OpenNode settlement. The prepaid entry template and production styles
were visually checked using fixture data at 390px and 1280px. The review fixed
inline address labels/inputs by applying the shared form styles and responsive
columns. Live settlement and a browser pass with real account sessions remain
outstanding.

Run the tests with a disposable migrated test database:

```sh
BTCPP_POSTGRES_SMOKE=1 DATABASE_URL=... go test -race ./external/getters -run 'TestService(Payments|Purchase|OrderShape)Postgres' -count=1
```

## Combined Alerts/Insider checkpoint

The current linear integration branch incorporates the additive Insider convergence
work from `a1669b33` over the current Alerts implementation. Projection/campaign
tables are included in the single unpublished migration 128. Existing development
databases need a fresh combined schema; no applied migration history is rewritten.
Shared purchase validation accepts Insider monthly/annual, article and open-access
products. Insider acknowledges fulfillment without a central content-access grant;
central grants remain Alerts-only. External fulfillment rejects Alerts purchases.
The Alerts receipt worker retires Insider jobs without sending, leaving Insider's
receipt presentation/delivery path responsible for them.

Fresh combined migration application and the complete PostgreSQL getter/handler
suites pass. This is not a complete shared subscription implementation: the Stripe
lifecycle is still Alerts-specific, Insider fixed-term checkout does not establish
a recurring agreement, and durable product dispatch/recovery still needs work.
Insider's proposal to relax immutable purchase/account bindings was not imported;
account merges require a coordinated design covering all provider/quote bindings.

Migration atomicity follow-up: removed transaction wrappers inherited from the
three Insider migration sources. The consolidated file uses only the runner's
transaction. A scratch-database exercise appended a deliberate exception after
all statements and verified that service tables, Insider projection tables and
the migration record were absent after rollback. Applying the unmodified file
then succeeded; repeat startup applied zero migrations. The unit suite rejects
standalone transaction-control statements in migration 128. Earlier local test
databases retain their original checksums; no deployed database was modified.

## Durable external fulfillment

### Insider gift reads

The one-time product `insider.article.gifts` purchases 1–1,000 gift reads for an
article at $2.10 per recipient, plus an optional $2.10 buyer unlock. The adapter
validates `gift_quantity`, `gift_include_buyer`, and `gift_link_id` before freezing
them in the fulfillment snapshot. The aggregate order has one digital line item;
its amount must exactly equal the server-calculated bundle price. Membership and
ordinary article quotes reject gift-specific fields.

Verified Stripe/OpenNode settlement carries those fields to Insider. Refund
delivery preserves the original gift identity and the reviewed `retain`/`revoke`
decision. Eligible gift purchases may also name their article in
`contribution_publication_id`; Insider maintains the funding total, gift
inventory, recipient claims, and branded receipts. Shared commerce creates no
recipient content grants and receives no recipient identities.

Migration `168_insider_gift_reads.sql` adds the product to legal-policy
registration. This adapter does not enable gift sales on beta: Insider's existing
one-time checkout gate stays in effect pending tax-quote integration. Gift quote,
refund, and PostgreSQL order/settlement tests cover the companion contract.

### Delivery queue

Verified Insider settlement now creates `service_fulfillment_jobs` in the same
transaction as the payment evidence. The primary key is the payment attempt, so
provider retries cannot create a second fulfillment job. Initial callbacks try
immediate dispatch; `SERVICE_FULFILLMENT_ENABLED=true` starts the background worker
when the Insider endpoint, token and merchant name are configured. No callback
retry is required to recover a queued job after process restart or receiver outage.

Jobs have one-minute leases and monotonic attempt numbers. The worker rechecks
paid order integrity before sending, freezes its first rendered JSON payload and
uses a stable event ID. Failures back off from one minute to one hour. Accepted
jobs are terminal; late worker responses cannot change a newer attempt. A lost
acknowledgement may repeat the same event, so the receiver must remain idempotent.
Product acknowledgement precedes marking the service item fulfilled; a crash in
between retries the same event. HTTP redirects are refused. Invalid/cancelled
orders move to review rather than granting access.

PostgreSQL tests cover an unavailable receiver, byte-identical retry after merchant
configuration changes, lease exclusion/recovery, late responses, repeated provider
callbacks, cross-product grants and receipt separation. Full getter/handler suites
pass against the fresh combined schema. Monitoring, reviewed operator recovery,
account deletion/redaction and refund/revocation dispatch remain to complete. This
queue currently dispatches verified settlement only, not the complete subscription
lifecycle, and has not been enabled against a live product endpoint.

## Shared server-owned plans

`internal/servicebilling/products.go` now resolves Alerts repository slots and
Insider monthly/annual membership plans. Alerts Stripe checkout and Insider quote
and settlement-date construction use this registry. Membership quantity is one;
Alerts permits paid slot quantities. The registry distinguishes Alerts inclusive
tax from Insider exclusive tax, and separates their subscription families so an
Insider interval change will not be mistaken for a separate Alerts subscription.
The family is currently policy metadata; database subscription uniqueness and
lifecycle coordinators still need to consume it.

Membership boundaries use the shared calendar-clamping rule, including January 31
and annual February 29 starts. Insider monthly OpenNode requests are rejected;
annual prepaid remains supported. Alerts prepaid continues through its existing
12/24/120-month pricing adapter. Insider's tax classification and provider tax
calculation still require integration; the registry alone does not collect tax or
make the existing fixed-term Insider checkout recurring. Tests cover prices,
quantity separation, unsupported plans/providers and calendar boundaries.

## Shared Stripe invoice verification

`internal/servicestripe` now verifies paid full-period invoices against a trusted
product binding and the server plan registry. Alerts' existing invoice, renewal,
and failed-invoice terms checks delegate through an explicit Alerts binding.
Insider monthly and annual plans enforce one membership, exclusive tax, and the
matching recurring interval. The configured product tax code is mandatory; Insider
cannot inherit Alerts' SaaS tax code by default. Exclusive totals equal the fixed
line price plus verified nonnegative tax, with bounded arithmetic; inclusive Alerts
totals remain fixed. Refund/credit/proration and incomplete-line cases remain
ineligible for this full-period path.

Tax amount handling follows Stripe's invoice reference:
https://docs.stripe.com/api/invoices/object?api-version=2025-11-17.clover

Tests cover cross-product metadata, changed plans/quantities/intervals/tax codes,
extra charges, tax overflow, annual/monthly periods and zero tax. Existing Alerts
Stripe tests and targeted PostgreSQL lifecycle/settlement suites pass. This extracts
provider verification only: shared subscription storage, Insider subscription
checkout, invoice-to-order fulfillment and recurring cancellation/renewal wiring
remain required before Insider recurring billing is enabled.

## Shared subscription storage

The consolidated schema now stores checkout intents, subscription bindings and
invoice/order mappings in `service_stripe_checkouts`, `service_stripe_subscriptions`
and `service_stripe_invoices`. Checkout rows have an immutable product code and a
computed product family. Open checkout and request-key uniqueness are scoped to
account plus family, permitting concurrent Alerts and Insider purchases while
keeping monthly/annual Insider membership in one family. Provider session,
subscription and invoice identifiers remain globally unique.

The old `alerts_stripe_*` names for these three relations are filtered updatable
views over the shared tables, with check options; they are compatibility adapters,
not duplicate ledgers. Alerts workers and ownership checks still use those views.
The subscription insert that requires ON CONFLICT uses the canonical table after
loading the account-bound Alerts-only checkout. New shared/Insider coordinators
must bind and validate their expected product rather than use an Alerts view.
Account-merge manifests refer to the canonical checkout table and retain immutable
purchase/binding protections.

Fresh-schema migration and complete PostgreSQL getter/handler suites pass. Added
storage tests cover same-account/same-key coexistence, Insider plan-family
conflicts, immutable product identity, view visibility/mutation isolation and
provider subscription uniqueness. Shared storage is ready for the new coordinator;
Insider recurring checkout/renewal/cancellation remains unwired.

## Shared hosted subscription checkout

`internal/servicestripe.CheckoutParams` and `CheckoutClient.Open` now implement
subscription session creation/retrieval for server-owned product plans. Alerts'
existing adapter delegates to them while preserving its frozen return URLs and
`alerts-checkout:` idempotency keys. Insider plans generate quantity-one monthly
or annual sessions with exclusive tax, a configured classification, product-bound
metadata and return-to-Insider links. Product code, quantity, tax code and return
origin are validated even on saved-session lookup. The caller must authorize the
return origin for its product before freezing it; this is not a browser-controlled
allowlist. Provider responses must match account, checkout, product and live mode.

Tests cover stable retries, monthly/annual pricing and intervals, invalid return
origins, missing tax configuration, unknown products, extra membership quantity
and cross-product session responses. Existing Alerts checkout and targeted
PostgreSQL billing suites pass. Insider's public endpoint still uses fixed-term
payments until durable subscription reservation, binding and invoice fulfillment
are connected; this extraction alone does not enable recurring Insider charges.

Shared checkout reservations now persist Insider monthly/annual intent before
Stripe I/O, serialize against other account purchases, and reuse the frozen
verified email and checkout terms on retry. Monthly and annual membership share
one active reservation; Alerts has its own product family. Both directions of
membership prepaid/recurring overlap are guarded under the same account lock.
Saved session lookup requires the owning account and exact product; completed
sessions require reconciliation rather than a replacement charge. PostgreSQL
coverage exercises concurrent reservations, verified-email requirements,
account/product isolation, prepaid conflicts and provider session reuse.
These are internal primitives only: the public Insider checkout remains on its
existing fixed-term flow until recurring invoice fulfillment and lifecycle
handling are connected.

Subscription ownership binding and authenticated invoice lookup now use the
shared Stripe package. Alerts delegates through its existing adapter; Insider
can persist a product-scoped immutable binding after checking the completed
session, expanded recurring price, tax code, interval, account and quantity.
Repeated binding is idempotent and cannot replace the provider subscription.
Binding alone creates neither an entitlement nor an external fulfillment event.
The public Insider recurring route still awaits invoice-ledger and lifecycle
integration before activation.

Verified Insider recurring invoices now create shared shop orders, immutable
purchase/payment evidence, a product-scoped invoice record and a durable external
fulfillment job in one transaction. Invoice IDs deduplicate callbacks; overlapping
billing periods are rejected. Insider items remain pending until the receiver
acknowledges delivery and never create central Alerts entitlements. The common
Stripe payment writer retains Alerts' existing entitlement behavior.

Recurring purchase snapshots explicitly preserve the verified invoice period;
late settlement does not shift membership dates. Fixed-term purchases retain
settlement-relative access. PostgreSQL tests cover invoice replay, next-period
renewal, overlap rejection, fulfillment eligibility and queue deduplication.
Receiver tests exercise retries and both access-period policies. Public recurring
checkout is still disabled pending webhook/recovery and lifecycle integration.

The signature-verified Stripe callback now routes Insider recurring checkout
completion and paid invoices through product-scoped shared billing. Completion
only binds ownership; paid invoices are fetched again from Stripe before ledger
recording. Invoice-before-completion ordering can recover a saved session binding;
replays produce one invoice/order/fulfillment job. Fixed-term Insider checkout and
Alerts routing remain separate. Tests cover unsigned rejection, event ownership,
out-of-order delivery, duplicate delivery and deleted accounts. Pending external
fulfillment for a deleted account is ineligible and moves to review, preserving
financial evidence without granting access or retrying a NULL account forever.

Scheduled recovery, expiration and subscription lifecycle routing remain to be
connected before public recurring checkout is enabled.

Insider checkout expiration now uses shared authenticated provider verification.
Only expired, unpaid sessions with no subscription, invoice or payment intent
release a reservation; the database also rejects closure of a bound checkout.
Expired callbacks can recover a lost session reference and are idempotent. Shared
checkout recovery reads the saved session, binds a completed subscription and
reconciles its initial invoice without creating a charge. Integration tests cover
forged expiry state, repeated expiration, replacement reservation, bound-checkout
protection and missed completion/payment callbacks. Scheduled polling and renewal
lifecycle recovery still need wiring before public recurring checkout activation.

Subscription-state verification and paid-invoice discovery now live in the shared
Stripe package, with Alerts adapters retaining existing behavior. Verification
keeps failed renewal, voluntary cancellation, disputes, initial nonpayment and
paused collection distinct; observing state alone never grants access. Insider
payment recovery pages through paid invoices for the saved customer/subscription,
fully verifies unrecorded candidates, and preserves existing financial evidence.
Tests cover lifecycle distinctions and paginated renewal recovery with duplicate
replay. Scheduling and persisted Insider lifecycle state still need integration.

`SERVICE_STRIPE_RECONCILIATION_ENABLED=true` starts one shared recovery loop for
Alerts and Insider in the web process (default false). It requires a configured
Stripe test/live key and checks due work every minute. Each product receives an
independent 90-second pass budget and handles at most 20 saved checkouts; provider
attempts have a one-minute deadline and acquire a durable schedule lease before
I/O. A failure in one product does not prevent the other product's pass.

Alerts keeps its proration, scheduled decrease and cancellation recovery. Insider
uses saved checkout and paid-invoice recovery: recent unpaid sessions retry after
15 minutes, sessions with recorded payments hourly, older unconfirmed sessions
daily. Each product queue excludes closed/deleted accounts and missing provider
references. The queues deliberately select separate product families, while the
single startup worker dispatches both. Recovery never creates new checkout
charges. The former `ALERTS_STRIPE_RECONCILIATION_ENABLED` setting is superseded;
use the shared flag for both products.

PostgreSQL tests exercise simultaneous workers, durable leases, provider failures,
delayed retries and product/account exclusions. Dispatch tests verify independent
budgets and that one product's failure does not suppress the other. Insider
lifecycle persistence/management and public recurring checkout activation remain
outstanding.

Subscription observations now use `service_stripe_subscription_state`, with an
updatable Alerts-only compatibility view. Insider refreshes verify the saved
product/account binding and fetch Stripe under the account billing lock before
saving state. Identical observations preserve the revision; changed state advances
it. Failed verification leaves state unchanged. Observations do not rewrite paid
periods or grant grace. The updated single migration 128 was applied to fresh
`commerce_lifecycle_20260918`; prior scratch databases/checksums were unchanged.
Full PostgreSQL getter/handler suites and migration unit tests pass, including
Alerts compatibility, Insider visibility isolation and cancellation observations.
Lifecycle webhook/polling dispatch and management are still to be connected.

Insider lifecycle webhooks (subscription updated/deleted/paused/resumed and
invoice payment failure) now trigger authenticated subscription refresh after
loading the saved product/account binding. A stale webhook is only a lookup hint;
it cannot overwrite current provider state. Scheduled paid-invoice recovery also
refreshes lifecycle state after processing invoice pages, so a state verification
failure does not prevent already verified invoice payments from being recorded.
Integration tests cover stale cancellation events, paused payment failure and
unchanged invoice/fulfillment counts. Full PostgreSQL getter/handler suites pass.
Customer management, lifecycle delivery to Insider and public recurring checkout
activation remain outstanding.

Cancel-at-period-end provider mutation is now shared for Alerts and Insider.
It verifies account/product/price/interval and the reviewed period before changing
Stripe, refuses conflicting schedules or pending updates, and confirms returned
state. Repeated confirmed cancellation makes no second mutation; ambiguous errors
remain errors for the durable coordinator to retry. Alerts keeps its original
idempotency prefix; other service products use `service-cancel:`. Monthly/annual
Insider tests cover stale periods, conflicting changes, ambiguous provider errors
and unconfirmed responses alongside the existing Alerts cancellation suite.
The Insider account-owned cancellation coordinator and management API are not yet
connected; exposing cancellation still requires that durable consent boundary.

Cancellation consent now uses shared `service_stripe_cancellations` and one
product-scoped reservation function; Alerts retains a filtered compatibility
view and its quantity-aware processing adapter. Insider cancellation processing
requires a persisted account-owned request, serializes provider I/O, and preserves
ambiguous failures as pending. Recovery can confirm a provider mutation whose
response was lost without mutating twice. Pending requests wake scheduled recovery
and retry on its fifteen-minute cancellation schedule. Stale reviewed revisions,
conflicting requests and expired mutation windows cannot silently create a fresh
instruction. Confirmed cancellation only stops renewal; it does not refund or
rewrite paid access. Fresh `commerce_cancellation_20260918` migration and full
getter/handler suites pass; tests cover duplicate tabs, stale consent, lost provider
response recovery and Alerts/Insider isolation. The authenticated Insider management
API and cancellation confirmation delivery remain to be connected.

## Account deletion delivery to connected services

`DeletePerson` inserts one durable `account_deletion_deliveries` row for Alerts and
one for Insider in the same transaction as account removal. A failed deletion
leaves no outgoing events. Each row retains the service, removed UUID and delivery state/timing, without a person FK
or email address. It does not use the replacement historical attribution UUID.

Configure `ALERTS_ACCOUNT_EVENTS_ENDPOINT` with Alerts'
`https://alerts.btcpp.dev/api/internal/accounts/deleted` and
`ALERTS_ACCOUNT_EVENTS_TOKEN` with the dedicated 32+ character secret matching
Alerts' `BTCPP_ACCOUNT_EVENTS_TOKEN`. Insider delivery uses independent
`INSIDER_ACCOUNT_EVENTS_ENDPOINT` and `INSIDER_ACCOUNT_EVENTS_TOKEN` settings.
The Insider receiver is implemented at `/api/internal/accounts/deleted`. Its
`INSIDER_ACCOUNT_EVENTS_TOKEN` must match the central token and contain at least
32 characters. It returns 202 while cancellation/local redaction/remote mailer
erasure are pending and 204 only after their acknowledgements. This is stricter
than Alerts, which acknowledges durable remote intent. Verify deployed mailer
erasure support and rehearse the complete flow before configuring the production
endpoint. Each service worker starts when its
settings are configured, independently of the other service and billing fulfillment
flags. Unconfigured delivery stays queued and remains visible in queue metrics.
Leases, attempts and acknowledgments are scoped to the service; successful Alerts
delivery cannot acknowledge, postpone or suppress Insider delivery.
HTTPS is required except on loopback, redirects are refused, and no browser cookie
or OAuth access token is used. It posts schema version 1, person_id and deterministic
event_id `account-deleted:<UUID>`, also sent as the Idempotency-Key.

Only HTTP 204 acknowledges committed erasure. Network failures and other statuses
retry with exponential backoff from one minute to one hour. One-minute leases and
attempt fencing recover after crashes without stale acknowledgments. PostgreSQL
tests cover atomic rollback, identity survival, lease recovery and retry fencing;
transport tests cover stable events, authentication headers, 202 rejection and
redirect refusal. The opt-in connected rehearsal also passes: the real Alerts
executable uses a temporary SQLite database while the central deletion transaction
and worker use local PostgreSQL. It simulates an outage and a lost acknowledgment
after receiver commit, restarts Alerts, then verifies identical replay, removed
account/sessions, persisted deletion marker and durable mail cancellation intent.
The central worker is invoked directly with advanced retry times; this does not
test its five-second scheduler or actual remote-mailer cancellation.

After building Alerts' `cmd/alertsd`, run against a migrated dedicated loopback
database whose name starts with `commerce_account_deletion_`:

```sh
BTCPP_POSTGRES_SMOKE=1 \
ALERTS_TEST_BINARY=/absolute/path/to/alertsd \
DATABASE_URL='postgres://USER@127.0.0.1:PORT/commerce_account_deletion_test?sslmode=disable' \
go test ./internal/handlers -run TestAccountDeletionConnectedAlertsPostgres -count=1 -v
```

The rehearsal requires `sqlite3`, supplies synthetic identities, and does not pass
real credentials to Alerts. Production secrets/deployment remain required.
Deletion also captures every owned recurring checkout in
`account_deletion_cancellations` before clearing its account relationship. The
immutable snapshot records the checkout, removed account UUID and deleting admin;
it includes unbound/in-flight and closed checkouts so reconciliation can determine
their provider state. The deletion transaction takes the shared account billing
lock used by checkout/binding/quantity operations. These records survive account
removal and roll back if deletion fails. Ordinary cancellation policy still means
stopping renewals at period end without refunds.

The shared Stripe reconciliation worker now processes these records as a separate
`deleted-accounts` task under `SERVICE_STRIPE_RECONCILIATION_ENABLED`. It claims a
two-minute lease, checks the account is removed, loads the latest quantity binding
for Alerts or the canonical Insider binding, and verifies account/checkout/product/
subscription identity before calling Stripe. Verified scheduled or terminal
cancellations become confirmed. Transport failures retry with capped backoff;
invalid bindings become review work, never false success.
PostgreSQL tests cover both products, wrong-customer rejection, missing bindings,
retry backoff and a lost successful provider response without duplicate mutation.
For an unbound checkout with a saved Stripe session reference, the worker verifies
the frozen intent against authenticated provider identity. It expires an open
session with a stable idempotency key, accepts an already-expired session only when
it has no subscription, or recovers and durably records a completed session's
verified subscription binding before cancellation. It never creates a replacement
checkout. Tests cover these three paths for all plans, lost expiration responses,
identity/mode mismatch and unconfirmed expiration.

If creation lost its response before saving a session reference, recovery now lists
existing Stripe sessions within the frozen intent's creation window (one minute
before creation through two hours after it). It paginates at 100 sessions per page,
with a 100-page/30-second bound, and requires exactly one fully matching account,
intent, product and mode after completing the scan. It saves that reference before
any expiration/cancellation operation. No match, incomplete pagination or provider
failure stays pending for retry; ambiguous or conflicting matches require review.
An empty result never proves that an in-flight creation cannot finish. Tests cover
pagination, duplicate matches, identity conflicts, partial-scan failure and durable
reference recovery for Alerts and both Insider plans. Reviewed-job operator
controls and real provider verification remain unfinished.
Deletion does not yet
propagate to Insider or redact messages already accepted by the remote mailer.

The shared Stripe client now has the verified cancellation operation for these
durable deletion jobs. It fetches current subscription identity/terms, recognizes
already-ended subscriptions, and schedules cancellation at the current period end
without quantity/proration changes or refunds. Repeated attempts reuse a
deterministic checkout-and-period key. After a prolonged outage the operation
verifies the current period rather than replaying an expired browser confirmation;
after a lost successful response it observes the existing cancellation without a
second mutation. Tests cover Alerts and both Insider plans, terminal subscriptions,
wrong customer identity, lost responses and changed periods. The queue coordinator
uses this operation for bound and recovered subscriptions. Actual provider
rehearsal remains unfinished; an enabled worker does not guarantee all
deletion cancellations finish without review.

## Shared refund ledger foundation

Normal cancellation stops renewal at period end without refunding the current
period. There is no customer refund flow. Refund infrastructure is for exceptional
admin actions, provider reversals and the agreed permanent-closure policy. Partial
refunds must carry an explicit admin access decision; do not infer one from the
amount. Admin commands/UI remain to implement. Alerts allowance lookup and
standalone Insider membership/article delivery now apply those decisions.

`RecordServiceRefund` accepts trusted, provider-verified refund facts for an
already-settled service payment. It locks the original payment/order, records an
immutable refund keyed by provider/refund reference, caps cumulative refunds at
the original gross payment, and updates the order to partial/full refund status
atomically. Identical retries do not count twice; conflicting facts are rejected.
Original quotes, settlement events and payment amounts remain unchanged.

This function does not initiate provider refunds and is not connected to a public
route or webhook yet. Provider event routing and complete product coverage
remain unfinished. Do not enable refund
ingestion before those pieces are connected: order refund state alone does not
update Insider's external access ledger, and Alerts currently withholds refunded
orders pending product-specific reconciliation. No proportional access policy is
inferred from the money amount.

`servicestripe.RefundClient.Verify` now supplies the Stripe verification primitive:
it fetches the refund, charge and saved Checkout session or invoice, requires a
successful USD refund against a fully captured charge, and checks original totals,
payment identity and test/live mode. Invoice attribution requires one fully paid
invoice payment, with no truncated payment list. Split/ambiguous allocations need
manual review. It does not create refunds.
Stripe's refund `created` field is preserved as provider creation time, not
described as a completion timestamp. See the official
[Refund object](https://docs.stripe.com/api/refunds/object) and
[Invoice Payment object](https://docs.stripe.com/api/invoice-payment/object).

`ReconcileServiceStripeRefund` connects verification to the ledger: it loads the
settled Stripe payment's reference and gross total from saved records, fetches
provider evidence and passes verified facts to the transactional recorder. It
accepts only attempt/refund identifiers from its caller, never caller-supplied
amounts or payment references. PostgreSQL tests exercise pending-provider rejection
without order mutation and concurrent verified replay producing one refund row.
The ledger's `refunded_at` currently stores provider refund creation time for
Stripe; `recorded_at` records local acceptance of succeeded status. Neither is
represented as a provider completion timestamp. No webhook or scheduler invokes
the coordinator until product refund delivery is ready.

Refund acceptance also atomically inserts `service_refund_jobs`, with a monotonic
revision per original payment. Insider refund claims wait for original settlement
acknowledgment and all earlier refunds. Leases, frozen payloads and attempt fencing
protect retries. The shared fulfillment worker now delivers standalone Insider
membership and article adjustments through the configured fulfillment endpoint. It copies the
acknowledged original event's financial and merchant facts, adds the refund
reference/amount and explicit access decision, and freezes the payload before
network delivery. It never re-renders receipt facts from current configuration.
Only HTTP 200/204 acknowledge either the original settlement or its adjustment;
202 and outages retry with backoff, holding later refund revisions. Missing
accounts and unsupported campaign adjustments go to review. Article adjustments
preserve the original resource ID, gross amount and tax alongside the separate
refund amount.

Deploy Insider migrations `003_membership_refund_access.sql` and
`004_article_refund_access.sql` with their explicit `access_action` receiver before
enabling delivery. A refund arriving before its
original settlement acknowledgment still requires review: the existing paid-order
fulfillment guard rejects refund states. Resolving that ordering case, campaign
decisions, and Alerts adjustment receipts remain launch requirements.
No public route or provider webhook currently creates these refund jobs.

`RecordServiceRefundAccessDecision` now requires a current global-admin role,
locks that role during authorization, and stores an immutable `retain` or `revoke`
decision with actor and reason. The actor must be derived from authenticated
server identity by the future admin command. Repeated identical decisions succeed;
conflicting changes are rejected. Insider claims remain blocked until a decision
exists, even after settlement acknowledgment. This is not a customer refund path
and does not initiate a provider refund or cancel a subscription. The decision
record now affects Alerts' existing entitlement lookup and standalone Insider
membership/article delivery. Alerts preserves the original allowance and dates only when every
recorded refund has an explicit retain decision and the refund totals match the
order's partial/full refund state. Missing decisions, any revoke decision, or a
separate grant revocation withhold the allowance. Retention never extends expiry
or creates another grant. Access decisions lock the order and participate in the
billing revision, invalidating reviews prepared before the decision.

Existing proration/funding calculations still require paid financial evidence;
retained access is not new payment credit. Review purchases involving refunded
periods before enabling automated refund intake. Tests cover partial and full
refund retention/revocation, unchanged quantities and expiry, and quote-revision
invalidation.

Fresh PostgreSQL tests cover duplicate concurrent refunds, competing refunds that
would exceed the paid total, mismatched/unsettled payments, immutable evidence and
settlement replay after refund. The schema remains in consolidated migration 128.

Operators can inspect this ledger with the read-only `cmd/service-refunds` tool:

```sh
go run ./cmd/service-refunds
go run ./cmd/service-refunds -attempt PAYMENT_ATTEMPT_UUID
go run ./cmd/service-refunds -attempt PAYMENT_ATTEMPT_UUID -after NEXT_CURSOR
```

Use the deployment's database configuration (`DATABASE_URL`, optionally `.env`).
The default lists the oldest 100 unresolved jobs; an attempt filter includes its
accepted jobs for audit. JSON shows original settlement state, refund revision,
earlier-unacknowledged-refund status, immutable amount/currency, admin decision,
and delivery attempts/lease/backoff. An empty decision means delivery is waiting
for an admin decision. An original settlement that is not accepted also blocks
Insider adjustment delivery. `not_queued` is a literal absence of an external
settlement job, including products such as Alerts that use local fulfillment.
No recipient address, payload, or provider credentials are exposed. This command
does not reconcile provider refunds, make decisions, change access, requeue jobs,
or send messages; mutating admin controls remain unfinished.

Refund delivery also exports `btcpp_web_service_refund_jobs{state}` for pending,
accepted and review jobs, plus
`btcpp_web_service_refund_oldest_pending_timestamp_seconds` (zero when empty).
These include jobs waiting for decisions or earlier events, so an unclaimable job
cannot silently disappear from monitoring. Labels contain no payment, account,
provider-reference or recipient identifiers. Rules in `ops/service-refund-alerts.yml`
warn after ten minutes of review backlog or five minutes of a queue whose oldest
pending job exceeds fifteen minutes. They require successful, fresh collection.
PostgreSQL aggregate checks, collector privacy checks and promtool tests cover
firing, recovery, empty queues and stale/failed collection. Deploying the rules to
metrics.btcpp.dev and routing notifications remain operational launch tasks.

## Durable Insider lifecycle events

Verified Insider subscription observations now enqueue `service_lifecycle_jobs`
in the same transaction as the canonical subscription-state update. Each checkout
revision has one immutable event, with a stable event ID, saved account/product
identity and the verified subscription state. Repeated observations retain the
original event; background cancellation recovery uses the same path. These events
report billing state and do not grant access.

The lifecycle delivery worker runs under `SERVICE_FULFILLMENT_ENABLED` when
`INSIDER_LIFECYCLE_ENDPOINT` and `INSIDER_FULFILLMENT_TOKEN` are configured. The
endpoint requires HTTPS (loopback HTTP is allowed for tests). It receives the
saved JSON with a bearer token and the event ID as `Idempotency-Key`; redirects
are refused. Only HTTP 200 or 204 acknowledges durable acceptance, not 202.

Each checkout is delivered in revision order. A one-minute lease permits crash
recovery; retries retain the original payload and back off from one minute to one
hour. Attempt fencing prevents a stale worker from acknowledging a reclaimed job.
An event needing review blocks later revisions for that checkout. Missing or
changed account ownership goes to review before sending.

The Insider integration branch implements the receiver at
`/api/internal/commerce/subscription-state`. It deduplicates identical events,
requires consecutive checkout revisions and atomically queues a cancellation
confirmation before acknowledging acceptance. Its migration 002 and this backend's
`insider.subscription_cancellation` transactional-mail allowlist must be deployed
before enabling the endpoint. Live cross-service delivery remains unverified.

Fresh-database regression coverage verifies repeated-observation deduplication,
recovered cancellation events, preserved event evidence and database rejection of
event rewriting/deletion, ordered claims, retry backoff and stale-worker fencing.

## Insider subscription management API

The authenticated `/api/internal/insider/checkouts` adapter accepts an explicit
`billing_mode: "recurring"` for Stripe monthly/annual memberships. It uses shared
checkout reservations and returns `checkout_id` plus `checkout_url`; no shop order
exists until a verified invoice is recorded. Missing or `fixed_term` mode preserves
the existing fixed-term contract. Unknown modes are rejected.

Recurring mode requires `INSIDER_STRIPE_TAX_CODE`, configured settlement delivery
and lifecycle delivery. Tax classification comes only from server configuration;
it does not copy Alerts' SaaS classification. Price must match the product registry
($21 monthly or $210 annually, before applicable tax), and both return URLs must
share an allowed origin. Campaign attribution and public credit are rejected for
this adapter because the recurring settlement contract does not yet carry them.
Checkout conflicts return 409; provider ambiguity retains the reservation for retry
or background reconciliation. Insider's purchase UI must explicitly disclose
renewal and send recurring mode before this becomes a public product flow.

Authenticated Insider servers can POST JSON to:

- `/api/internal/insider/subscriptions/status`: `person_id`, `checkout_id`,
  `product_code` (Insider monthly or annual membership only). Refreshes verified
  Stripe state and returns `checkout_id`, `product_code`, `revision`, `observed_at`
  and `subscription`. The subscription snapshot includes `state`,
  `providerStatus`, `cancelAtPeriodEnd`, `collectionPaused`, `cancelAt`,
  `PeriodStart` and `PeriodEnd` (Unix seconds). Provider invoice IDs are omitted
  from the value exposed to the product. This describes billing, not content access.
- `/api/internal/insider/subscriptions/cancel`: the same identity fields plus
  UUID `request_id`, reviewed `revision` and `period_end`. Send matching
  `Idempotency-Key`. The account/product-scoped request is persisted before provider
  I/O. Returns `request_id` and `state`: `confirmed`, `pending`, or `review`.
  Pending work returns HTTP 202, including an ambiguous provider response; retry
  the same request ID, never invent a replacement because of a network error.

Both require the private Insider service bearer token and return no-store JSON.
Insider must authenticate its reader, derive `person_id` from that session, enforce
browser CSRF protection, and keep this service credential server-side. Missing
owned subscriptions return 404; stale reviewed state returns 409. Status refresh
failure returns 503 rather than treating stale data as current. These routes do
not create subscriptions, alter email consent, issue refunds or grant content.
Tests cover boundary rejection, actual PostgreSQL status/cancellation, cross-account
requests, and pending-to-confirmed replay after a lost provider response. Reader UI
wiring and cancellation confirmation delivery remain outstanding.

Status requests may alternatively send only `person_id`. Shared commerce resolves
the account's open, bound Insider subscription and returns its checkout/product
identifiers with the verified state. Partial identity pairs are rejected; explicit
checkout requests still require the matching product. Cancellation always requires
the explicit identity and reviewed revision/period returned by status. This lets
Insider keep its existing order references without duplicating the recurring
subscription mapping. Account discovery never returns Alerts subscriptions or
another reader's agreement; absence returns 404.

External fulfillment exposes aggregate Prometheus gauges for pending/accepted/
review jobs and oldest pending creation time. Labels contain only the bounded
state, never accounts, recipients or payment IDs. Protected collection uses the
existing business-metrics freshness/success signals. The fulfillment rules in
`ops/service-fulfillment-alerts.yml` warn on reviewed jobs and pending access
delivery older than fifteen minutes, with sustained-condition delays and fresh
collection required. PostgreSQL aggregate checks, collector privacy tests and
promtool rule tests pass. Deploying these rules and routing alerts to operators
remain launch tasks; no monitoring system was changed by this implementation.

## Insider mail delivery boundary

Insider owns its campaign and transactional queues and calls the shared mailer
for recipient suppression checks, delivery, cancellation and erasure. The owner
confirmed that the former bitcoin++ relay only had local test usage. Its campaign,
audience-resolution, transactional-email and cancellation endpoints and unused
campaign/suppression tables have been removed from the unmerged integration.

Bitcoin++ still owns accounts, checkout and billing lifecycle delivery, and accepts
minimal subscriber projections. The Insider service token remains necessary for
those integrations. No production migration or mail delivery was performed.

### Insider projections after account deletion

Subscriber-status projection intake only writes to an existing person whose
`is_deleted_account` flag is false. A delayed projection for a removed account, or
for an anonymous historical contributor, is discarded (`applied: false`) so the
caller can stop retrying obsolete state. It does not recreate an account or attach
membership/newsletter status to retained anonymous history. Reads also exclude
anonymous deleted-account records. The people foreign key still protects a race
between projection insertion and account removal; deletion cascades existing
projections.

The PostgreSQL regression performs a real `DeletePerson`, submits a newer delayed
projection, verifies no projection is restored, and checks that an unrelated
reader's projection remains unchanged. This complements Insider's own blocked
account checks; neither side treats the projection as access authority or email
consent.

### Alerts checkout recovery monitoring

Protected business metrics expose aggregate recovery state without account,
checkout, session or payment identifiers:

- `btcpp_web_alerts_checkout_recovery_jobs{state="missing_reference|referenced|bound"}`:
  counts open, account-owned checkout records. Bound means a verified subscription
  binding exists; it does not mean the latest invoice is paid.
- `btcpp_web_alerts_checkout_oldest_due_timestamp_seconds`: earliest scheduled
  reconciliation among open records. Zero means no work exists; a future timestamp
  is normal. The schedule also acts as the provider-attempt lease.
- `btcpp_web_alerts_checkout_oldest_unresolved_timestamp_seconds`: creation time of
  the oldest open checkout without a subscription binding. This includes missing
  references and completed-payment conflicts awaiting review. Retrying does not
  reset this age. Closed and deleted-account records are excluded.

`ops/alerts-checkout-alerts.yml` warns when reconciliation is more than 15 minutes
overdue for five minutes, or an unbound checkout remains unresolved beyond four
hours for ten minutes. The latter exceeds the normal two-hour hosted checkout
window and catches repeated failures even while the schedule advances. Age is
an operational signal, never proof that payment failed or a session expired.

Rules require successful, fresh business metrics. Existing metrics-health alerts
must also be installed so collection failure cannot silently mask these signals.
Verify `SERVICE_STRIPE_RECONCILIATION_ENABLED`, provider availability, and saved
checkout references before taking recovery action. Completed-payment conflicts
require payment/admin review; do not create a replacement charge from a timeout.

Local PostgreSQL/collector tests and `promtool test rules
ops/alerts-checkout-alerts.test.yml` pass. Production scraping, rule installation,
and alert routing remain deployment work.

### Inspecting Alerts checkout recovery

Use the read-only operator command with the deployed database configuration:

```sh
./target/service-checkouts
./target/service-checkouts -checkout CHECKOUT_UUID
```

The default lists at most 100 oldest unresolved, account-owned checkouts. An
explicit UUID also returns a closed checkout or one bound to a subscription.
Deleted-account rows are omitted; their separate cancellation workflow owns
recovery. Results contain checkout/session references, recovery state, creation
and reconciliation timestamps, closure time, and whether another purchase
conflicts with unbound checkout access. Buyer emails, frozen intent payloads,
credentials, and payment links are not returned.

`referenced` is a local recovery state, not proof of payment. `access_conflict`
means the normal checkout eligibility query currently finds conflicting purchase
or retained-access evidence; it does not prove that the Stripe session completed.
The command performs no provider calls or mutations. Review provider status and
recorded payment facts before taking any separate recovery action.

`make build-ops` now builds `service-checkouts`, `service-receipts`,
`service-refunds`, and `service-account-cancellations`; the Docker build invokes
that target. Local builds, command help, a read-only empty lookup, and PostgreSQL
inspection regressions pass. Container runtime verification remains open.

Refund inspection returns `{ "items": [...], "next": "..." }`. Each page contains
up to 100 records. Pass `next` as `-after` with the same attempt filter; no `next`
means the final page. The admin Refund review page offers the same Next page link.
The immutable record cursor avoids skipping later refunds when earlier jobs are
resolved. Attempt-filtered inspection includes completed refund records.

## Alerts administration

The global administrator role manager offers `alerts-admin`. Assigning it adds
`people_roles(scope='alerts', position='admin')`; removing it revokes that
permission. No migration or automatic assignment is required. This role grants
no global, accounts or conference administration. Only global administrators
can edit roles through the existing CSRF-protected role manager.

The existing identity API returns current roles with `identity:self:read`.
Alerts uses that response on every privileged request and requires the exact
`alerts-admin` tag. Deploy the corresponding Alerts update before relying on
this role for its admin interface. The account settings page links authorized
users to https://alerts.btcpp.dev/admin. Newly granted administrators sign in
again to establish the short-lived, encrypted identity session.

### Alerts-admin operational recipients

`GET /api/internal/email-directory/alerts/operators` is restricted to the Alerts
email-directory bearer token. It returns current alerts-admin account IDs and a
verified email, preferring the primary address. Deleted accounts and erased
contacts are excluded. Admins without a verified email remain in the response
so Alerts can notify their linked Telegram chat. Insider credentials and
anonymous callers cannot retrieve the directory. The response is private and
uncacheable; ordinary Alerts users have no access to it.

This endpoint supports immediate and hourly repository-health notices sent by
Alerts. No database migration or new secret is required on bitcoin++.
