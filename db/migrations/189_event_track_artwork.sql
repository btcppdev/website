-- Artwork belongs to an event's track; shared catalog illustrations remain defaults.
ALTER TABLE event_tracks ADD COLUMN artwork_url text NOT NULL DEFAULT '';
