-- Keep the event IDs and their related records; only the URL slug changes.
-- Explicit artwork URLs retain their existing static paths.
DO $$
DECLARE
  rename record;
  event_id uuid;
BEGIN
  FOR rename IN SELECT * FROM (VALUES
    ('floripa27', 'latam27'),
    ('nashville27', 'usa27'),
    ('nairobi27', 'africa27'),
    ('thailand27', 'asia27')
  ) AS names(old_tag, new_tag)
  LOOP
    SELECT id INTO event_id FROM conferences WHERE tag=rename.old_tag FOR UPDATE;
    IF NOT FOUND THEN
      CONTINUE;
    END IF;
    IF EXISTS(SELECT 1 FROM conferences WHERE tag=rename.new_tag) THEN
      RAISE EXCEPTION 'Cannot rename %: % already exists', rename.old_tag, rename.new_tag;
    END IF;

    UPDATE conferences SET tag=rename.new_tag WHERE id=event_id;

    INSERT INTO people_roles(person_id,scope,position)
      SELECT person_id,rename.new_tag,position FROM people_roles WHERE scope=rename.old_tag
      ON CONFLICT DO NOTHING;
    DELETE FROM people_roles WHERE scope=rename.old_tag;

    UPDATE publishing_deliveries SET conference_tag=rename.new_tag WHERE conference_tag=rename.old_tag;
    UPDATE publishing_external SET conference_tag=rename.new_tag WHERE conference_tag=rename.old_tag;
  END LOOP;
END $$;
