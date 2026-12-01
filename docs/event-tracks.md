# Event tracks

Tracks are optional. Events start without tracks and can be saved and published
without adding any. Event administrators can skip the **Tracks (optional)** step
or choose **Add a track** at `/{event}/admin/setup?step=tracks` at any time.
Events without tracks have no public track section or empty track selectors;
track listing pages only become available once a track is published.

Event administrators manage tracks at `/{event}/admin/setup?step=tracks`.
Choose a reusable theme or create one, then set its event-specific description,
color, display order, steering members, and sponsorship. A committee member may
join several tracks and be marked as a lead. Organization affiliations still come
from active organization memberships, independently of sponsorship.

Tracks start as drafts. Published tracks appear on the conference page and at
`/{event}/tracks/{slug}`. Archiving preserves public history but closes sponsorship
inquiries and prevents new content assignments. Draft events and draft tracks do
not have public track pages. Changing one event's track does not change other events.

## Sessions and challenges

Sessions and hackathon challenges each have one optional primary track. Assign
them in bulk in the Tracks step, or use the selectors in proposal review/editing
and hackathon prize editing. Sponsors can select published tracks when submitting
or editing a challenge through their existing dashboard. Approval preserves the
assignment; tracks do not change challenge approval or prize eligibility.

The public agenda and hackathon award list can filter by track. The admin calendar
highlights matching sessions while keeping other sessions visible for scheduling
conflicts. Track labels remain attached to the recording/watch page. Track pages
show the committee, public sessions, and published challenges.

## Sponsorship

Each event track can link to one existing sponsorship agreement covering that
event. Its organization and logo appear as **Track sponsor** when the agreement is
committed or paid. This is separate from sponsoring an individual hackathon prize.

- **Open:** displays “Looking for a sponsor” and “Sponsor this track →” when no
  agreement is assigned.
- **Reserved:** hides the inquiry invitation. Assigning an unconfirmed agreement
  also shows this state without exposing the prospective sponsor's name.
- **Closed:** no public invitation. Ended events and archived tracks also close it.

Inquiries use `/sponsor?event={event}&track={slug}`. The existing form preselects
the event and track sponsorship, and offers this-event or annual-series interest.
The existing email flow sends context to `sponsor@btcpp.dev` and a copy to the
submitter. It is an inquiry, not a reservation or automatic sponsorship purchase.
Availability is checked again at submission.

“Sponsor this track across events” applies one existing agreement to selected
events it covers. The administrator must have access to every selected event.
Existing programming is preserved, different sponsors are not overwritten, and
new event tracks stay in draft. The assignment is atomic across the batch.

## Data and validation

Migration 183 creates reusable `tracks`, `event_tracks`, and
`event_track_members`. Existing steering committee text labels become event
tracks, with sponsorship closed by default. Sessions use `proposals.event_track_id`;
challenges use `awards.event_track_id`, synchronized from approved sponsor proposals.
Database constraints reject cross-event associations. Revision checks prevent
stale track editor saves from replacing newer changes. Writes require event admin
access and CSRF validation; event staff and committee members retain read access.

There is no hard-delete UI: use draft to hide a track or archive to retain its
history. Detach its sponsorship before removing that agreement's event association.

## Local verification

Use a disposable, migrated PostgreSQL database with mail and publishing disabled.
`go run ./cmd/dev-seed`, then `go run ./cmd/dev-tracks` adds examples to `dev26`.
The tracks helper requires a loopback database whose name ends in `_dev` and
`PROD=false`; it moves the example event and sessions into the future.

Review `/dev26#tracks`, `/dev26/tracks`, `/dev26/tracks/payments`, and
`/dev26/admin/setup?step=tracks`. Use `cmd/dev-login` for the seeded admin account.

Run `go test ./...`. With `DATABASE_URL` pointing at the disposable database,
run `BTCPP_POSTGRES_SMOKE=1 go test ./external/getters -run TestEventTracks`
and `BTCPP_EVENT_WIZARD_TEST=1 go test ./internal/handlers -run TestEventTrack`.

## Track illustrations

The five built-in track illustrations in `static/img/tracks/` are vector paths
extracted from slide 10 of `2027-bitcoinpp-sponsor-deck-10-20-40-4.pdf`. They
retain the deck colors and contain only the illustrations, with no slide text
or prices. `EventTrack.Artwork` maps the reusable slug to its SVG and palette.
Event cards and track landing pages share these assets; custom tracks without
matching artwork retain their color and text layout.


Event administrators can upload a per-event illustration in **Tracks → Artwork**
(SVG, PNG, or JPEG, up to 10 MB), choose **Use Security illustration**, or restore
**Use default artwork**. Uploads are staged in Spaces and previewed immediately;
**Save track** applies artwork and other edits together. The same image appears
on conference track cards, the track directory, and the track landing page.
Renaming a track does not change its illustration automatically. Overrides affect
only that event, leaving the shared catalog and other events unchanged. SVGs must
be self-contained plain vectors, without scripts, embedded images, or CSS styles.
Migration 189 adds `event_tracks.artwork_url`. Omitting this field in older API
clients preserves an override; saving an empty string restores the shared default.
The Security illustration is an original companion SVG using the deck palette.
