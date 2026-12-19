# Insider article tips

Insider readers can tip a published article through the existing bitcoin++ OpenNode account. The article checkout shows a Lightning QR immediately after invoice creation. Funds go to bitcoin++; the article and linked author IDs are retained for attribution. This service does not issue memberships or author payouts.

The default author pool is **20% of gross sats, before fees**, divided equally among authors. Insider's global administrators can change the site default; editors can override a piece's pool and individual author shares. The authenticated request includes an `allocation` snapshot with `basis: gross`, `policy_version`, `pool_bps`, `pool_sats` and author `person_id`, `weight`, `amount_sats`. Validate all identities, totals and whole-satoshi rounding independently before creating a charge. An initial client without `allocation` receives the original 20% equal gross allocation. Existing attempts retain their saved allocation on retry; policy changes never replace it.

Migration `195_insider_tip_earnings.sql` adds the allocation snapshot and append-only `insider_tip_author_earnings`. Settlement and accruals commit together. Unique tip/person/kind keys prevent duplicate credits or reversals. Verified `refunded` observations reverse existing accruals once; ordinary merchant refunds need a separate workflow. Historical rows without an allocation are not automatically backfilled. The private service route `GET /api/internal/insider/tip-earnings/{person}` returns all-time totals and the latest 25 entries from a consistent database snapshot. The caller must derive the requested person from its authenticated user; Insider does this in its Earnings page. This is accrued compensation, with no withdrawal or payment-to-author endpoint.

## Routes and configuration

The existing `INSIDER_SERVICE_TOKEN` authenticates the following internal routes through a Bearer header:

- `POST /api/internal/insider/tips`: trusted publication UUID, slug, canonical URL, title, authors (`person_id`, `name`), and integer `amount_sats` (21–1,000,000). Requires a stable `Idempotency-Key`.
- `GET /api/internal/insider/tips/{uuid}`: current verified status and invoice details.
- `GET /api/internal/insider/tips/{uuid}/qr`: PNG containing the Lightning URI; unavailable after payment or invoice expiry.
- `GET /api/internal/insider/tip-totals?publication_id={uuid}`: repeat `publication_id` for up to 50 articles. Returns `{"totals":{"uuid":{"amount_sats":2100,"tip_count":1}}}` from confirmed, non-refunded ledger rows, including historical tips. No payer, invoice, or provider data is returned. Unknown IDs return zero; Insider must restrict public requests to published articles. Migration 207 adds the supporting partial index. This read never contacts OpenNode.

Use the existing OpenNode endpoint and API key configuration. There is no new enable switch. Insider uses the matching `BTCPP_TIP_TOKEN` and `BTCPP_TIP_ENDPOINT=https://btcpp.dev/api/internal/insider/tips` and proxies responses through its own origin. Provider credentials stay on the server.

Invoice responses contain `id`, `amount_sats`, `status`, and (when available) `payment_request` and `expires_at`. Creation returns 201, a replay returns 200, and uncertain creation returns 202 with `status: creating`. Reusing a key with different article/amount metadata returns 409. A definitive provider rejection marks the attempt failed; an ambiguous failure never automatically creates another charge for that key.

## Settlement and recovery

Migration `194_insider_article_tips.sql` adds the attempt/attribution table and an append-only, deduplicated provider observation table. Requests are claimed before charge creation to prevent duplicate invoices on retries. Exact-satoshi charges omit fiat currency and request a twenty-minute invoice lifetime (`ttl: 20`). The returned provider expiry controls the countdown and QR availability; existing invoices retain their original expiry.

OpenNode calls `POST /callback/opennode-insider-tip/{uuid}`. Its HMAC authenticates only the charge ID, so the handler retrieves charge details independently and checks the article-tip order ID, amount, currency and settlement status. Webhook-supplied status and browser wallet responses never mark a tip paid. Paid state cannot regress to unpaid through a stale callback.

Status reads refresh provider evidence; a production reconciliation worker checks known unpaid/expired charges every minute, for seven days. A callback can bind a charge whose create response was lost, including recovering its invoice when OpenNode returns it. A pending attempt with no charge ID and no callback requires provider investigation; do not blindly issue a second charge under the same request key.

## Rollout and verification

1. Apply migrations 194 and 195 and deploy these routes on bitcoin++ before deploying Insider's QR checkout and policy migration 023.
2. Verify the existing service tokens match without printing them, and the existing OpenNode key permits creating and reading charges.
3. On beta, choose a small tip, check its QR and wallet link, then close/reopen and refresh to confirm the same invoice is retained.
4. Have a reader pay that invoice; verify OpenNode settlement, one paid ledger record with the correct article/author IDs, and the paid message. Never infer settlement from the browser alone.

Automated integration tests use a migrated disposable PostgreSQL database and an in-process OpenNode simulator; no provider credentials or real payments are used:

```sh
INSIDER_TIPS_TEST_DATABASE_URL='postgres://postgres@127.0.0.1:55497/insider_tip_shares_tests?sslmode=disable' go test -race ./internal/handlers -run '^TestInsiderTip' -count=1
```

Coverage includes concurrent retries, lost responses, invoice recovery, QR expiry, forged callbacks, wrong order/amount/currency, frozen allocation replay, fee-independent gross earnings, duplicate paid callbacks, single reversals and stale observations. Accounts categorization and the general payment-health API do not yet read these tip records.

## Article funding contributions

With migration 208, trusted requests can set `funding: true` and optional `contributor_id`. A campaign tip freezes its gross USD equivalent from OpenNode `/v1/rates` (`data.BTCUSD.USD`) at invoice creation, using exact decimal arithmetic and rounding down to cents. Replaying the same request reuses the saved invoice, quote, contributor and author allocation. Non-campaign tips remain unchanged. Existing/historical invoices without a funding row are not backfilled.

`insider_tip_funding` stores the quote and durable delivery state. Verified paid/refunded observations record settlement/reversal in the same transaction as the existing tip and author ledger. Settlement is delivered before reversal, with stable event IDs and timestamps, via the configured `INSIDER_FULFILLMENT_ENDPOINT` / `INSIDER_FULFILLMENT_TOKEN`. A one-minute reconciliation worker retries independently of the reader; leases and attempt fencing coordinate workers, and receiver idempotency handles delivery after a lost acknowledgment. Only HTTP 200/204 marks delivery accepted.

The fulfillment product is `insider.article.tip`, source reference `insider-tip:<uuid>`, event ID `opennode:tip:<uuid>:settled|reversed`, resource/contribution ID the article UUID, and currency USD. `amount_cents` is the frozen gross value; `settled_sats` is the unchanged invoice amount. Anonymous contributors have an empty person ID and no public credit. Invoice responses include `funding_amount_cents` and `funding_status` (`pending` or `applied`). Small tips can quote zero cents without losing their satoshi earnings.

Deploy migration 208 and these routes before Insider sends funding requests; deploy Insider’s migration 028/fulfillment receiver before expecting acknowledgments. The receiver opens an article when its goal is reached, grants no personal access for a tip, accepts continued contributions after release, and does not re-lock a public article on refund. Existing author shares and compensation accounting are unchanged.
