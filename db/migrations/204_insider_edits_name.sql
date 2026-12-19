-- Keep the existing client and all of its grants when renaming the Android app.
UPDATE oauth_clients
SET name = 'Insider Edits'
WHERE client_id = 'btcpp_notedita';
