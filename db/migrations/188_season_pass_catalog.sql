CREATE TABLE season_catalog_versions (
 id bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
 season integer NOT NULL CHECK(season=2027),
 catalog jsonb NOT NULL,
 created_by uuid REFERENCES people(id) ON DELETE SET NULL,
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE TABLE season_catalog (
 season integer PRIMARY KEY CHECK(season=2027),
 revision bigint NOT NULL DEFAULT 0,
 draft jsonb NOT NULL,
 published_id bigint NOT NULL REFERENCES season_catalog_versions(id),
 updated_by uuid REFERENCES people(id) ON DELETE SET NULL,
 updated_at timestamptz NOT NULL DEFAULT now()
);
INSERT INTO season_catalog_versions(season,catalog) VALUES(2027,$catalog${"Paused": true, "Offers": [{"Key": "seasonal", "Name": "Seasonal", "PriceCents": 119900, "Tickets": 3, "FriendTickets": 0, "GuestTickets": 0, "Insider": true, "Alerts": true, "Canvas": true, "MerchDiscount": true, "Merch": false, "Recognition": false, "EarlyRecordings": false, "VIP": false, "Challenge": false, "Antarctica": false, "Visible": true, "Paused": false}, {"Key": "all-season", "Name": "All-Season", "PriceCents": 179900, "Tickets": 5, "FriendTickets": 5, "GuestTickets": 0, "Insider": true, "Alerts": true, "Canvas": true, "MerchDiscount": true, "Merch": true, "Recognition": true, "EarlyRecordings": true, "VIP": false, "Challenge": false, "Antarctica": false, "Visible": true, "Paused": false}, {"Key": "patron", "Name": "Patron", "PriceCents": 349900, "Tickets": 5, "FriendTickets": 8, "GuestTickets": 5, "Insider": true, "Alerts": true, "Canvas": true, "MerchDiscount": true, "Merch": true, "Recognition": true, "EarlyRecordings": true, "VIP": true, "Challenge": true, "Antarctica": true, "Visible": true, "Paused": false}]}$catalog$);
INSERT INTO season_catalog(season,draft,published_id) SELECT season,catalog,id FROM season_catalog_versions;
ALTER TABLE season_passes ADD COLUMN plan_snapshot jsonb;
UPDATE season_passes SET plan_snapshot=$plan${"Key": "seasonal", "Name": "Seasonal", "PriceCents": 119900, "Tickets": 3, "FriendTickets": 0, "GuestTickets": 0, "Insider": true, "Alerts": true, "Canvas": true, "MerchDiscount": true, "Merch": false, "Recognition": false, "EarlyRecordings": false, "VIP": false, "Challenge": false, "Antarctica": false}$plan$ WHERE tier='seasonal';
UPDATE season_passes SET plan_snapshot=$plan${"Key": "all-season", "Name": "All-Season", "PriceCents": 179900, "Tickets": 5, "FriendTickets": 5, "GuestTickets": 0, "Insider": true, "Alerts": true, "Canvas": true, "MerchDiscount": true, "Merch": true, "Recognition": true, "EarlyRecordings": true, "VIP": false, "Challenge": false, "Antarctica": false}$plan$ WHERE tier='all-season';
UPDATE season_passes SET plan_snapshot=$plan${"Key": "patron", "Name": "Patron", "PriceCents": 349900, "Tickets": 5, "FriendTickets": 8, "GuestTickets": 5, "Insider": true, "Alerts": true, "Canvas": true, "MerchDiscount": true, "Merch": true, "Recognition": true, "EarlyRecordings": true, "VIP": true, "Challenge": true, "Antarctica": true}$plan$ WHERE tier='patron';
ALTER TABLE season_passes ALTER COLUMN plan_snapshot SET NOT NULL;
ALTER TABLE season_ticket_credits DROP CONSTRAINT season_ticket_credits_ordinal_check;
ALTER TABLE season_ticket_credits ADD CHECK(ordinal BETWEEN 1 AND 100);
ALTER TABLE season_friend_codes DROP CONSTRAINT season_friend_codes_slot_check;
ALTER TABLE season_friend_codes ADD CHECK(slot BETWEEN 1 AND 100);

INSERT INTO service_legal_revisions(product_code,version,terms_text,privacy_text,content_sha256,effective_at) VALUES('seasonpass.2027','2027-season-pass-v2',$terms$All sales are final. No cancellations. Prices are in USD; card payments add 5%. Your order records your pass tier, included ticket counts and benefits. Later catalog changes do not change a purchased pass. Upgrades show the additional cost and the resulting benefits before payment.
Event tickets are valid at eligible bitcoin++ events in 2027. Several tickets may be used at the same event. Antarctica admission is excluded. Redeem at least 48 hours before first doors and before sellout; no tickets are held for pass holders. An unredeemed season ticket may be transferred. A booked ticket transfers only for that same event; a purchased event ticket cannot become a season ticket.
Included Insider Edition and bitcoin++ alerts subscriptions run January 1–December 31, 2027. Existing subscribers receive no extra subscription term or credit. Included canvases and exclusive merch are pickup-only at events; nothing is mailed. Booklet and website recognition is optional.
Included 20%-off +1 tickets apply to discount-eligible event tickets and do not stack. Each included +1 pass must pair with the holder’s own season ticket at the same event, once per distinct event. The personal +1 benefit cannot be transferred, but an issued event ticket can be transferred. Included hackathon challenges are limited to one event, with the prize funded separately. The 3% Antarctica benefit and 10% merch benefit, when included, do not stack with other discounts. The pass itself and its personal benefits cannot be transferred.$terms$,$privacy$Account details are used to issue tickets and deliver pass benefits. Booklet and website recognition is optional. See /privacy for the site privacy policy.$privacy$,'267b0ebeb73fb1b4c2619ed183abe9df61df1a614e6615f3323936c9735c9328','2026-11-30T00:00:00Z');
UPDATE service_legal_current SET version='2027-season-pass-v2' WHERE product_code='seasonpass.2027';
