-- Device codes are opt-in. Existing clients retain their current grant types.
ALTER TABLE oauth_clients ADD COLUMN device_authorization_enabled boolean NOT NULL DEFAULT false;

INSERT INTO oauth_clients (client_id, name, redirect_uris, allowed_scopes, token_endpoint_auth_method, device_authorization_enabled)
VALUES ('btcpp_notedita', 'Notedita', ARRAY['dev.btcpp.notedita://oauth/callback'],
        ARRAY['insider:read','insider:review','offline_access'], 'none', true);

CREATE TABLE oauth_device_grants (
    device_hash bytea PRIMARY KEY CHECK (octet_length(device_hash) = 32),
    user_hash bytea NOT NULL UNIQUE CHECK (octet_length(user_hash) = 32),
    client_id uuid NOT NULL REFERENCES oauth_clients(id) ON DELETE CASCADE,
    scopes text[] NOT NULL CHECK (cardinality(scopes) > 0),
    status text NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','approved','denied')),
    person_id uuid,
    expires_at timestamptz NOT NULL,
    next_poll_at timestamptz NOT NULL,
    poll_seconds integer NOT NULL CHECK (poll_seconds > 0),
    CHECK ((status = 'approved') = (person_id IS NOT NULL)),
    FOREIGN KEY (person_id, client_id) REFERENCES oauth_consents(person_id, client_id) ON DELETE CASCADE
);
CREATE INDEX oauth_device_grants_expiry_idx ON oauth_device_grants(expires_at);
CREATE INDEX oauth_device_grants_client_idx ON oauth_device_grants(client_id, person_id);
