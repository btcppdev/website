# Local API and OAuth testing

Never start the application with `PROD=true`. Rebuild a disposable seeded
database with `just dev-reset`, then start it with `just dev-up`.

## Personal access token

1. Use the development login on `/login` as a seeded account.
2. Open `/dashboard/settings` and create a personal API token.
3. Copy the token immediately; only its hash is stored.
4. Call a private endpoint:

```sh
curl -H 'Authorization: Bearer btcpp_v1.…' \
  http://localhost:8888/api/v1/me
```

Public endpoints such as `/api/v1/conferences`, `/api/v1/people`, and
`/api/v1/recordings` do not require a token. List endpoints accept `limit` and
the opaque `cursor` returned as `meta.next_cursor`.

## Device authorization for Insider Edits

Migration `202_oauth_device_grants.sql` registers the public client
`btcpp_notedita` and opts it into the [OAuth device authorization grant](https://www.rfc-editor.org/rfc/rfc8628.html).
Migration `204_insider_edits_name.sql` updates its display name to
`Insider Edits`. The client ID, redirect URI and existing grants stay the same.
Other clients have device sign-in disabled by default. No client secret is
distributed to the app. Discovery publishes `device_authorization_endpoint`
at `/.well-known/oauth-authorization-server`.

1. The device posts a URL-encoded form to `/oauth/device_authorization`
   with `client_id=btcpp_notedita` and
   `scope=insider:read insider:review insider:write offline_access`.
   Migration `203_notedita_draft_writing.sql` lets Insider Edits request draft
   writing. Existing devices need fresh approval to add that scope.
   Review-only clients can omit `insider:write`.
2. Display the returned `user_code` and `verification_uri`. The optional
   `verification_qr_png` is a base64 PNG of `verification_uri_complete`.
   Keep the private `device_code` in memory and out of URLs, logs and QR codes.
3. Open the verification page on a second device. The usual bitcoin++ login
   returns to the verification page. Check that the code on the requesting
   device matches, then approve or decline. Even existing consent requires
   this explicit check.
4. Poll `/oauth/token` with the client ID, private device code and
   `grant_type=urn:ietf:params:oauth:grant-type:device_code` in a URL-encoded
   POST body. Wait the advertised interval before each attempt. Continue
   for `authorization_pending`, add five seconds permanently for `slow_down`,
   back off on timeouts and stop on other OAuth errors or local expiry.
5. The ten-minute grant can be exchanged once. Refresh and revoke credentials
   using the existing OAuth endpoints. Removing the connected app from account
   settings also invalidates approved grants awaiting exchange.

With `DATABASE_URL` pointing to an isolated, fully migrated PostgreSQL database,
run `BTCPP_POSTGRES_SMOKE=1 go test ./internal/handlers -run TestOAuthDevice -count=1`.
The tests use temporary accounts, the site router, and the real approval form.
They do not send mail.

## OAuth authorization code with PKCE

Sign in as the seeded global admin and register a public application under
Account Settings → OAuth server. Use a loopback redirect such as
`http://127.0.0.1:8765/callback`, select the desired scopes, and copy the
client ID.

Generate a verifier and S256 challenge in the app under test, then open:

```text
http://localhost:8888/oauth/authorize?response_type=code&client_id=CLIENT_ID&redirect_uri=http%3A%2F%2F127.0.0.1%3A8765%2Fcallback&scope=profile%3Aself%3Aread%20offline_access&state=RANDOM_STATE&code_challenge=S256_CHALLENGE&code_challenge_method=S256
```

Previously approved scopes are reused for a signed-in account. Requesting any
new scope, revoking the connection, or supplying `prompt=consent` displays the
approval screen again. Reuse never changes the granted scopes or reactivates a
revoked connection. Revocation also invalidates outstanding authorization codes.

After signing in and approving consent, verify `state` and `iss` on the exact
registered redirect. Exchange the single-use code:

```sh
curl -X POST http://localhost:8888/oauth/token \
  -H 'Content-Type: application/x-www-form-urlencoded' \
  --data-urlencode 'grant_type=authorization_code' \
  --data-urlencode 'client_id=CLIENT_ID' \
  --data-urlencode 'redirect_uri=http://127.0.0.1:8765/callback' \
  --data-urlencode 'code=AUTHORIZATION_CODE' \
  --data-urlencode 'code_verifier=PKCE_VERIFIER'
```

Use the returned access token against `/api/v1/me`. If `offline_access` was
approved, exchange the refresh token once with `grant_type=refresh_token` and
replace both stored tokens with the response. Reusing an old refresh token
revokes the entire family.

The authorization-server metadata is at
`/.well-known/oauth-authorization-server`. Account Settings → Authorized apps
revokes a user's grant and all tokens. A global admin can revoke a registered
client, which revokes every token issued to it.

## Recording service credential

For `stream.btcpp.dev`, create a personal token while signed in as a
`global-admin`, selecting only `recordings:write`. Store it in a root-owned
`0400` file and inject it into the service; do not put it in Nix source,
Terraform state, command-line flags, or URLs. The service discovers scheduled
work across conferences at `GET /api/v1/recording-broadcast-plans`. After the
first full fetch, persist `meta.next_updated_after` and pass it back as the
exclusive `updated_after` cursor on later polls. It can still inspect a
conference's work queue at `GET /api/v1/conferences/{tag}/recording-candidates`
and idempotently update a record with
`PUT /api/v1/conferences/{tag}/talks/{talk_id}/recording`.

## Payment health and native Zappit sign-in

`GET /api/v1/admin/payment-health?window=24h` accepts `1h`, `24h` (default),
or `7d`. It requires `payments:monitor:read` and reloads the resource owner's
current `global-admin` role on every request. Event admins and `accts-admin`
alone cannot use it. OAuth and personal tokens use the same checks. Responses
are private/no-store; unavailable data returns 503 instead of empty healthy results.

For the native app, after deploying this API, register a **public** OAuth client
in Account Settings → OAuth server:

- Name: Zappit
- Token endpoint authentication: none (no client secret)
- Exact redirect: `dev.zappit.zappit:/oauth/callback`
- Allowed scopes: `payments:monitor:read offline_access`

Copy the public client ID into the app's Bitcoin++ sign-in configuration. The
app pins the production issuer `https://btcpp.dev`, uses the system browser and
S256 PKCE, validates state and issuer, and stores rotating tokens in Keychain.
A local backend login can be tested with the loopback OAuth flow above and the
new scope; the production-pinned app deliberately does not send credentials to
an arbitrary test hostname. Revoke access from Authorized apps to verify 401;
remove the user's admin role to verify 403 without waiting for token expiry.

The expanded response has `coverage_version: 2`, a product catalog, `flows`,
`reviews`, and the filtered `reviews_total` / `reviews_truncated`. `product`
accepts `all` (default), `tickets`, `mixed`, `shop`, `antarctica`, `insider`,
`alerts`, `season_pass`, `other`, or `contributions`. Reject unsupported or
repeated product/window parameters. Filtering occurs before review truncation.
Old `checkouts`, `issues`, and `completion_cutoff` fields remain ticket-only,
unfiltered compatibility data; never add them to the new flow counts.

| Flow | Ownership and timing |
| --- | --- |
| Tickets and mixed carts | Reservation creation cohort; eligible after 35 minutes. A shop order with the same provider/payment ID joins the reservation once. Ticket/merch processing mismatches are review items. Unlinked drafts cannot be matched by guessing buyer identity. |
| Merch, organization shops, POS/admin, orphan/other orders | All orders not owned by a service purchase, subscription invoice, upgrade or linked ticket reservation. Cohort by creation; deadline is stored checkout expiry plus five minutes, falling back to 35 minutes. |
| Service purchases | All product codes, including Insider article/gift/prepaid plans, Alerts prepaid/renewal, season passes, and future products under Other. Receipt evidence comes from service settlement. Stored expiry plus five minutes determines rate eligibility. |
| Antarctica | Initial booking/full payment uses reservation creation and hold expiry plus five minutes. Later installments use the accepted due date, even if a checkout was never started. Future obligations and unpaid later installments on released bookings are excluded. Settled payments remain visible after cancellation. |
| Subscription sign-ups | One per checkout intent, requiring its first locally recorded paid invoice. Binding a subscription alone is not payment. Eligible after the two-hour checkout period plus five minutes. |
| Later subscription invoices | All later locally recorded paid invoices, plus recorded verified Alerts renewal failures, grouped by billing-period start/due date. Stored paid evidence wins over stale failure records. History is incomplete; completion rate is null. The first locally recorded invoice belongs to sign-up even if earlier provider history was never ingested. |
| Plan upgrades | Requested Alerts upgrades own their associated invoice/order; no duplicate generic service purchase. Quote expiry plus five minutes determines eligibility. |
| Legacy ticket receipts | Positive-value registrations lacking a modern reservation/order, grouped by checkout and provider rather than attendee. Receipts only; unsuccessful attempts are unknown. |
| Refunds | Separate flow, deduplicating generic and verified service refund records. Original paid records retain settlement and show a refund subset. Generic failed refunds require review; pending refunds are flagged after seven days. No aggregate refund completion rate is inferred. |
| CLN contributions | Confirmed credited receipts by payment time. Wallet attempts are unobserved, so contribution completion rate remains null. Cursor catch-up older than 90 seconds means receipt ingestion may lag, not that the node is offline. |

`flows.records` counts records in that flow's cohort, not individual wallet
attempts or HTLCs. `paid`, `pending`, `closed`, and `failed` are mutually exclusive;
`refunded` is a subset of paid history. Completion is paid / eligible records
only where `rate_known` is true; null also means an empty eligible cohort.
Review counts span all dates and can be nonzero when the selected cohort is empty.
Do not add refunds or subscription-health observations to incoming payment totals.

Review priority is verified invoice failure, then paid-but-unapplied or
unfulfilled records / refund failures, then other investigation candidates.
Missing checkout linkage after two minutes is not proof of failure. External
activation remaining pending after two minutes, explicit fulfillment review,
and mixed cart mismatches are surfaced separately from unpaid checkouts.
Antarctica due dates do not use the ticket checkout timeout. Subscription
`initial_unpaid`/`renewal_unpaid` observations are labeled as observations unless
verified invoice failure evidence exists; recorded settlement suppresses a stale
unpaid observation. Missing or older-than-15-minute subscription observations
are monitoring gaps. The API returns at most 50 reviews, but includes the full
filtered count; choose a product to narrow results.

This covers commerce records retained by the website, not off-site payments,
unreported wallet failures, or arbitrary node receipts. Provider/payment
identifiers, buyer details and raw quote/fulfillment payloads are omitted.
No provider API calls, payment mutations, notifications or retry actions occur.
Unavailable source tables fail the report visibly instead of appearing healthy.
No schema migration is introduced by this reporting change.

Run `go test ./internal/paymenthealth ./internal/api`. For SQL coverage, set
`PAYMENT_HEALTH_TEST_DATABASE_URL` to a **disposable PostgreSQL database**. Each
test creates and removes its own schema. Tests cover ownership/deduplication,
unknown rates, product filters before truncation, new/expired checkouts,
settlement after cancellation, future/due installments, subscription bindings,
renewal recovery, upgrades, refunds, privacy, and immutable payment state.
