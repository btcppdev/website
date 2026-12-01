-- Once a pass or any purchase funding it is revoked, issued admission must not
-- remain usable. Previously transferred tickets follow their current registration.
CREATE FUNCTION revoke_season_pass_tickets() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL THEN
  UPDATE registrations SET revoked=true WHERE id IN (
   SELECT registration_id FROM season_ticket_credits WHERE pass_id=NEW.id
   UNION SELECT registration_id FROM season_guest_tickets WHERE pass_id=NEW.id
  );
 END IF;
 RETURN NEW;
END;
$$;
CREATE TRIGGER season_pass_revoke_tickets AFTER UPDATE OF revoked_at ON season_passes
FOR EACH ROW EXECUTE FUNCTION revoke_season_pass_tickets();
CREATE FUNCTION revoke_unpaid_season_pass() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF OLD.status='paid' AND NEW.status<>'paid' THEN
  UPDATE season_passes SET revoked_at=coalesce(revoked_at,now())
  WHERE source_order_id=NEW.id OR id IN(SELECT pass_id FROM season_pass_purchases WHERE order_id=NEW.id);
 END IF;
 RETURN NEW;
END;
$$;
CREATE TRIGGER season_pass_order_revoke AFTER UPDATE OF status ON shop_orders
FOR EACH ROW EXECUTE FUNCTION revoke_unpaid_season_pass();
