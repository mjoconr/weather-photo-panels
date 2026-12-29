# galah

Backend for a family photo frame (10.1" Guition `JC8012P4A1`, ESP32-P4, 800x1280 portrait).

* Listens (read-only) to the family WhatsApp group(s) you tick in `/admin` using your own WhatsApp account as a linked device.
* Saves the originals, renders each photo to an **800x1280 baseline JPEG**, and serves a tiny bearer-token JSON API for the frame.
* Lets you hide/restore photos, upload photos by hand, and tune the frame (night blackout, slide time) from a private `/admin` page.

Runs as one static, pure-Go binary (`CGO_ENABLED=0`): `modernc.org/sqlite` for both its own database and WhatsApp's session store.
Reference deployment: `galah.example.com` (a Debian 13 amd64 VM), data in `/var/lib/galah`, Caddy in front.

## Architecture

```
WhatsApp group(s) ──► internal/whatsapp ──┐   (whatsmeow linked device, read-only)
/admin manual upload ─────────────────────┼─► internal/photos (decode, EXIF orient, render 800x1280, thumb)
                                          │         │
                                          ▼         ▼
                                  /var/lib/galah/{originals,rendered,thumbs}/<id>.*
                                  /var/lib/galah/galah.db      (settings, watched_groups, photos)
                                  /var/lib/galah/whatsapp.db   (whatsmeow session store)

ESP32-P4 frame ──HTTPS──► Caddy ──► 127.0.0.1:8080 internal/web
                           └─ /admin* only from home LAN / VPN (remote_ip)
```

| Package | Job |
|---|---|
| `cmd/galah` | wiring, signal handling |
| `internal/config` | environment config |
| `internal/store` | SQLite metadata (WAL, foreign keys) |
| `internal/photos` | decode (JPEG/PNG/WebP, HEIC/HEIF in pure Go), EXIF 1-8, framing, JPEG encode, ingest + dedupe |
| `internal/whatsapp` | whatsmeow client, QR pairing, group list, message filter, history backfill |
| `internal/web` | feed API + `/admin` UI (embedded `html/template`, no CDN) |

### Photo rendering

* Stored: `originals/<id>.<ext>` (raw bytes untouched), `rendered/<id>.jpg` (800x1280, quality 88), `thumbs/<id>.jpg` (240x384, quality 80).
* **Baseline JPEG only.** Go's encoder never writes progressive JPEGs, which is what the ESP32-P4 hardware decoder needs (tests assert SOF0 and no SOF2). Chroma is 4:2:0.
* EXIF orientation 1-8 is applied first.
* Upright portrait photos with aspect between 0.52 and 0.78 (e.g. 3:4, 9:16) fill the frame (CatmullRom); if height must be trimmed, 75% of the trim comes off the bottom so heads aren't clipped.
* Everything else (landscape, square, panoramas) is drawn **uncropped** and centred over a heavily blurred, darkened copy of itself, with a soft shadow.
* HEIC/HEIF (manual uploads from an iPhone or Apple Photos): decoded in-process by the pure-Go decoder `github.com/gen2brain/h265/heic`, so no package is needed on the server and the static binary stays static. HEIF rotation/mirror transforms are applied, and EXIF orientation only when the file has no transform of its own (Apple writes both). If the pure-Go decoder refuses a file, galah falls back to `heif-convert` when it is installed (`apt install libheif-examples`); that is optional. Originals are kept as `.heic`. WhatsApp always delivers JPEG.

### WhatsApp: what "read-only" means here

* galah never sends a message, never calls `MarkRead`, and never calls `SendPresence`, so it doesn't make the account appear online and whatsmeow keeps its "inactive" receipts. A unit test greps the package for those calls.
* DMs, status, view-once media, edits, stickers, videos, and every group not ticked in `/admin` are dropped **before** any media is downloaded.
* Forwarded images (`IsForwarded` or `ForwardingScore > 0`) are skipped unless that group's **Include forwarded** switch is on (Groups page).
* Dedupe: by (group, message id) before download and by SHA-256 of the original after.
* New messages are ingested as they arrive. Photos posted *before* pairing come from WhatsApp's history sync, see [History backfill](#history-backfill).
* Unavoidable protocol housekeeping still happens (delivery acks for received messages, history-sync receipt, keep-alives). A linked device is dropped by WhatsApp if the main phone is not online for ~14 days.
* "Unlink" on an account in `/admin` calls Logout for that account only, which removes galah from its *Linked devices* and wipes that session. To just stop listening to an account, disable it or stop the service.

### History backfill

When a device is linked, WhatsApp pushes some chat history to it (a `HistorySync` event). galah uses it to pick up photos that were posted before pairing:

1. **Ask for as much as possible.** Before pairing, galah sets whatsmeow's device props to request a full sync (`RequireFullSync`, a 10-year / 10 GB full-sync limit, no per-chat message cap, desktop-class platform type). **WhatsApp decides how much it actually sends**: it is often only a few months, and it can be less than requested. Only history that arrives right after pairing is used; galah never asks the phone for more.
2. **Capture, every sync type.** Each `HistorySync` (initial bootstrap, recent, full, on-demand, ...) is parsed with `ParseWebMessage`. Only **group** conversations are looked at, and only images pass the same filters as live ingest: no stickers or text (videos take the separate [video archive](#video-archive) path), no view-once, no edits, no forwards (unless the group's "Include forwarded" is on), nothing over 40 MB. No media is downloaded at this point.
3. **Park it durably.** History arrives before any group is ticked, so each candidate is stored in the `pending_media` table of `galah.db` (group, message id, sender, original timestamp and the few fields needed to download the image: direct path, media key, file hashes, length, mimetype). Nothing is dropped for being in an unticked group.
4. **Import when ticked.** When a group is saved ticked in `/admin`, and on startup and every reconnect for groups that are already ticked, its pending photos are downloaded **oldest first** through the normal ingest path (EXIF/orientation, render, thumbnails, dedupe by message id and by SHA-256 of the bytes, so nothing doubles up with photos that arrived live).
5. **Expired media is skipped, not chased.** Old media is often gone from WhatsApp's servers. A 404/410 (also 403, or a missing URL/bad hash) is a permanent skip: the row is counted as *unavailable* and never retried. Other failures (network trouble) are retried on later runs, at most 5 attempts per photo; a dropped connection does not use up attempts. galah does **not** send media-retry receipts or any other message to get expired media re-uploaded, so it stays strictly read-only.
6. **Purge.** Pending rows of groups that are still unticked 30 days after they were captured are deleted. Finished rows are kept (without their media key) so the counts stay visible.

`/admin` shows `History backfill: N pending · N imported · N unavailable` under each group (plus *already had* for photos that were duplicates of ones ingested live). Groups that appear only in the history sync are listed too, so they can be ticked.

**Re-pair procedure** (to get the history for the first time, or to try again, since WhatsApp only sends history when a device is linked):

1. In `/admin` -> WhatsApp accounts click **Unlink** on the account. This removes galah from that account's *Linked devices* and wipes its session. Photos already stored stay.
2. Click **Start pairing** and scan the QR code (WhatsApp → Settings → Linked devices → Link a device). History starts arriving within a minute or two; the *pending* counts appear next to the groups.
3. Tick the groups you want and **Save groups**. The backfill starts straight away and runs in the background, oldest photos first; refresh `/admin` to watch the counts move.

Messages already in `pending_media` survive unlinking, so re-pairing does not lose parked photos (re-captured messages are ignored as duplicates).

### Which WhatsApp pairing galah connects as

## Several WhatsApp accounts

galah can link more than one WhatsApp account (phone number). **/admin -> WhatsApp accounts** lists them with their state and last connection time, and lets you **Pair new account** (scan the QR code with that phone; accounts already linked are not touched), rename (label), disable/enable and unlink each one. Unlinking keeps the account's group settings, so pairing the same phone again restores them.

* Each account is one row in the `accounts` table of `galah.db`, naming the one whatsmeow device row it connects as. Every account connects, reconnects and fails on its own.
* If WhatsApp logs one account out (401 / LoggedOut), only that account is marked `logged_out` and its device row is removed. The other accounts keep running, and there is no fallback to other stored device rows.
* The session store can also hold stale rows, for example an older pairing of the same phone that was removed on the phone while galah was stopped. galah never logs in as a device row that no account names, so such rows cannot cause a 401; they are left untouched.
* **Upgrade:** on the first start with an empty `accounts` table, the newest stored pairing becomes the first account, and the existing group settings move to it unchanged.
* **Groups are per account.** A group's tick and *Include forwarded* setting belong to one (account, group). `/admin/groups` shows the account on each row and can filter by account. A live message or history sync is only processed if the account that received it has ticked that group. If two accounts see the same group, the usual duplicate checks (chat + message id, file hash, SHA-256, perceptual hash) store each photo once. Photos, history candidates and not-downloaded records remember which account saw them.
* **Warnings.** WhatsApp logs out a linked device when its phone stays offline for about 14 days. The accounts page and `/healthz` warn when an account is logged out, or has not connected for more than 10 days.
* Every account stays read-only: no sending, no read receipts, no media-retry receipts.

## Health endpoint

`GET /healthz` is for a monitor running **on the same machine**. By default it is local-only: a direct request from loopback is answered without a token. Any other caller must send `Authorization: Bearer <GALAH_HEALTH_TOKEN>`, and is refused with 401 if no token is configured. A request forwarded by a reverse proxy (it carries `X-Forwarded-For`, `X-Real-IP` or `Forwarded`) never counts as local. Do not publish `/healthz` through Caddy.

```sh
curl -fsS http://127.0.0.1:8080/healthz
# only if GALAH_HEALTH_TOKEN is set, from elsewhere:
curl -fsS -H "Authorization: Bearer $GALAH_HEALTH_TOKEN" http://127.0.0.1:8080/healthz
```

```json
{
  "ok": false,
  "version": "v1.2.3",
  "uptime_seconds": 3600,
  "accounts": [
    {"label": "Home", "status": "connected", "last_connected_at": "2026-12-15T01:00:00Z", "warning": false},
    {"label": "Account 2", "status": "logged_out", "last_connected_at": null, "warning": true}
  ],
  "last_ingest_at": "2026-12-14T22:10:03Z",
  "failed_downloads_24h": 0,
  "disk_free_bytes": 12345678901
}
```

`ok` is false when any account has a warning (logged out, or more than 10 days without connecting) or the data directory has less than 1 GiB free. `failed_downloads_24h` counts not-downloaded records whose reason is a download failure (expired, download error, gave up, could not be stored, unavailable) whose download first failed in the last 24 hours. The time of the first failure is kept, so old records that are touched again (history syncs, requeues, migrations) or fail again after a requeue are not counted again. Times are RFC 3339 in UTC. The HTTP status is 200 whenever the report is returned; use `ok`. `GET /livez` always answers `{"ok":true}`.

## Forwarded photos and videos per group

Whether forwarded photos and videos are kept is set **per group**: each group on the Groups page has an **Include forwarded** switch (saved with "Save groups"). On the first start after upgrading, every existing group takes the value of the old global "Skip forwarded" setting, so nothing changes on deploy. The old global setting stays in the database only as the default for a group that has no setting of its own yet; Feed settings shows it as "Include forwarded photos and videos by default for newly ticked groups".

When a group's switch is turned on, that group's open "forwarded" records in the not-downloaded list that still have download fields are queued again: photos go back to the history backfill queue and videos to the archive queue, and the normal workers download them. The save message says how many were queued. Forwarded messages skipped before the not-downloaded log existed were not recorded, so they cannot be recovered this way.

A re-queued or retried item that turns out to be a copy of a file galah already holds (a duplicate photo, or a video with the same WhatsApp file hash, live photo motion parts included) is resolved as **Already saved (duplicate)** instead of staying in the not-downloaded list. On every start galah also resolves open records whose message has since been stored or found to be a duplicate. The not-downloaded page shows only unresolved items by default; the *Show* filter can list the resolved ones.

## Video archive

Videos posted in ticked groups are **kept on disk as originals** (not shown on feeds yet). They are captured the same two ways as photos (live, and from history sync, where unticked groups' videos are parked until the group is ticked) and downloaded once from WhatsApp's media servers: nothing is sent, nothing is marked read, and no media-retry request is ever made. No ffmpeg is needed.

* **Where.** `<GALAH_DATA_DIR>/videos/<sha256 of the file>.<ext>` (for example `/var/lib/galah/videos/`). Identical bytes share one file.
* **What is recorded.** The `video_archive` table holds, per video: chat, message id, sender (JID and name), time sent, caption, WhatsApp's file hash, size, mimetype, duration, size in pixels, the message's JPEG thumbnail, the stored file name and its SHA-256, and a status (`pending`, `archived`, `duplicate`, `oversize`, `unavailable`).
* **Dedupe.** One row per chat + message id, and a video whose WhatsApp file hash is already archived (a forward) is marked `duplicate` without a second download.
* **Limits.** Videos over 300 MB are logged and skipped (`oversize`). A download is also postponed (not failed) when less than the video's size plus 1 GiB would remain free on the disk. View-once videos are never kept, and forwarded videos follow the group's "Include forwarded" switch like photos do.
* **Retries.** Transient failures retry with backoff (2 min, 8 min, 32 min, about 2 h, then every 6 h) up to 8 attempts; being offline costs nothing. Media that WhatsApp no longer serves (HTTP 404/410/403) is final: the log says *media expired*, the row becomes `unavailable`, and it cannot be recovered without the phone, which galah never asks.
* **Old history.** Only history received **after** this feature exists carries videos into the archive: earlier syncs were processed once and their video messages (with their download keys) were not kept. Re-pairing (see below) makes WhatsApp send history again, and any video in it is captured.

`/admin` shows `Video archive: N saved · N waiting · N too big · N expired` under each group.

### Groups page counts

Every group on `/admin/groups` shows, with zeros rather than blanks: photos stored from that chat (live and backfilled), how many of them are hidden, duplicates (extra messages from the chat that matched a photo already held), the time of the last photo, the video archive line, the live photo line, the history backfill line, and a link "N not downloaded". Earlier versions only printed the backfill and video lines, and only when that chat had rows there, so a group whose photos all arrived live showed nothing.

### Not downloaded

Every image, video or sticker message in a ticked chat that galah saw but did not store is recorded in the `skipped_media` table: chat, message id, sender, time, media type, reason (view-once, forwarded, oversize, sticker, expired 404/410/403, download error, could not be stored, gave up after retries, unavailable), attempt count, last error, where it was seen (live, history, backfill, archive) and, except for view-once media, the slim message with the download fields (direct path, media key, file hashes, size). View-once media is recorded as metadata only and is never downloaded.

* **View.** `/admin/not-downloaded` lists them, filterable by group, reason and state, and is linked from each group and from the bottom of the groups page.
* **Export.** CSV or JSON (`/admin/not-downloaded/export`), including the download fields as hex.
* **Retry.** Select rows and press "Retry download of selected". galah tries the normal download from WhatsApp's media servers again, using the stored download fields. Recovered images become photos, recovered videos go to the video archive, and the record is marked recovered. Stickers, view-once media, records without download fields and chats that are not ticked are not retried. It never asks the phone to re-upload media, so media that WhatsApp has expired usually fails again.
* **Older records.** On the first start, rows that earlier versions had marked unavailable or skipped in the history backfill, and unavailable or oversize videos, are copied into this list. Those versions deleted the download fields when a row finished, so the copies have metadata only and cannot be retried. Messages that were skipped before this version and never recorded anywhere (for example forwarded or view-once messages, stickers, and live download errors) cannot be reconstructed.

### Live photos (motion photos)

A WhatsApp live photo arrives as two messages: the still, an ordinary image message, and the motion part, a separate message wrapped in `associatedChildMessage` whose association type is `MOTION_PHOTO` and whose parent key is the still's message id. The still is stored as a normal photo. galah unwraps the motion part and archives it like a video, marked as a live photo and linked to the still's message id (`video_archive.live_photo`, `parent_msg_id`). It is not played on feeds. The groups page shows "Live photos: N motion part(s) saved ...", and motion parts that were not stored appear in "Not downloaded" with type "live photo". Other uses of the same wrapper, such as HD dual-upload copies, are ignored as before.

## Feeds: one server, several photo feeds

Every feed has its **own bearer token** and its **own choice of photos**, set in **/admin -> Feeds**:

* **Token**: generated per feed, shown (and copyable) on the feed's page, regenerable at any time (the old token stops working at once). A feed only ever sees the photos its rule selects: `photos.json` lists only those, and `/api/v1/photos/{id}.jpg` answers `404` for any other photo.
* **Rule**: *All ticked groups (including ones added later)* (default for the first feed) **or** a hand-picked list of chats, optionally narrowed to certain senders (the list offers the senders seen in ticked groups, with photo counts; no sender ticked = everyone), plus *Manual uploads* on/off.
* **Per-photo overrides**: in the photo dialog, tick or untick a feed to force a photo *always shown* or *never shown* on it (stored only when it differs from what the rule gives). Uploads can be assigned to feeds on the Upload page.
* **Hide** is global: a hidden photo is on no feed. **Restore** brings it back to every feed whose rule matches.
* A photo qualifies for a feed if **any** of its sources (see below) matches the rule, so the same picture posted in two groups reaches a feed that ticks either group.
* **Upgrading is invisible to existing firmware.** On first start the single pre-existing device token becomes the first feed ("Main feed": all ticked groups + uploads, everyone), so it keeps working with exactly the photos it had. The token is also mirrored into `settings.device_token`, so an older galah binary pointed at the same database still works (you can roll back to an older binary without touching the data); the new tables and columns are ignored by it, and photos it ingests meanwhile get their source rebuilt and are fingerprinted the next time the new binary starts.

## Sources and duplicates

**Sources.** Every photo records where it came from in `photo_sources`: the source chat's JID and type (`group` today; `direct` is reserved), the chat name at the time, the sender's JID and push name, the WhatsApp message id, **which linked WhatsApp account received it**, WhatsApp's file hash, and the timestamps. Manual uploads have a source of type `upload`. Backfilled and live photos are recorded the same way, and photos from before this feature get one reconstructed source from the columns they already had. A photo can have several sources (the same picture posted in two groups, forwarded, or re-sent).

**Exact duplicates** (never stored twice, whichever linked account saw them): the same chat + WhatsApp message id; the same WhatsApp `fileSHA256` (checked **before downloading**, so a forward costs nothing); the same SHA-256 of the original bytes. When the same picture arrives again from a different message or group, the new message is recorded as an *extra source* of the photo already held (and counts for every feed that selects that chat/sender).
Pairing galah to a different WhatsApp account later (for example moving from your phone to your mother's) therefore does not re-import anything already held: the history of the new account is matched by chat + message id.

**Near duplicates.** Each photo is fingerprinted with a 64-bit perceptual hash (pure Go, no CGO): the image is decoded, EXIF-orientated, averaged down to a 32x32 luma grid, and the 8x8 lowest DCT frequencies are thresholded at their median. A mean-colour check guards the one case the hash cannot tell apart (flat images of different colours). Hamming distance between hashes:

| distance | meaning | what happens |
|---|---|---|
| 0-4 | the same picture (re-encoded, resized, WhatsApp recompression) | not stored again; recorded as an extra source of the existing photo |
| 5-10 | looks alike (a burst, a retake) | imported and flagged **possible duplicate**; both kept until you decide |
| >10 | different | imported normally |

In tests, the same picture at JPEG quality 20-95 and widths 320-1600 stays within 2 bits, and unrelated photos are 22+ bits apart. The thresholds are the constants `DupDistance` and `PossibleDistance` in `internal/photos/phash.go`.
**Duplicates** in /admin lists possible duplicates side by side: *Keep both*, or *Merge* (one is hidden, its sources are copied onto the one you keep, so feeds that matched either still show it; Restore from Hidden photos undoes it). The photo dialog lists every source of a photo. Photos stored before this feature are fingerprinted once, in the background, at startup (oldest first, one at a time, never blocking requests) and any look-alikes among them are flagged for review; nothing is merged or hidden automatically.

**Future work: direct chats.** The source model is already generic (chat JID + chat type, feeds select by source chat), so direct chats could be ticked per feed later without a schema change. Ingest is **not** implemented: galah still reads only ticked **groups** and ignores DMs.

## The admin UI

Server-rendered pages with a fixed sidebar (a top menu on phones): **Photos** (landing page: thumbnail grid first, filter by feed / group / sender), **Feeds**, **Duplicates**, **WhatsApp accounts**, **Groups**, **Upload**, **Feed settings**, **Hidden photos**.
Built so nothing jumps: thumbnails sit in fixed-aspect boxes (lazy-loaded), Hide/Restore are `fetch()` POSTs that fade the card out and let the others reflow with the scroll position held (a non-blocking toast offers Undo), and "Load more" appends without moving anything. Clicking a photo opens a native `<dialog>` lightbox over the grid (Esc / backdrop / X to close, arrow keys or buttons for previous/next, Hide/Restore, per-feed switches and the photo's sources); the grid is exactly where you left it. Everything also works without JavaScript (plain form posts redirect back to the same view; photo links open the image). All assets are embedded; the Content-Security-Policy allows no inline script or style and no external origin; every POST still has to pass the Origin / Sec-Fetch-Site check.

**Weather tags.** The **Upload** page has optional *Weather condition* and *Time of day* dropdowns (default *(none)*: an ordinary family photo). A photo uploaded with either set goes to the **Weather library** (`/admin/weather`), not the family Photos page. On each Weather library card, compact condition and time-of-day dropdowns (preselected) and **Save** re-tag the photo (`POST /admin/weather/tags`, same Origin / Sec-Fetch-Site check as every admin POST); setting both to *(none)* clears the tags and the photo goes back to the family photos. Unknown values are refused. The **Feeds** list and each feed's page show how many weather-library photos that feed shows (for example *91 weather photos*), linking to `/admin/weather?feed=…`, so a weather feed that says "No groups" is not mistaken for an empty one.

**Photo labels and captions.** **Manage labels** on the **Photos** page adds reusable primary labels (for example a child's name), each with an optional birth date and a **Show on frame** switch, and shows how each label reads today. The **Label** filter narrows the grid to one label. In the photo viewer you can set a photo's **Primary label**, **Short description** (it replaces the WhatsApp or upload comment; clearing it hides a noisy comment, and **Use original comment** restores it), **Sender** (an override, useful for forwarded photos, which carry a **Forwarded** badge because WhatsApp does not pass on the original sender) and **Photo date**. These edits are kept when the same photo is ingested again. The frame caption is built as `<label> — <description>`, or just the label or the description when the other is empty. A label with a birth date adds the age on the photo's date: `<Name> newborn` on the day, `aged N days` up to 13 days, `aged N weeks` from 2 to 12 weeks (14 to 90 days), `aged N months` from 13 weeks until 24 completed months, then `aged N years`. A label with **Show on frame** off is only for organising and filtering. Uploads (web and phone links) and WhatsApp document photos use the EXIF `DateTimeOriginal` (with `OffsetTimeOriginal` when present) as the photo date when the file has one; otherwise uploads use the upload time and WhatsApp photos use the message time. Normal WhatsApp photos have their EXIF stripped, so their date is the message time unless you edit it.

## HTTP surface

| Route | Auth | Notes |
|---|---|---|
| `GET /` and anything unknown | none | `404`, `text/plain` |
| `GET /healthz` | loopback, or bearer `GALAH_HEALTH_TOKEN` | health report for monitoring **on the same machine** (see below) |
| `GET /livez` | none | `{"ok":true}`: the process is up |
| `GET /api/v1/photos.json` | bearer | feed contract below |
| `GET /api/v1/photos/{id}.jpg` | bearer | rendered 800x1280 JPEG |
| `/admin`, `/admin/*` | Caddy `remote_ip` | UI; POSTs also reject cross-site requests (Sec-Fetch-Site / Origin / Referer) |
| `/u/<token>` | secret link token | phone upload link for one feed (see below); public, upload-only |

`/admin` has no login of its own: **Caddy's IP allowlist is the gate** (see `deploy/Caddyfile.snippet`), the app binds to loopback only.

## Phone upload links

Each feed's page (**/admin -> Feeds -> a feed**) has **Phone upload links**. A link is a secret URL `https://galah.example.com/u/<token>` that lets someone add photos to **that one feed** from a phone, without an app and without reaching **/admin**. The page shows the feed name, one big **Choose photos** button (the iPhone Photos library, multiple selection, HEIC included), previews, optional name and caption, and uploads one photo per request. It also works as a plain form without JavaScript. With Safari **Add to Home Screen** it opens like a small app.

* **Managing links.** Create a link with an optional label and default sender (filled in for the uploader; when the default sender is empty the label is used). A name the uploader types on the phone is remembered there. **Copy link**, **Rotate** (new address, the old one stops at once), **Revoke**, and **Delete** a revoked link. Links are removed with their feed.
* **Storage.** Table `upload_links` (`id`, `feed_id`, `token`, `label`, `default_sender`, `created_at`, `last_used_at`, `revoked_at`). The token is kept as it is, like a feed's token, because the admin page shows the link again for copying.
* **Scope.** A link can only add photos. It cannot list, view or delete photos, reach **/admin**, or choose another feed (a `feed` field in the upload is ignored). A new photo is pinned to the link's feed and kept off other feeds even when those show manual uploads; a photo already held is only added to the link's feed. A panel shows one feed, so the feed page lists which panels show the link's feed, and each link has panel checkboxes (**Save panels**, **Show on all panels**): photos added through the link, including uploads already in the feed, are also shown on the feed each ticked panel shows. A new link starts with every panel ticked. The choices are kept in table `upload_link_panels`.
* **Uploads.** `POST /u/<token>` takes `multipart/form-data` with the photo in field `photo`, `file` or `photos` (any file part is accepted), plus optional `sender` and `caption`; or one raw image body (`Content-Type: image/*`). JPEG, PNG, WebP and HEIC go through the normal render pipeline. Limit 32 MB per photo, 60 MB per request, 60 photos per form post.
* **JSON.** With `Accept: application/json`, `?format=json` or an `X-Requested-With` header the reply is JSON: `{"ok":true,"added":1,"duplicates":0,"feed":"Main feed","message":"Added 1 photo to Main feed."}`, or an error with its status code. This suits an Apple Shortcut: *Get Contents of URL*, POST, Request Body *Form*, File field `file`. The phone upload page and each link on the feed page offer **Add Shortcut**, which downloads a signed, generic shortcut (`/u/assets/send-photos.shortcut`, source `internal/web/shortcut/make-shortcut.py`, signed on a Mac with `shortcuts sign --mode anyone`). It asks nothing when it is added. Tapping **Add Shortcut** on the phone upload page copies that page's link to the clipboard, and the first time **Send Photos** runs with photos it takes the link from the clipboard and saves it in `galah-upload-link.txt` in the Shortcuts folder in iCloud Drive. **Copy link** copies the link as a backup. To change the link, copy the new one, open **Send Photos** in the Shortcuts app and choose **Use link from clipboard**. If no link is saved and the clipboard has none, it says so and stops. The shortcut shows in the Photos share sheet as **Send Photos** and posts each shared photo to that link.
* **Protection.** Unknown and revoked tokens get the same 404. Per link, a burst of 40 uploads goes through, then about one every 3 seconds; per client address, 80 uploads then one every 2 seconds. Page loads are limited per address, and repeated unknown tokens from one address are throttled (429 with `Retry-After`). Every `/u/` response carries `Cache-Control: no-store` and `Referrer-Policy: no-referrer`.
* **Caddy.** `/u/*` must be public and allow large bodies, while `/admin/*` stays limited to the LAN / VPN. Add this block before the `@admin` block (see `deploy/Caddyfile.snippet`):

```
@upload path /u/*
handle @upload {
	request_body {
		max_size 64MB
	}
	reverse_proxy 127.0.0.1:8080
}
```

Without it, `/u/*` falls into the catch-all `handle`, whose `request_body max_size 1MB` refuses phone photos.

## API contract for the ESP32-P4 firmware

All requests: `Authorization: Bearer <feed_token>` (64 hex chars; each feed has its own, copy it from **/admin -> Feeds**; the first feed's token is the original device token). Wrong or missing token gives `401` with `WWW-Authenticate: Bearer`.

`GET /api/v1/photos.json[?limit=N]` (default 200, max 1000). Sends an `ETag`; send `If-None-Match` to get a cheap `304`.

In the list, `caption`, `sender` and `group` are sent with typographic punctuation swapped for ASCII (curly quotes to `'` or `"`, `…` to `...`), because some panel fonts draw a missing-character box for curly quotes. Stored values are unchanged.

```json
{
  "schema": 1,
  "frame": {
    "width": 800, "height": 1280,
    "slide_seconds": 30,
    "night_start": "21:00", "night_end": "06:00",
    "timezone": "Australia/Adelaide"
  },
  "photos": [
    {
      "id": "138a5c90e8b8d74a",
      "url": "/api/v1/photos/138a5c90e8b8d74a.jpg",
      "sender": "Sarah",
      "caption": "Lunch with Nan",
      "group": "Family Chat",
      "taken_at": "2026-12-12T09:15:00Z",
      "sha256": "…of the rendered JPEG…",
      "bytes": 182926
    }
  ]
}
```

* `photos` is newest first, contains only the photos **this feed's** rule selects, and never contains hidden photos (an empty list is `[]`).
* `GET <url>` returns `image/jpeg` (baseline, exactly 800x1280) with `ETag: "<sha256>"` and `Cache-Control: public, max-age=86400`. Photo ids are immutable; a changed picture always has a new id. Cache by id/sha256 on the SD card or PSRAM and only download what's new.
* Hidden ids, ids that belong to another feed, and unknown ids return `404`; if a photo vanishes from the list, delete it locally.
* `taken_at` is RFC 3339 in UTC. Night mode: screen off from `night_start` to `night_end` **local time** (`timezone`), the window wraps midnight. Poll `photos.json` every few minutes (or when waking at 06:00).

## Local development

Needs Go **1.26+** (whatsmeow and modernc.org/sqlite require it).

```sh
make test         # go vet + go test ./...
make run          # data in ./data, http://127.0.0.1:8080/admin
curl -s localhost:8080/healthz   # loopback: no token needed
```

Handy: `GALAH_WHATSAPP=off make run` skips the WhatsApp listener, then upload photos in `/admin` to test the feed against the API.

### Configuration (environment)

| Variable | Default |
|---|---|
| `GALAH_LISTEN` | `127.0.0.1:8080` |
| `GALAH_DATA_DIR` | `/var/lib/galah` |
| `GALAH_TIMEZONE` | `Australia/Adelaide` (reported to the feed; tzdata is embedded) |
| `GALAH_WHATSAPP` | `on` (`off` disables the listener) |
| `GALAH_WA_LOG_LEVEL` | `WARN` |
| `GALAH_HEALTH_TOKEN` | empty: `/healthz` answers only direct requests from this machine |

Settings kept in SQLite (edit in `/admin`): feeds and their tokens, night start/end, slide seconds, skip-forwarded, watched groups.

## Build for Debian 13 amd64

`make build` / `make build-linux` fetch origin and refuse a commit that is not on
`origin/main` (`refusing: <sha> is not on origin/main; merge it first`), and
refuse `WEATHER_TEST_BUILD=1`. On FleetVM, the staged release build is
`agent-comms/scripts/galah-build`, which uses the same main-only guard and
records the commit/version in its manifest.

```sh
make build-linux          # -> bin/galah-linux-amd64 (static, CGO_ENABLED=0, ~20 MB)
```

## Deploy to galah.example.com

On FleetVM use the guarded `agent-comms/scripts/galah-deploy <build-dir>`
wrapper (dry-run first), which verifies the manifest commit is on `origin/main`,
checks the binary SHA-256, backs up nothing automatically, installs and restarts
galah, then checks `/livez` and `/healthz`. The low-level files remain:

```sh
scp bin/galah-linux-amd64 deploy/{install.sh,galah.service,galah.env.example} admin@galah.example.com:/tmp/
ssh admin@galah.example.com 'cd /tmp && sudo ./install.sh ./galah-linux-amd64'
```

`install.sh` creates the `galah` user, `/var/lib/galah` (0750), `/etc/galah/galah.env`, installs the binary to `/usr/local/bin/galah` and the hardened unit, then starts it and checks `/healthz`. **Direct use of `install.sh` is retired for fleet work** and refuses unless `GALAH_ALLOW_DIRECT_INSTALL=1` is set for a bootstrap/emergency install; it bypasses the main-only check.
Then:

1. Merge `deploy/Caddyfile.snippet` into the existing Caddyfile (`caddy validate`, `systemctl reload caddy`). The app listens on `127.0.0.1:8080`.
2. Open `https://galah.example.com/admin` from the home LAN/VPN.
3. **Feeds**: copy the feed's token into the feed firmware (add more feeds, each with their own token and groups, as needed).
4. **WhatsApp**: *Start pairing*, then WhatsApp > Settings > Linked devices > Link a device, scan the QR. After connecting, tick "Family Chat" and *Save groups*.
5. (Optional) upload a test photo in *Manual upload* and fetch it with `curl -H "Authorization: Bearer …" https://galah.example.com/api/v1/photos.json`.

Backups: back up `/var/lib/galah` (originals, the two SQLite databases, and the WhatsApp session). The databases are WAL-mode, so use a filesystem or VM snapshot rather than copying live files.
Upgrades: use the guarded `galah-deploy` wrapper on VM 202; data is untouched.
Direct `install.sh` use is retired (bootstrap/emergency only).

## Tests

`go test ./...` covers rendering (portrait / landscape / EXIF / PNG / WebP / baseline JPEG), the store, ingest + dedupe, the WhatsApp message filter, history-sync capture and backfill (synthetic `HistorySync` data, stubbed downloader, 404/410, dedupe against live messages, 30-day purge) and session-store startup (no network), the feed model (selection rules, per-feed tokens, the legacy token, migration from a pre-feeds database), source recording and dedupe (identical message via two accounts, recompressed and resized copies, look-alikes kept apart, the grey zone), and the HTTP server end to end (401s, per-feed feeds, hidden exclusion, upload, hide/restore via fetch and without JS, CSRF).
Not covered by automated tests: a real paired WhatsApp session (needs a phone with a real WhatsApp account) and systemd hardening on the target VM.


## Firmware for the weather panels (OTA)

galah also hands out firmware to the weather panels (`firmware/` in this
repository). **The `/admin/firmware` upload page is retired for fleet panels**
and shows a warning; use `agent-comms/scripts/weather-publish` on VM 202 for
test-channel OTA (galah side uploads bypass the main-only guard). The page
remains for recovery/bootstrap only. To upload manually, use a panel's app image
(`firmware/build/<board>/weather_panel.bin`) for its board on the `test` or
`stable` channel. galah reads the version and chip id from the image and
refuses an image for the wrong chip. *Promote to stable* copies a test image
to stable. The newest 5 images per board and channel are kept, in the
database.

Panels use their feed token:

- `GET /api/v1/firmware/{board}/latest?channel=stable&current=..&slot=..&state=..&device=..`
  returns `{"schema":1,"board","channel","version","url","size","sha256","created_at"}`,
  or `204` when the board has no image. A panel on `test` gets the newest
  image of either channel. The query is the panel's report, shown under
  *Panels* on the same page.
- Under *Panels*, each panel with an id has a **Channel** setting:
  *Default* (use the channel the panel reports, as above), `stable` or
  `test`. A set channel overrides the `channel=` the panel sends, so a panel
  can be moved between test and stable without reflashing. The page shows
  both the channel the panel reports and the one assigned to it. Reports
  without a panel id (the blank row) cannot be assigned a channel.
- Each panel with an id has one row, whichever feed it uses, so moving a
  panel to another feed keeps its row and its channel setting. Rows from
  before this are merged on start. A paired panel's row shows its label.
  Rows without a panel id have a *Remove* button.
- `GET /api/v1/firmware/{board}/{id}.bin` is the image.

### Pairing a panel (its own token)

A panel can get its own revocable token instead of its feed's shared token.
The panel calls `POST /api/v1/pair/request` with `{"device","board"}` (no
token) and shows the returned `approve_url` as a QR code, with `user_code` as
text. Scanning it with a phone on the LAN or VPN opens **/admin/panels** (the
*Panels* page; the older **/admin/pair** address still opens it) at that request; pick the feed, optionally a label, and
*Approve* (or *Reject*). The panel polls `POST /api/v1/pair/poll` with
`{"request_id","poll_secret"}` and gets `{"status":"pending"}` until then,
and once `{"status":"approved","token","frame_id","frame_name","feed_id","feed_name"}`
(`frame_id`/`frame_name` are kept for deployed firmware; `feed_id`/`feed_name` repeat
the same values). Requests
and unclaimed approvals expire after 10 minutes, at most 20 can wait at once,
and the token is minted at pickup with only its SHA-256 stored. *Panels* lists
paired panels with when each last used its token, and *Revoke* stops one at
once. Feeds' shared tokens keep working alongside panel tokens until every
panel is paired; regenerate a feed's token afterwards to retire it.
Each active paired panel has a feed list and *Switch feed* to move it to
another feed without pairing again; its token keeps working.
Each active paired panel also has a name box and *Rename*
(`POST /admin/panels/{id}/rename`); the name is trimmed, and a blank name is refused.

### Frames are now Feeds

What earlier versions called *frames* in the admin UI and database are now **feeds**
(a feed is a photo selection with its own token; a *panel* is a physical screen).
On first start the database is renamed in place, in one transaction and without
losing data: tables `frames`, `frame_chats`, `frame_senders`, `frame_overrides`
become `feeds`, `feed_chats`, `feed_senders`, `feed_overrides`, and the `frame_id`
columns of those tables, `panel_tokens`, `pairing_requests` and `firmware_devices`
become `feed_id`. Admin pages moved to `/admin/feeds...`; old `/admin/frames...`
bookmarks redirect there, and `?frame=` still works on the Photos and Weather
pages. The panel API is unchanged: `/api/v1/photos.json` still has its `frame`
object, and the pairing poll still returns `frame_id`/`frame_name`.

Because the tables are renamed, a galah binary from before this change should not
be pointed at a migrated database (it would create empty `frames` tables).

## Dependencies

Dependabot opens weekly update PRs for the Go modules in `server/galah` against `main` (see `.github/dependabot.yml`); `go.mau.fi/*` updates are grouped into one PR. Review and merge those PRs into `main`, because galah must only be deployed from commits on `origin/main`.
