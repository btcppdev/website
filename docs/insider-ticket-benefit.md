# Annual Insider event discount

Direct, verified annual Insider payments receive one personal 50% standard-ticket
discount per purchased term. Both recurring Stripe invoices and prepaid annual
Stripe/OpenNode terms qualify. Monthly, complimentary/imported access and
season-pass access do not create a benefit. Anyone holding an unrevoked paid
current/future season pass is excluded, even with a separate paid Insider term.

Migration `196_insider_ticket_benefits.sql` links the person, paid purchase, payment
attempt, ordinary discount, and exact term. Fulfillment issues the benefit
idempotently. The account lookup also issues missing benefits for existing verified
annual payments. Cancelling renewal does not change the paid term. Refund evidence,
an invalidated purchase, term expiry, or season-pass ownership prevents use.

`POST /api/internal/insider/ticket-benefit` uses `INSIDER_SERVICE_TOKEN` and accepts
only `person_id`. It returns the status, available code, expiry, and current eligible
event links. Insider derives this endpoint alongside its configured commerce
checkout endpoint. `GET /insider/ticket-benefit/{ticket}` signs the member in if
necessary and opens ticket checkout with the code filled in. Checkout rechecks the
signed-in owner, current annual purchase and season-pass exclusion.

The discount applies to the first standard ticket in a basket. Additional tickets
cost full price; student/local/supporter tickets, Antarctica, add-ons, card fees and
tax are outside the discount. Existing offer selection prevents stacking. Prices
retain cents, including half of an odd-dollar ticket price.

There are deliberately **no member-code checkout holds**. Normal event inventory
reservations remain. Existing successful ticket fulfillment increments the code's
usage; later checkout attempts reject a spent code. Simultaneous unpaid checkouts
can still both complete, as explicitly accepted for this first version. Duplicate
provider callbacks retain the existing fulfillment idempotency.

Apply the migration before deploying this commerce build, then deploy the Insider
account UI. An older commerce server returning 404 leaves the account page working.
No live coupons, payments, or emails are created by local preview/testing. The
preview uses fictional members and a mock code.

Verification: `TestInsiderTicketBenefitPostgres`, ordinary discount/ticket-cart
integration tests, and Insider `TestAccountTicketBenefit`. Use a migrated disposable
database with `BTCPP_EVENT_WIZARD_TEST=1 BTCPP_POSTGRES_SMOKE=1 DATABASE_URL=...`.
