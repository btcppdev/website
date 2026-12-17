-- Historical event selections enabled both channels.
ALTER TABLE merch_product_events
    ADD COLUMN pickup_enabled boolean NOT NULL DEFAULT true,
    ADD COLUMN pos_enabled boolean NOT NULL DEFAULT true,
    ADD COLUMN pickup_limit integer NOT NULL DEFAULT 0 CHECK (pickup_limit >= 0),
    ADD COLUMN pickup_lead_days integer NOT NULL DEFAULT 0 CHECK (pickup_lead_days BETWEEN 0 AND 365),
    ADD CONSTRAINT merch_product_event_channel CHECK (pickup_enabled OR pos_enabled);

CREATE INDEX shop_pickup_product_event_idx ON shop_order_items (product_id, pickup_conference_id)
    WHERE fulfillment_method = 'event_pickup';

-- A reservation uses capacity immediately. Collection doesn't reopen a slot.
CREATE VIEW merch_event_pickup_availability AS
SELECT pe.*,
    CASE WHEN pe.pickup_lead_days > 0
         THEN c.start_date - pe.pickup_lead_days * interval '24 hours' END AS cutoff,
    COALESCE((
        SELECT sum(i.quantity - i.refunded_quantity)
        FROM shop_order_items i
        WHERE i.product_id = pe.product_id AND i.pickup_conference_id = pe.conference_id
          AND i.fulfillment_method = 'event_pickup' AND i.status NOT IN ('cancelled', 'refunded')
    ), 0) AS reserved
FROM merch_product_events pe JOIN conferences c ON c.id = pe.conference_id;
