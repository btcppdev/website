-- Allow a fresh consent to include writing drafts. Existing grants are unchanged.
UPDATE oauth_clients
SET allowed_scopes = array_append(allowed_scopes, 'insider:write')
WHERE client_id = 'btcpp_notedita'
  AND NOT ('insider:write' = ANY(allowed_scopes));
