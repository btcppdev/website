-- Leave earlier installations and their grants intact while users sync their work.
INSERT INTO oauth_clients (client_id, name, redirect_uris, allowed_scopes, token_endpoint_auth_method, device_authorization_enabled)
VALUES ('btcpp_insider_edits', 'Insider Edits', ARRAY['dev.btcpp.insideredits://oauth/callback'],
        ARRAY['insider:read','insider:review','insider:write','offline_access'], 'none', true);
