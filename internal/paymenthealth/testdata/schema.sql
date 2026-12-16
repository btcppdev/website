-- Read-model fixture mirrors the queried columns and ownership constraints of
-- migrations 027, 105, 128, 135, 169, and 185. No external services are used.
CREATE TABLE conferences(id uuid PRIMARY KEY,tag text);
CREATE TABLE ticket_reservations(id uuid PRIMARY KEY,conference_id uuid,status text,provider text,provider_id text,created_at timestamptz,updated_at timestamptz,email text);
CREATE TABLE community_prize_pools(node_id text,status text);
CREATE TABLE community_payment_cursors(node_id text,synced_at timestamptz);
CREATE TABLE community_payment_receipts(node_id text,payment_hash text,received_msat bigint,paid_at timestamptz);
CREATE TABLE community_pool_credits(node_id text,payment_hash text);
CREATE TABLE shop_orders(id uuid PRIMARY KEY,checkout_kind text NOT NULL DEFAULT 'merch',source text NOT NULL DEFAULT 'online',
 status text NOT NULL DEFAULT 'pending',payment_provider text NOT NULL DEFAULT 'stripe',payment_provider_id text NOT NULL DEFAULT '',
 created_at timestamptz NOT NULL,updated_at timestamptz NOT NULL,paid_at timestamptz,checkout_expires_at timestamptz);
CREATE TABLE service_purchase_requests(id uuid PRIMARY KEY,order_id uuid UNIQUE NOT NULL REFERENCES shop_orders(id),request_key text NOT NULL,quote_snapshot jsonb NOT NULL,created_at timestamptz NOT NULL);
CREATE TABLE service_payment_attempts(id uuid PRIMARY KEY,purchase_id uuid UNIQUE NOT NULL REFERENCES service_purchase_requests(id),provider text NOT NULL,provider_reference text,settled_at timestamptz);
CREATE TABLE service_payment_checkout_expirations(attempt_id uuid PRIMARY KEY);
CREATE TABLE service_fulfillment_jobs(attempt_id uuid PRIMARY KEY,state text NOT NULL);
CREATE TABLE service_entitlements(purchase_id uuid PRIMARY KEY);
CREATE TABLE service_payment_refunds(provider text NOT NULL,refund_reference text NOT NULL,attempt_id uuid NOT NULL,refunded_at timestamptz NOT NULL,recorded_at timestamptz NOT NULL,PRIMARY KEY(provider,refund_reference));
CREATE TABLE expedition_reservations(id uuid PRIMARY KEY,provider text NOT NULL,state text NOT NULL,created_at timestamptz NOT NULL,confirmed_at timestamptz,hold_expires_at timestamptz NOT NULL);
CREATE TABLE expedition_installments(reservation_id uuid REFERENCES expedition_reservations(id),number int,due_at timestamptz NOT NULL,paid_order_id text,PRIMARY KEY(reservation_id,number));
CREATE TABLE service_stripe_checkouts(id uuid PRIMARY KEY,product_code text NOT NULL,stripe_session_id text,created_at timestamptz NOT NULL,closed_at timestamptz);
CREATE TABLE service_stripe_subscriptions(checkout_id uuid PRIMARY KEY);
CREATE TABLE service_stripe_subscription_state(checkout_id uuid PRIMARY KEY,snapshot jsonb NOT NULL,observed_at timestamptz NOT NULL);
CREATE TABLE service_stripe_invoices(invoice_id text PRIMARY KEY,checkout_id uuid NOT NULL,order_id uuid UNIQUE NOT NULL,starts_at timestamptz NOT NULL,created_at timestamptz NOT NULL);
CREATE TABLE alerts_stripe_renewals(invoice_id text PRIMARY KEY,checkout_id uuid NOT NULL,state text NOT NULL,due_at timestamptz NOT NULL,observed_at timestamptz NOT NULL);
CREATE TABLE alerts_stripe_increases(quote_id uuid PRIMARY KEY,checkout_id uuid NOT NULL,state text NOT NULL,created_at timestamptz NOT NULL,updated_at timestamptz NOT NULL);
CREATE TABLE alerts_stripe_increase_quotes(id uuid PRIMARY KEY,expires_at timestamptz NOT NULL);
CREATE TABLE alerts_stripe_increase_payments(quote_id uuid PRIMARY KEY,invoice_id text UNIQUE NOT NULL,order_id uuid UNIQUE NOT NULL);
CREATE TABLE registrations(id uuid PRIMARY KEY,platform text,amount_paid numeric,checkout_id text,registered_at timestamptz,created_at timestamptz,updated_at timestamptz);
CREATE TABLE refunds(id uuid PRIMARY KEY,order_id uuid NOT NULL,provider text NOT NULL,provider_refund_id text NOT NULL DEFAULT '',status text NOT NULL,created_at timestamptz NOT NULL,completed_at timestamptz);
