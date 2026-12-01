CREATE TABLE season_passes (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 person_id uuid REFERENCES people(id) ON DELETE SET NULL,
 season integer NOT NULL CHECK(season=2027),
 tier text NOT NULL CHECK(tier IN ('seasonal','all-season','patron')),
 source_order_id uuid NOT NULL REFERENCES shop_orders(id),
 revoked_at timestamptz,
 recognition_name text NOT NULL DEFAULT '' CHECK(length(recognition_name)<=120),
 recognition_public boolean NOT NULL DEFAULT false,
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(person_id,season)
);
CREATE TABLE season_pass_purchases (
 order_id uuid PRIMARY KEY REFERENCES shop_orders(id),
 pass_id uuid NOT NULL REFERENCES season_passes(id),
 from_tier text NOT NULL DEFAULT '',
 to_tier text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE season_ticket_credits (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 pass_id uuid NOT NULL REFERENCES season_passes(id),
 ordinal integer NOT NULL CHECK(ordinal BETWEEN 1 AND 5),
 owner_id uuid REFERENCES people(id) ON DELETE SET NULL,
 registration_id uuid UNIQUE REFERENCES registrations(id),
 redeemed_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(pass_id,ordinal),
 CHECK((registration_id IS NULL)=(redeemed_at IS NULL))
);
CREATE INDEX season_ticket_owner ON season_ticket_credits(owner_id);
CREATE TABLE season_guest_tickets (
 pass_id uuid NOT NULL REFERENCES season_passes(id),
 conference_id uuid NOT NULL REFERENCES conferences(id),
 paired_registration_id uuid NOT NULL REFERENCES registrations(id),
 registration_id uuid NOT NULL UNIQUE REFERENCES registrations(id),
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(pass_id,conference_id)
);
CREATE TABLE season_friend_codes (
 pass_id uuid NOT NULL REFERENCES season_passes(id),
 slot integer NOT NULL CHECK(slot BETWEEN 1 AND 8),
 discount_id uuid NOT NULL UNIQUE REFERENCES discounts(id),
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(pass_id,slot)
);
CREATE TABLE season_discount_reservations (
 discount_id uuid PRIMARY KEY REFERENCES discounts(id),
 reservation_id uuid NOT NULL UNIQUE REFERENCES ticket_reservations(id),
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE season_benefit_pickups (
 pass_id uuid NOT NULL REFERENCES season_passes(id),
 benefit text NOT NULL CHECK(benefit IN ('merch','canvas','vip-dinner','hackathon-challenge')),
 event_id uuid NOT NULL REFERENCES conferences(id),
 recorded_by uuid REFERENCES people(id) ON DELETE SET NULL,
 created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY(pass_id,benefit,event_id)
);
CREATE UNIQUE INDEX season_one_merch ON season_benefit_pickups(pass_id) WHERE benefit='merch';
CREATE UNIQUE INDEX season_one_challenge ON season_benefit_pickups(pass_id) WHERE benefit='hackathon-challenge';
CREATE TABLE season_benefit_deliveries (
 pass_id uuid PRIMARY KEY REFERENCES season_passes(id),
 insider_delivered_at timestamptz,
 attempts integer NOT NULL DEFAULT 0,
 next_attempt_at timestamptz NOT NULL DEFAULT now(),
 lease_until timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE ticket_transfers (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 registration_id uuid REFERENCES registrations(id),
 credit_id uuid REFERENCES season_ticket_credits(id),
 sender_id uuid REFERENCES people(id) ON DELETE SET NULL,
 recipient_email citext NOT NULL,
 token_hash bytea NOT NULL UNIQUE,
 expires_at timestamptz NOT NULL,
 accepted_at timestamptz,
 accepted_by uuid REFERENCES people(id) ON DELETE SET NULL,
 cancelled_at timestamptz,
 created_at timestamptz NOT NULL DEFAULT now(),
 CHECK((registration_id IS NOT NULL)::int+(credit_id IS NOT NULL)::int=1)
);
CREATE UNIQUE INDEX pending_ticket_transfer ON ticket_transfers(registration_id) WHERE accepted_at IS NULL AND cancelled_at IS NULL;
CREATE UNIQUE INDEX pending_credit_transfer ON ticket_transfers(credit_id) WHERE accepted_at IS NULL AND cancelled_at IS NULL;

ALTER TABLE service_legal_revisions DROP CONSTRAINT service_legal_revisions_product_code_check;
ALTER TABLE service_legal_revisions ADD CONSTRAINT service_legal_revisions_product_code_check CHECK(product_code IN ('alerts.repository-slots','insider.membership','insider.article','insider.membership.monthly','insider.membership.annual','insider.article.gifts','expedition.antarctica2028.passage','seasonpass.2027'));
INSERT INTO service_legal_revisions(product_code,version,terms_text,privacy_text,content_sha256,effective_at) VALUES('seasonpass.2027','2027-season-pass-v1',$terms$All sales are final. No cancellations. Prices are in USD; card payments add 5%. Each pass includes three (Seasonal) or five (All-Season and Patron) tickets for eligible bitcoin++ events in 2027. Several tickets may be used at the same event. Antarctica is excluded from admission redemption.
Tickets must be redeemed at least 48 hours before the event's first doors. No tickets are held for pass holders: redeem before the event sells out. An unredeemed season ticket may be transferred; a ticket booked for an event can only be transferred for that same event. A purchased event ticket cannot become a season ticket.
All tiers include bitcoin++ Insider Edition access for January 1–December 31, 2027, the bitcoin++ alerts 50-project bundle for that period, 10% off merchandise, and an Exclusive Event Canvas at each event attended. Existing subscribers receive no extra subscription term or credit. Canvases and exclusive merch are available only for pickup at events; nothing is mailed.
All-Season and Patron include Exclusive Season Pass Merch, early premieres of event recordings, and optional name recognition in conference booklets and on the website. All-Season includes five 20%-off +1 tickets; Patron includes eight. Codes apply to one discount-eligible ticket each and do not stack with other discounts.
Patron includes a +1 ticket at each of up to five different events, paired with one of the pass holder's season tickets at the same event. This benefit cannot be transferred, though an issued event ticket can be transferred. Patron also includes VIP Dinner Invitations, one hackathon challenge at one eligible event (prize funded separately), and 3% off Antarctica bunks. The season pass itself and its personal benefits cannot be transferred.$terms$,$privacy$Account details are used to issue tickets and deliver pass benefits. Booklet and website recognition is optional. See /privacy for the site privacy policy.$privacy$,'188ce0e94aaa81614c4ddb99cee92972efa65ab4c2367a602b5a858d26976d71','2026-11-23T00:00:00Z');
INSERT INTO service_legal_current(product_code,version) VALUES('seasonpass.2027','2027-season-pass-v1');
