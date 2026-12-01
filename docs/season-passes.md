# 2027 season passes and dashboard

The account dashboard now groups tickets, talks, volunteering, and event management into event workspaces. `/dashboard` keeps speaker actions, QR tickets, the affiliate callout, and the pass wallet visible. Existing affiliate, sponsor, organization, profile, and billing pages keep their original routes.

## Administration

`/admin/season-passes` is global-admin-only. Edit tier names, whole-dollar prices, ticket and +1 counts, benefits, visibility, and per-tier/global sales pauses. Save a draft, use **Save & preview**, then **Publish changes**. Hidden tiers disappear from the comparison and cannot start checkout. Paused tiers stay visible without a purchase button. All sales paused also removes event/checkout/dashboard upsells.

New installations start with sales paused. Existing provider invoices may still settle while paused; they fulfill the quoted benefits. Each order records its catalog revision and full plan, and each purchased pass stores that snapshot. Publishing edits never changes existing pass benefits. Upgrades credit the purchased Bitcoin base price, and must preserve all previously included benefits. Never delete a tier to stop selling it.

## Main routes

- `/passes`: plan comparison and estimated value; links from 2027 event tickets, checkout, and the dashboard.
- `/passes/checkout?tier=seasonal` (also `all-season`, `patron`): authenticated checkout with server-side prices, upgrade differences, 5% card surcharge, and versioned terms.
- `/dashboard/passes`: booking, transfers, +1 tickets/codes, benefits, and opt-in recognition.
- `/dashboard/events/{tag}`: tickets, speaker resources, volunteering, and management tabs, scoped to the account's event relationships and roles.
- `/dashboard/ticket-transfer?ticket={ref}`: create a recipient-email-bound transfer link. A recipient signs in with a verified matching email; accepting invalidates the old QR. Pending links expire after 14 days and can be cancelled. Links are shared by the sender; no transfer email is sent automatically.
- `/{tag}/admin/season-passes`: event-admin roster, booklet-name CSV, and pickup/VIP/challenge fulfillment tracking.
- `/dashboard/passes/recordings`: scheduled 2027 recording premieres for All-Season/Patron holders; playback uses the configured Spaces storage.

## Purchase and benefit rules

The initial catalog and shared rules live in `internal/seasonpass`. Published catalog revisions and purchase snapshots are stored in PostgreSQL. Seasonal costs $1,199 for three event tickets; All-Season $1,799 and Patron $3,499 include five. No sales caps. Several tickets can be booked for one event. Redemption uses the same inventory lock as paid ticket checkout and does not reserve seats in advance. The 48-hour redemption deadline is stated in terms, intentionally not enforced in code. Antarctica is excluded from admission redemption.

An unbooked season ticket can transfer independently. Once booked, any event ticket transfers only for that event and never becomes an unbooked season ticket. Patron +1 issuance requires the holder's own booked season ticket at that event, once per distinct event, maximum five. The personal benefit never transfers. All-Season/Patron +1 codes apply to one eligible 2027 ticket, hold one use during checkout, and do not stack. Codes can be shared.

Every tier receives the calendar-year 2027 Insider and alerts 50-project benefits, a 10% shop discount when no code is applied, and event canvases. Existing subscription periods are not extended. Exclusive merch/canvases are pickup-only. Recognition requires opt-in. Patron Antarctica checkout uses the larger available offer: 3% Patron or the existing 5% full Bitcoin payment discount, never both.

Verified payments use the existing service-order ledger, Stripe/OpenNode adapters, tax policy, receipt queue, and fulfillment worker. Retries preserve one pass and credit balance; upgrades preserve booked/transferred tickets. Revoked/refunded source purchases stop benefits and revoke admission derived from the pass.

## Deploy together

Apply website migrations 185–188 using the normal migration command. Deploy the Insider receiver change in `btcpp-insider` before enabling sales. It adds authenticated `POST /api/internal/benefits/season-pass`, using the existing commerce fulfillment token. The website derives this URL from `INSIDER_FULFILLMENT_ENDPOINT` and sends fixed-year benefit activation/revocation with retries. Enable the existing `SERVICE_FULFILLMENT_ENABLED=true` worker, configure `INSIDER_FULFILLMENT_TOKEN`, and retain normal service receipt/payment reconciliation workers. Stripe and OpenNode use existing credentials and callbacks. No separate redirect setting is needed.

Insider benefit delivery and account removal remain separate: the existing account-deletion delivery erases Insider account data, while benefit revocation terminates only the included pass access. Early-premiere playback requires Spaces configuration. Event staff use the roster to fulfill physical benefits, dinner invitations, and the Patron challenge.

## Local review

Use an isolated PostgreSQL database named `btcpp_dashboard_dev` on loopback, `PROD=false`, and `MAILER_OFF=true`. Run migrations, `go run ./cmd/dev-seed`, then `go run ./cmd/dev-season-pass`. The latter refuses any other database and creates simulated payment evidence without contacting providers. Build/run the website normally. On `/login`, open Developer tools and sign in as `dev-admin@example.test` for a Patron pass, speaker slot, affiliate code, and tickets; `mara.chen@example.test` is a second account for transfers.

The local preview deliberately has no real payment or email credentials. Purchase forms are visible; payment buttons remain disabled until provider configuration is supplied. Real payment callbacks are verified by signed-webhook tests and a local HTTP mock provider, not by live charges. Slides links save locally; file uploads/playback use the existing configured Spaces integration.

Relevant tests: `TestSeasonPassLifecycle`, `TestSeasonPassStripeWebhook`, `TestSeasonOpenNodeSettlement`, dashboard workspace/template tests, and Insider `TestSeasonPassBenefitReceiver`. Database integration tests require the repository's `BTCPP_EVENT_WIZARD_TEST` / `BTCPP_POSTGRES_SMOKE` flags and `DATABASE_URL`.

## Regional event URLs

The 2027 event slugs are `euro27`, `latam27`, `usa27`, `africa27`, and `asia27`. Migration 184 renames the four city-based draft slugs in place, preserving event IDs, related records, staff roles, and explicit artwork paths. Old event URLs redirect to the regional URLs once the accompanying handler is deployed.
