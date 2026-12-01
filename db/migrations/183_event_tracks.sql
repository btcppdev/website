-- Reusable themes, with programming and sponsorship managed per event.
CREATE TABLE tracks (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 slug text NOT NULL UNIQUE CHECK (slug ~ '^[a-z0-9]+(-[a-z0-9]+)*$'),
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
 description text NOT NULL DEFAULT '',
 color text NOT NULL DEFAULT '#DB7900' CHECK (color ~ '^#[0-9a-fA-F]{6}$'),
 created_at timestamptz NOT NULL DEFAULT now()
);
CREATE UNIQUE INDEX tracks_name_idx ON tracks(lower(name));
INSERT INTO tracks(slug,name,description,color) VALUES
 ('quantum','Quantum','Preparing bitcoin for a post-quantum world.','#7656A6'),
 ('open-intelligence','Open intelligence','Open tools, research, and intelligence for bitcoin builders.','#307B77'),
 ('mining','Mining','The systems and economics that secure bitcoin.','#A76B19'),
 ('payments','Payments','Building better ways to send and receive bitcoin.','#DB7900'),
 ('programmability','Programmability','Expanding what developers can build on bitcoin.','#5268A4');
CREATE TABLE event_tracks (
 id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
 conference_id uuid NOT NULL REFERENCES conferences(id) ON DELETE CASCADE,
 track_id uuid NOT NULL REFERENCES tracks(id),
 name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 120),
 description text NOT NULL DEFAULT '' CHECK (char_length(description)<=4000),
 color text NOT NULL CHECK (color ~ '^#[0-9a-fA-F]{6}$'),
 sort_order integer NOT NULL DEFAULT 0,
 status text NOT NULL DEFAULT 'draft' CHECK (status IN ('draft','published','archived')),
 sponsorship_id uuid,
 sponsor_availability text NOT NULL DEFAULT 'open' CHECK (sponsor_availability IN ('open','reserved','closed')),
 revision bigint NOT NULL DEFAULT 1,
 created_at timestamptz NOT NULL DEFAULT now(),
 UNIQUE(conference_id,track_id),
 UNIQUE(id,conference_id),
 FOREIGN KEY(sponsorship_id,conference_id) REFERENCES sponsorships_conferences(sponsorship_id,conference_id)
);
ALTER TABLE event_team_members ADD CONSTRAINT event_team_members_id_conference_unique UNIQUE(id,conference_id);
CREATE TABLE event_track_members (
 event_track_id uuid NOT NULL,
 conference_id uuid NOT NULL,
 member_id uuid NOT NULL,
 is_lead boolean NOT NULL DEFAULT false,
 PRIMARY KEY(event_track_id,member_id),
 FOREIGN KEY(event_track_id,conference_id) REFERENCES event_tracks(id,conference_id) ON DELETE CASCADE,
 FOREIGN KEY(member_id,conference_id) REFERENCES event_team_members(id,conference_id) ON DELETE CASCADE
);
ALTER TABLE proposals ADD COLUMN event_track_id uuid,
 ADD CONSTRAINT proposals_event_track_fk FOREIGN KEY(event_track_id,conference_id) REFERENCES event_tracks(id,conference_id);
ALTER TABLE awards ADD COLUMN event_track_id uuid REFERENCES event_tracks(id);
ALTER TABLE sponsor_award_proposals ADD COLUMN event_track_id uuid,
 ADD CONSTRAINT sponsor_proposals_event_track_fk FOREIGN KEY(event_track_id,conference_id) REFERENCES event_tracks(id,conference_id);
CREATE INDEX proposals_track_idx ON proposals(event_track_id) WHERE event_track_id IS NOT NULL;
CREATE INDEX awards_track_idx ON awards(event_track_id) WHERE event_track_id IS NOT NULL;

-- A challenge must belong to a track in its competition's own conference.
CREATE FUNCTION enforce_award_event_track() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.event_track_id IS NOT NULL AND NOT EXISTS (
  SELECT 1 FROM event_tracks t JOIN competitions c ON c.conference_id=t.conference_id
  WHERE t.id=NEW.event_track_id AND c.id=NEW.competition_id
 ) THEN RAISE EXCEPTION 'Challenge track must belong to this event' USING ERRCODE='23514'; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER awards_event_track_check BEFORE INSERT OR UPDATE OF event_track_id,competition_id ON awards
 FOR EACH ROW EXECUTE FUNCTION enforce_award_event_track();
-- Approval and subsequent sponsor edits retain the selected track atomically.
CREATE FUNCTION sync_sponsor_challenge_track() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
 IF NEW.award_id IS NOT NULL THEN UPDATE awards SET event_track_id=NEW.event_track_id WHERE id=NEW.award_id; END IF;
 RETURN NEW;
END $$;
CREATE TRIGGER sponsor_challenge_track_sync AFTER INSERT OR UPDATE OF event_track_id,award_id ON sponsor_award_proposals
 FOR EACH ROW EXECUTE FUNCTION sync_sponsor_challenge_track();

-- Preserve existing committee labels as real event tracks. Matching is exact
-- after trimming/case normalization; do not reinterpret combined labels.
INSERT INTO tracks(slug,name)
 SELECT 'committee-'||md5(lower(trim(track))),min(trim(track)) FROM event_team_members
 WHERE role='steering' AND trim(track)<>'' GROUP BY lower(trim(track))
 ON CONFLICT (lower(name)) DO NOTHING;
INSERT INTO event_tracks(conference_id,track_id,name,description,color,status,sponsor_availability)
 SELECT DISTINCT m.conference_id,t.id,t.name,t.description,t.color,'published','closed'
 FROM event_team_members m JOIN tracks t ON lower(t.name)=lower(trim(m.track))
 WHERE m.role='steering' AND trim(m.track)<>'' ON CONFLICT DO NOTHING;
INSERT INTO event_track_members(event_track_id,conference_id,member_id)
 SELECT e.id,m.conference_id,m.id FROM event_team_members m
 JOIN tracks t ON lower(t.name)=lower(trim(m.track))
 JOIN event_tracks e ON e.track_id=t.id AND e.conference_id=m.conference_id
 WHERE m.role='steering' AND trim(m.track)<>'' ON CONFLICT DO NOTHING;
