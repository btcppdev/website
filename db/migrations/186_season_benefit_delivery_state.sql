-- Remember the last acknowledged Insider state so revocations are delivered too.
ALTER TABLE season_benefit_deliveries ADD COLUMN insider_active boolean;
UPDATE season_benefit_deliveries SET insider_active=true WHERE insider_delivered_at IS NOT NULL;
