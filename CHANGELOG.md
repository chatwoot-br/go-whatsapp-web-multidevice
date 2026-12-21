# Changelog

All notable changes to this project will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.0.0/),
and this project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

### Fixed
- **devices: a removed number no longer comes back under another device after a restart.** After `DELETE /devices/:id`, the next start gave the number's saved session to a device that had been added without pairing. That device was listed as `logged_in` with the removed number's JID and connected that number. A saved session that no device named went the same way. Such a session is now listed on its own, with its JID as the ID, and a device that was never paired stays without a number. A device keeps its number when the gateway stops between the pairing and the first connection, as before: the number is now saved as soon as the pairing succeeds. A device paired by an earlier version that never connected before the update shows up instead as an entry named by its JID, while the device stays without a number; use that entry, or log that entry out and pair the device again. A device that already took a removed number this way keeps it after the update, since its record now names that number: delete it with `DELETE /devices/:id` and create it again, and the number comes back as its own entry at the next start.
- **devices: with `DB_KEYS_URI`, restarting the gateway after pairing a number no longer discards its encryption keys.** Until its first restart a new number kept its keys in the main database, and from then on the gateway looked only in the `DB_KEYS_URI` one. The next message of every contact could not be read until the contact's phone had sent it twice more. A new number now uses the `DB_KEYS_URI` database from the pairing on, and the pairing fails if that database cannot save it. A number whose keys are all in the main database keeps them there until it is paired again: one paired by an earlier version and not restarted since, or paired before `DB_KEYS_URI` was set. Installs that leave `DB_KEYS_URI` empty were not affected. With an in-memory `DB_KEYS_URI`, the default of the Helm chart, a number paired by this version still loses its keys at every restart; one paired by an earlier version loses them at most once more, when the gateway is updated.
- **devices: a removed number no longer comes back when two retries were running.** In an outage where WhatsApp accepts connections and never answers, one retry could be dialing while another waited for its turn. `DELETE /devices/:id` ended the first only: the second connected once WhatsApp answered, and the number forwarded its messages while missing from the device list. Two reconnect requests in the same outage were enough. The waiting retry now gives up too.
- **`/user/info`: `verified_name` is the name in the business certificate.** It was always empty. The new whatsmeow fills it in, and the gateway would have printed the whole certificate.
- **devices: with `DB_KEYS_URI`, a number unlinked on the phone works again after it is paired and the gateway restarts.** The logout left the number's keys in that database, and at the next start those old keys kept the new session out. Every message the number sent then failed with `FOREIGN KEY constraint failed`, and the messages it received never appeared. The logout now deletes the keys of the unlinked session, and the gateway prepares the database for the new one. A number already in this state recovers at the next start, without pairing it again; the old keys are deleted when it is next unlinked or logged out. Installs that leave `DB_KEYS_URI` empty were not affected.
- **web: a device that leaves the list is no longer the selected one.** After Logout on the page, or after the number was unlinked on the phone, the page still said it was using the removed device and sent its `X-Device-Id`, which the API answers with `DEVICE_NOT_FOUND`. If another device was listed, Logout left the page with nothing selected instead. The page now switches to the first device in the list, and with an empty list it asks you to select or create one.
- **messages: "Delete for me" on the phone now deletes the message from the gateway.** The message stayed in `GET /chat/:chat_jid/messages` and on the page for the first number loaded at start and for a number paired since the last start, and `POST /message/:message_id/delete` had the same defect. It could also stay when the other side of the conversation was a number on the same gateway, and the `message.deleted` webhook then described the other number's copy. The message now goes with its reactions, edit history and Chatwoot link, only for the number that deleted it. Messages deleted on the phone before this version stay stored; `POST /message/:message_id/delete` removes one.
- **logout: the chats and messages of the number are deleted, whatever the device is called.** They were looked up by the device ID and are stored under the number's JID, so `POST /devices/:id/logout`, `GET /app/logout`, `whatsapp_logout` and both buttons on the web page only deleted them for a device named exactly like that JID. For a device named by digits, by a JID with its `:1` suffix or by an alias, the chats, messages, reactions, edit history, Chatwoot message links and Chatwoot retry queue stayed, and came back when the number was paired again. They are now deleted with the session. If another device on the same gateway has that number linked, they stay until its last device is logged out; a logout of a device named by the JID used to delete them from under the other. To delete what earlier versions left behind for a number that no device in `GET /devices` is paired with, call `POST /devices/<number>@s.whatsapp.net/logout`; it answers that no saved session was found and deletes them all the same. If a listed device is paired with that number, the same call logs it out and deletes its current chats. Downloaded media and the `history-*.json` files in the storages folder are not deleted.
- **devices: `DELETE /devices/:id` closes the number's connection.** The call took the number off the list and ended the retries of an offline one. A connected number stayed connected, kept sending webhooks and logged in again after every drop, and the check every five minutes brought back the first number even when it was removed offline. Adding a removed number again and connecting it opened a second login for the same session, and the gateway exited when WhatsApp reported the first one as replaced. The number now disconnects and stays disconnected, also when it is removed while the gateway is still starting or while it is connecting. The call answers within about 6 seconds even when WhatsApp leaves a connection attempt unanswered. It still does not log out: the session stays saved, and the next start of the gateway lists the number and connects it again. To end the session, use `POST /devices/:id/logout`.
- **webhook: `chat_name` of a message sent from the phone is the contact's name, never the number's own.** A chat started from the phone was stored under the profile name of the number that sent the message. `GET /chats` and the page's chat list showed that name and kept it after the contact answered. The webhook repeated it in `chat_name` for every number loaded at start except the first, so a receiver could create the contact under the store's name. For every number, `chat_name` was also missing when WhatsApp addressed a saved contact by its hidden identifier (LID). Both now use the name saved in the phone's address book, then the one the contact gives itself. A contact without a name goes without `chat_name` and is listed by its number. A chat already stored under the number's current profile name is renamed by its next message or call, or when the phone sends its history. `chat_name` no longer comes from the stored chat, so a name only the phone's history brought is left out until the contact is saved or answers. Messages to groups and channels go without `chat_name`; numbers loaded at start after the first sent `Group <id>` or `Newsletter <id>`.
- **chats: history sent by the phone no longer replaces a stored chat name.** For the first number loaded at start and for a number paired since the last start, the chat went back to the bare number or took the name the history carried.
- **chats: a chat the phone's history brought under a contact's hidden identifier (LID) is named after the contact once the gateway learns the contact's number.** When the history listed such a chat without a name and before the number, the gateway named it after the identifier's digits and kept them when it moved the chat to the number. `GET /chats` and the page's chat list showed a number that was not the contact's, and the contact's next message did not change it. The chat now takes the name the phone knows the contact by, from its address book or the contact's profile, and the contact's number otherwise. A chat whose name was already the contact's number keeps it, where the move replaced it with the digits. A chat already stored with the digits is renamed by the next message that carries the contact's name, or by a name in the phone's history.
- **devices: two requests at once for the same number no longer shut the gateway down.** When a number had no client yet, right after the gateway started or the number was added, simultaneous `GET /app/reconnect` or `GET /app/login` requests each built a client and logged in with the same session. WhatsApp ended the first login as replaced, and the gateway exited with every number. The gateway's own start connects each number too, so a single request during it was enough. The requests now share one client and its connection. If the number is removed while they wait for that client, both answer with an error instead of connecting it. Two logins at once for a number not paired yet had the same cause: scanning one of the two QR codes could pair a client the gateway no longer held, and the number never showed as `logged_in`.

### Changed
- **deps: whatsmeow is now upstream's version of 2026-12-21** (`c25a935`, 71 commits after `c386243`), still from `chatwoot-br/whatsmeow`, which adds three commits: `Client.ConnectionState`, the end of waiting retries described above, and the request to the phone for a message that WhatsApp announces without content. Upstream now ties that request to an option that also asks for messages that failed to decrypt, and webhooks would get those twice. The embedded WhatsApp Web client moves from `2.3000.1049558099` to `2.3000.1059353698`. The session database does not change format, so going back to the previous release needs no restore. To upgrade again, merge the upstream version into the fork's `connection-state` branch and update `replace` in `src/go.mod`; the build fails until both are done.
- **groups: `POST /group` now asks WhatsApp to let every member share earlier messages with people who join.** whatsmeow sends that setting (`member_share_group_history_mode`) when it creates a group; before, it was left for WhatsApp to choose.
- **messages: a message that arrives without its content is no longer requested from the phone when it is view-once or marked `sender_drop`.** whatsmeow dropped those requests as unnecessary. Other messages that WhatsApp announces without content are still requested, as before.
- **logout: a device whose chats could not be deleted stays listed**, so the logout can be repeated. The answer is HTTP 500 and says that the session was deleted and the chat data was not. The device used to leave the list in this case, with its conversations still stored.

## [v8.9.0+7] - 2026-12-21

### Fixed
- **devices: unlinking a number on the phone no longer deletes the conversations of every other number.** When WhatsApp reported the logout, the gateway emptied its whole chat storage: chats, messages, reactions, edit history, Chatwoot message links and the queue of messages waiting to be resent to Chatwoot. It now deletes only the rows of the number that was unlinked. If another device on the same gateway has that number linked, the rows stay until its last device is unlinked. Conversations already deleted by earlier versions do not come back.
- **devices: a number unlinked on the phone after a gateway restart now leaves the device list.** The first saved number stayed in `GET /devices` as `disconnected`, even after more restarts, although the gateway announced its removal. Pairing it again under the same device ID failed until the gateway restarted. It now leaves the list when WhatsApp reports the logout and can be paired again at once. If two devices with the same number are unlinked together, the conversations of that number are now deleted in this case too. Devices that earlier versions left in the list stay there until you delete them on the page or with `DELETE /devices/:device_id`.
- **mcp: a number can be paired when no device is listed.** No MCP tool creates a device, so on a new install and after `whatsapp_logout` the login tools answered `no devices registered`. A number unlinked on the phone now leaves the list and would have ended there too. `whatsapp_login_qr` and `whatsapp_login_with_code` now start the login on a new device.
- **devices: a device whose ID is a JID stays a single device after a restart.** A device created with an ID such as `6289605618701@s.whatsapp.net` was saved without the number it was paired with. When its session was the first in the database, the next start listed the number twice and connected the same session twice. WhatsApp drops the older of two such connections, and the gateway exits when that happens, taking every other number down with it. The paired number is now saved, and a device saved without it is matched to its session at start. This also covers IDs that differ from the paired number, as when WhatsApp drops the ninth digit of a Brazilian mobile. One case still needs a hand: such a device, if it was paired by an earlier version and its session is the first in the database, stays listed twice until you log out the entry whose ID has a `:`, such as `551187654321:1@s.whatsapp.net`, and pair the device again.
- **logout: the saved session is deleted even when WhatsApp is unreachable.** The session was looked up by the device ID, so an offline logout only found it when the ID was the full JID with its `:1` suffix. A device named by digits, by a JID without the suffix or by an alias left the list, and its session and keys stayed in the database: the next start brought it back as `logged_in`. The sessions and keys are now found by the number the device is paired with, in the main store and in `DB_KEYS_URI`. Sessions that other devices are using are kept.
- **logout: it no longer waits for a reconnection that WhatsApp accepts and never answers.** The session is deleted after 6 seconds.
- **web: the trash button waits for the logout and shows its answer.** It said "deleted successfully" even when WhatsApp was unreachable and the session stayed saved. It also sent `DELETE /devices/:id` alongside the logout, which could remove the device before the logout found its session.
- **mcp: `whatsapp_logout` answers again.** In MCP mode it logged out and then never replied.
- **devices: a paired number keeps trying to connect after a failed attempt.** `POST /devices/:id/reconnect`, `GET /app/reconnect`, `GET /app/login` on a paired number, and the gateway's own start close the connection and dial once. When that dial failed, as in a WhatsApp outage, only the first number was tried again, by a check every five minutes; any other stayed offline until someone asked for another reconnect. Every number now goes on with the retries a dropped connection already had, 2 seconds further apart after each failure, until it connects or is logged out. The requests answer as before: a failed first attempt is still an error.
- **devices: a number keeps trying when WhatsApp itself asks it to reconnect.** WhatsApp asks for a new connection with stream error 515, as it does right after a pairing, and whatsmeow then dialed once. When that dial failed, the number could stay offline until someone asked for a reconnect. Every number now goes on with the same retries.
- **devices: removing an offline number ends its retries.** After `DELETE /devices/:id`, a number that was still retrying came back once WhatsApp answered and forwarded its messages while missing from the device list. The five-minute check can still bring back the first number.

### Changed
- **logout: the answer says what was revoked on WhatsApp and what was deleted from this server.** `POST /devices/:id/logout`, `GET /app/logout` and `whatsapp_logout` return `revoked_on_whatsapp` and `deleted_locally`, plus `whatsapp_error` when a deleted session was not revoked. `device_id` is the ID of the device that was logged out, and `POST /devices/:id/logout` also finds it by the JID it is paired with. An offline logout, or one WhatsApp does not answer, returned HTTP 500; it is now HTTP 200 with that field filled in, and the phone may list the device under Linked devices until it is removed there. The `message` texts "Logout requested" and "Success logout" are gone.
- **logout: a device whose session could not be deleted stays listed**, so the logout can be repeated. HTTP 500 now only means that this server could not delete something, and the message says what.

### Removed
- **release: macOS binaries are no longer published.** The `build-macos` job is gone from the Release workflow. GitHub stopped assigning it a hosted macOS runner, so the Release runs for `v8.9.0+3`, `v8.9.0+5` and `v8.9.0+6` failed with that job cancelled after 15 minutes in the queue. Releases now ship Linux and Windows zips with `checksums.txt` only; `checksums-macos.txt` and the `darwin` zips are gone. The last release with macOS binaries is `v8.9.0+2`. On a Mac, build from this fork's source or run `ghcr.io/chatwoot-br/go-whatsapp-web-multidevice`.

## [v8.9.0+6] - 2026-12-16

### Fixed
- **media: received files are decrypted straight to disk instead of in memory** (port of upstream `3b8ef48`, #874). `ExtractMedia` held each whole file in RAM, so a burst of large videos could exceed a 512 MiB container limit and get the process killed. It now writes a temp file in the destination folder and renames it into place; a download that fails or times out removes its temp file. Upstream's audio sniffing is not in this fork, so that part of the commit was left out.
- **media: files announced above the 500 MB cap are refused before downloading.** The caption is still forwarded. Media that announces no size, or a false one, stops at the cap while it downloads.
- **statics: hidden files are no longer served.** Media being saved has a hidden name under `statics/`, so a partial file cannot be fetched from the public route.
- **webhook: messages with media to download get 5 minutes to save it and deliver the webhook, up from 30 seconds** (the limit upstream uses since v10.0.0). Saving to disk depends on volume speed, and a save that used up the 30 seconds lost the whole message. Other messages keep the 30 seconds.

### Known limits
- A process killed while it saves media can leave a hidden `.download-*` file in the media folder. Nothing removes it automatically.
- The Chatwoot integration still holds whole files in memory in two places: the history import (`infrastructure/chatwoot/sync.go`, `downloadMedia`) and live forwarding, which builds each message with its attachments in an in-memory request body, retries included (`infrastructure/chatwoot/client.go`, `createMessageWithAttachments`). The integration is off by default (`CHATWOOT_ENABLED=false`); deployments that enable it keep that memory cost.
- PDF thumbnails for sent documents run `pdftoppm` as a separate process with its own memory use, which this release does not change.

## [v8.9.0+5] - 2026-12-15

### Fixed
- **devices: a device whose WhatsApp connection dropped no longer reports `logged_in`.** `state` in `GET /devices`, `GET /devices/:id` and the `DEVICE_REMOVED` event came from whatsmeow's login flag, which stays true after a drop, so Chatwoot's inbox page showed an offline device as connected. It is now `disconnected` while there is no connection, `connected` until WhatsApp accepts the session on the new one, and only then `logged_in`. Reading it does not wait for a redial.

`is_logged_in` in `GET /devices/:id/status` is unchanged: it stays true after a drop, so read it together with `is_connected`.

### Changed
- **deps: whatsmeow now comes from `chatwoot-br/whatsmeow`**, the same upstream version plus one commit that adds `Client.ConnectionState`: the state of the current socket, read without the lock that a redial holds. Upgrading whatsmeow means rebasing that commit and updating `replace` in `src/go.mod`; the build fails until both are done.

## [v8.9.0+2] - 2026-10-11

### Changed
- **whatsmeow bumped to `v0.0.0-20261007111105-c386243a72ba`** (from `v0.0.0-20260622185415`), the pin upstream `main` uses. The embedded WhatsApp Web client version moves from `2.3000.1041871181` to `2.3000.1049558099`. WhatsApp rejects old client versions with `405 client outdated` (seen on 2026-10-06 against the `v8.7.0+2` build, with the `v8.9.0+1` build expected to be rejected around 2026-10-20..25); this release updates the embedded client ahead of that estimated cutoff. No fork code changes were needed to compile; transitive bumps: `go.mau.fi/util`, `golang.org/x/*`, `go-sqlite3` v1.14.52, `testify` v1.12.0, `protobuf` v1.36.12. Build requirements follow [src/go.mod](./src/go.mod) and the builder image in [docker/golang.Dockerfile](./docker/golang.Dockerfile). whatsmeow's own session store gains schema upgrades 15 (`companion-meta-nonce`) and 16 (`wasa-root-secret`), applied on first start.
- Not an upstream sync: the fork base stays `v8.9.0`. PR #11 (`v8.10.0+1`) still pins whatsmeow `20260630`; if it is merged later, `go.mod` must keep this release's newer pin or the fleet silently drops below the cutoff again.

### Added
- **Startup WhatsApp Web client version refresh** added before client creation. See [README configuration](./readme.md#configuration) for lookup, fallback, proxy, and restart behavior.

### Fixed (whatsmeow-delta review of the bump)
- **BR phone probes prefer phone JIDs when USync returns LIDs** and retain confirmed registration results when LID-cache writes fail. See `probeRecipientJID` and `probeOnWhatsApp` in `src/pkg/utils/phone_br.go` for the routing invariant and `phone_br_probe_test.go` for regression coverage.

### Behavior changes inherited from the whatsmeow delta (reviewed, no fork change)
- Newsletter `<status>` stanzas (channel posts cross-posted to Status) now surface as `events.Message`. See [newsletter webhook behavior](./docs/webhook-payload.md#newsletter-events).
- Direct-message sends are now always PN→LID rewritten by whatsmeow (the `LIDMigrationTimestamp` gate was removed). A number whose LID cannot be resolved fails the send with a whatsmeow error. See [receipt fields](./docs/webhook-payload.md#receipt-event-fields) for the resulting webhook addressing.
- `/user/info` `verified_name` gains fields in its underlying whatsmeow representation; its contract is documented in `UserInfoResponse` in [OpenAPI](./docs/openapi.yaml).
- whatsmeow now handles server-initiated ADV-secret rotation (`companion_reg_refresh`) and passkey pairing requests on the QR channel. The fork's one-shot `/app/login` returns the first QR only and logs other QR-channel items as errors, so a rotated QR or a passkey request mid-pairing means the displayed code stops working until the 3-minute QR timeout; rescan via a fresh `/app/login`. Follow-up: drain every `code` item and surface passkey events explicitly.

## [v8.9.0+1] - 2026-07-02

### Upstream Sync
- **Synced the fork onto upstream `v8.9.0`** (latest upstream release tag) from the `v8.7.0` base. Single merge commit, no Phase B: upstream's 2-commit unreleased tail (a whatsmeow bump + #748 non-multipart `/send/file` panic fix) is left for the next sync. whatsmeow `v0.0.0-20260609` → `v0.0.0-20260622`; `golang.org/x/net` v0.55.0 → v0.56.0. Contract-drift check clean — upstream touched **no** webhook-forwarding code in this range (0 breaking / 0 behavioral / HMAC stable). See `.workstreams/2026-07-02-upstream-v8.9-sync/`.

### Added (from upstream)
- **Media `direct_path` persistence (#731)** — new `messages.direct_path` column (append-only migration) threaded through chatstorage; `ExtractMediaInfo` returns it and new `ResolveMediaDirectPath`/`BuildDownloadableMessage` helpers use it so media stays downloadable after WhatsApp URL expiry. Storage-internal; not part of any webhook payload.
- **Call-reject API (#735)** — `POST /call/reject` (`ui/rest/call.go`, `usecase/call.go`, `domains/call/`, `CallReject.js` view) rejects a still-ringing call using `call_id`/`from` from the existing `call.offer` webhook. Inbound-only; emits no webhook.

### Changed (from upstream)
- **WhatsApp error 463 is no longer retried (#708)** — upstream deleted `send_retry.go`/`send_retry_test.go` (the fork never modified them) and added `reachout_error.go`: a 463 "reachout" send failure is surfaced honestly instead of burning blind retries.
- Random API send timeouts under heavy incoming message load fixed (#732); `GET` chat messages returns an empty result instead of HTTP 500 when the chat row is absent (#740); native-chatwoot `pgimport` uuid-cast fix (#724 — module remains dormant).

### Preserved (fork features)
- BR ninth-digit phone probes (`brPhoneCandidates`/`probeBRPhone` wired in `ValidateAndNormalizeJID`), LID dedup + `history_sync_complete`, full history sync + `ON_DEMAND`, SOCKS/HTTP/HTTPS proxy, `chat_name`/`sender_name` webhook fields, `InitWaDB` bounded retry. GoWA-native Chatwoot module stays dormant (`CHATWOOT_ENABLED=false`); the fork's integration remains the active path. (The dormant info cache is **removed** this release — see below.)
- Provenance correction: HMAC `X-Hub-Signature-256` signing/verification is **upstream-owned** as of this base (byte-identical in both trees) — no longer a fork-carried feature; the fork retains only its extra test coverage. Full fork-delta review vs v8.9.0 (33 keep / 2 drop-candidates / 3 converged): `.workstreams/2026-07-02-upstream-v8.9-sync/03-fork-delta-review.md`.

### Fixed (Codex review on the sync PR; first three are upstream-forwardable)
- **whatsapp: event handlers no longer run under a cancelled request context.** `EnsureClient`/`InitWaCLI` registered the WhatsApp event handler with the caller's context; when reached from `/app/login`, every later event (history sync, LID resolution, storage writes) ran under the already-cancelled request context — LID chats stored unresolved for REST-paired devices. Both registration sites now detach with `context.WithoutCancel`.
- **chat: `GET /chat/:jid/messages` returns stored rows when the chat record is absent.** Upstream #740's `chat == nil` early-return hid message rows that exist before the chat upsert — the Chatwoot history import would silently import 0 messages. Falls through to the message query and synthesizes minimal chat metadata; regression test added.
- **chatwoot: direct_path-only media no longer fails the REST import.** The media pre-pass accepted rows with only `direct_path`+`media_key` (upstream #731) but the download gate still required a non-empty `url`, guaranteeing "required media attachment is unavailable"; the gate now reuses the same predicate. (Dormant module in fork deployments.)
- **call: malformed `caller_jid` on `POST /call/reject` returns 400, not 500**, and the trimmed request values are the ones actually used.

### Fork-surface reduction (review-driven, behavior-neutral)
- **Reverted the LID caller swap.** Restored upstream's `NormalizeJIDFromLID(ctx, …)` wrapper and its exact call-site text at the ~10 sites the fork had pointed at the byte-identical `utils.ResolveLIDToPhone`, and dropped the fork's ctx-less `NormalizeJIDFromLIDWithContext` variant. `jid_utils.go` and six `event_*.go` files are byte-identical to upstream again, shrinking every future sync's conflict surface. (The 30s per-lookup bound that variant provided is restored on the history-sync paths by `normalizeLIDBounded` — see the code-review fixes below.)
- **Removed the dormant short-term info cache** (`infrastructure/whatsapp/info_cache.go`, `pkg/cache/`) — shipped dormant in the v8.5 sync and never gained a caller; recoverable from git history if ever wired for real.
- **Documented ON_DEMAND history sync as handler-only**: nothing calls `BuildHistorySyncRequest`, so the handler serves only rare unsolicited syncs; wiring a backfill endpoint is a deliberate future feature, not merge fallout.

### Fixed (xhigh code review of the merge)
- **Restored `SetMaxOpenConns` default to 1 for chat storage.** Upstream #732 changed the default to 5, but the fork's emulated upserts (`StoreChat`/`StoreMessage`/`StoreReaction` do UPDATE-then-INSERT with no transaction or `ON CONFLICT`) and `MergeLIDChat`'s tx-scoped reads are only safe under a single connection — the `MergeLIDChat` comment already documented that invariant. At 5 connections a burst of concurrent sends to the same not-yet-stored recipient could both fall through UPDATE and both INSERT, dropping the loser's row with only a warning. Kept the `CHAT_STORAGE_MAX_OPEN_CONNS` override for when the upserts are made atomic.
- **Device-scoped three chat/message reads that leaked across devices** on a shared chat-storage DB: `GetChatMessages` pagination total (`GetChatMessageCount` → `GetChatMessageCountByDevice`) and sender-name lookup (`GetChat` → `GetChatByDevice`), and `DownloadMedia`'s message fetch (`GetMessageByID` → `GetMessageByIDAndDevice`, closing a cross-device media-download hole). Also deduped the per-message sender lookup within a page.
- **Restored the 30s bound on history-sync LID resolution.** New `normalizeLIDBounded` wraps each `@lid`→phone lookup in a per-call 30s deadline at the history-sync call sites (the paths run under a detached or `context.Background()` context with no deadline), so a slow/contended LID store lookup can no longer stall the sync pipeline indefinitely — while keeping `jid_utils.go` byte-identical to upstream.
- **Moved the event-handler context detach into the shared `handler()` dispatcher** instead of the two `AddEventHandler` registration sites, so a future third registration site can't reintroduce request-scoped cancellation.
- **`DownloadMedia` now requires `MediaKey` up front**, returning a clear "no downloadable media" error instead of failing deep in whatsmeow with "invalid media hmac" for a `direct_path`-only, key-less row.
- **Extracted `chatInfoFromEntity`** shared by `ListChats` and `GetChatMessages` (was two drifting inline literals); dropped the redundant second trim in `ValidateRejectCall` (the usecase already trims what it passes on).

## [v8.7.0+2] - 2026-06-12

### Fixed
- **whatsapp: outbound sends to Brazilian contacts registered under a different ninth-digit form failed with "Phone X is not on WhatsApp" (#8).** `ValidateAndNormalizeJID` stripped the BR mobile 9th digit and probed ONLY the resulting 12-digit form, so a contact whose WhatsApp account is registered under the 13-digit (with-9) form got an authoritative `IsIn=false` and the send was rejected (with `WHATSAPP_ACCOUNT_VALIDATION` on). It now probes BOTH ninth-digit forms in a single USync call (`brPhoneCandidates` + `probeBRPhone`) and resolves to whichever WhatsApp confirms, preferring the as-dialed form; both directions (dialed-13/registered-12 and the inverse) are covered, and the `/user/check` endpoint + group-add guard inherit it. Verified live: `+5511945590462` (with 9) is on WhatsApp, `+551145590462` (without) is not.

### Safety / correctness (review-driven hardening of the above)
- **Ninth-digit sibling is mobile-gated.** The sibling form is generated only for mobile-range local numbers (8-digit local starting 6-9; `isBRMobileLocal`). A 12-digit landline's "+9" sibling is a *different* subscriber's mobile, so an ungated probe could confirm — or silently route a send to — a stranger; gating eliminates that misroute. Trade-off: a mobile whose local part starts 2-5 won't auto-resolve via its sibling (its as-dialed form is still probed).
- **Partial USync responses no longer hard-fail a valid recipient.** With >1 candidate, a non-empty response that omits a queried form (whatsmeow emits one entry per server-resolved `<user>` node, with no per-query echo guarantee) is treated as inconclusive (retry → ambiguous → fall open), not an authoritative negative.
- **Group-add uses WhatsApp's confirmed canonical JID.** `participantToJID` routes through `ValidateAndNormalizeJID` (probes both forms, returns the canonical JID) instead of re-parsing the raw dialed string, so a contact registered under the sibling form is added under the form WhatsApp holds. It also guards connectivity/login up front (clean error instead of a `MustLogin` panic on the join-request path) and surfaces the real resolution error rather than a blanket "user not registered".

## [v8.7.0+1] - 2026-06-11

### Upstream Sync
- **Synced the fork onto upstream `v8.7.0`** (latest upstream release tag) from the `v8.5.0` base. The merge also pulls upstream's post-`v8.7.0` `main` tail — the still-unreleased work that bumped upstream's in-development version string to `v8.8.0` (not yet a tagged release, so the fork rail follows the `v8.7.0` tag). whatsmeow `v0.0.0-20260513` → `v0.0.0-20260609`; Go 1.25.5; new pure-Go SQLite (`modernc.org/sqlite`, build-tag selected via `pkg/sqlite`); fiber/fasthttp/libsignal bumps. See `.workstreams/2026-06-11-upstream-v8.7-sync/`.

### Added (from upstream)
- Message reactions: persisted, mapped into `GetChatMessages`, emitted as `message.reaction` webhooks, and stored from history sync.
- `SecretEncryptedMessage{MESSAGE_EDIT}` decryption for modern LID-migrated clients.
- Label appstate → webhook forwarding, scheduled presence pulse, WhatsApp 463 send-retry mitigation, quoted media replies, ARMv7 / pure-Go SQLite build path.
- `session_id` top-level webhook field — emitted when the device JID maps to a registered session (additive; chatwoot-app ignores unknown keys).

### Changed
- **Chatwoot contact custom attribute `waha_whatsapp_jid` → `gowa_whatsapp_jid`** (upstream rebrand). New contacts are written with `gowa_whatsapp_jid`; `FindContactByIdentifier` and the inbound agent-reply route **read `waha_whatsapp_jid` as a back-compat fallback**, so contacts created before this release keep routing — no data migration required.
- **`FindOrCreateContact` now preserves an existing non-empty 1:1 contact name** (fills blank names only; group subjects still refresh) instead of always overwriting — adopts upstream #675/#688 (don't clobber a saved/agent-edited name with a phone number).

### Preserved (fork features)
- BR phone normalization, LID dedup + `history_sync_complete`, full history sync + `ON_DEMAND`, info cache, SOCKS/HTTP/HTTPS proxy, `chat_name`/`sender_name` webhook fields + HMAC `X-Hub-Signature-256`, `InitWaDB` bounded retry. GoWA-native Chatwoot module stays dormant (`CHATWOOT_ENABLED=false`); the fork's integration remains the active path.

## [v8.5.0+5] - 2026-06-05

### Fixed
- **whatsapp: `InitWaDB` panicked (no retry) on transient DB unavailability at startup, crash-looping on DB blips (#5).** Opening the WhatsApp store DB called `sqlstore.New` exactly once and turned any error into a `panic`, so a *transient* transport error (e.g. `connection refused` while an external Postgres restarts / fails over / a node blips) was fatal: the process exited and the container crash-looped until the DB happened to be reachable at the instant of a (re)start. Each crash also forced a fresh WhatsApp reconnect whose degraded post-reconnect USync window made send-time `IsOnWhatsApp` validation (#3/#4) more likely to return inconclusive results. `InitWaDB` now resolves the driver first and **fails fast on an unsupported/unknown DB type** (a permanent config error retrying can't fix), then opens the store with **bounded, context-aware retries** (`openDBWithRetry`: 6 attempts, 8s backoff, each attempt capped by a 10s connect timeout so a black-holed dial can't hang startup) — ≈40s for the common `connection refused` fast-fail, bounded ~100s worst case. It now returns an error instead of panicking, so `cmd/root.go` exits cleanly via `logrus.Fatalf` (matching the adjacent chat-storage init). Credentials in an unknown-type `DBURI` are redacted before they reach logs. Logic sits behind an injectable `dbOpener` seam with unit tests (`database_test.go`) covering retry, ctx-cancel, the per-attempt timeout, fail-fast, and credential redaction.

## [v8.5.0+4] - 2026-06-03

### Fixed
- **whatsapp: `WHATSAPP_ACCOUNT_VALIDATION=true` caused intermittent false-negative "Phone X is not on WhatsApp" send failures (#3).** `ValidateAndNormalizeJID` treated a single, un-retried `client.IsOnWhatsApp` USync probe as authoritative. WhatsApp's USync is non-deterministic (throttling, post-pairing app-state sync gaps), so a genuinely-registered number intermittently came back empty or `IsIn=false`, and the send failed permanently with a misleading terminal error (surfaced in Chatwoot as "Falha ao enviar"). The probe is now classified as **positive / confirmed-negative / ambiguous**, retried with bounded attempts under a single total deadline (`onWhatsAppTotalTimeout`), and an **ambiguous** result (empty response or transport error) falls through to the BR-normalized JID and sends instead of hard-failing — even when validation is on. Only an authoritative `IsIn=false` (non-empty response) is still rejected. The fall-through JID is built from the BR 9th-digit-stripped, E.164-normalized phone so delivery to BR mobiles is preserved. `IsOnWhatsapp` (backing the `/user/check` API and the group-add guard) stays honest: ambiguous => `false`, never fall-open. Logic extracted behind an `onWhatsAppProber` seam (`probeOnWhatsApp` / `resolveProbeOutcome` / `resolveUserJID` / `isOnWhatsApp`) with table-driven unit tests, including the bounded-deadline cutoff and the BR fall-open path.

## [v8.5.0+3] - 2026-05-22

### Fixed
- **rest: `GET /chat/:chat_jid/messages` returned HTTP 500 ("chat with JID ... not found") for every request.** Fiber's `UnescapePath` defaults to `false`, so the percent-encoded chat JID sent by the Chatwoot history-sync client (`...%40s.whatsapp.net`) reached the handler still encoded. The chatstorage lookup (`GetChatByDevice`) is an exact string match, so it never matched the stored JID (`...@s.whatsapp.net`); `chat == nil` raised an error that `PanicIfNeeded` converted to a recovered panic / HTTP 500. Every per-chat fetch during a Chatwoot history sync failed, so the sync completed having imported 0 messages. Enabled `UnescapePath` so path params are percent-decoded before routing — also fixes the same latent bug on `/chat/:chat_jid/{pin,disappearing,archive}`. Added regression test `TestRestFiberConfigDecodesEncodedChatJID` that drives the production fiber config.

## [v8.5.0+2] - 2026-05-21

### Fixed
- **chatstorage: `MergeLIDChat` deadlocked under `MaxOpenConns(1)`.** The transaction opened by `MergeLIDChat` held the only connection in the chatstorage pool (set by `cmd/root.go:initChatStorage`), then called `r.GetChatByDevice` twice — those helpers issue `r.db.QueryRow`, which requested a second connection and waited forever. After every history sync the fork-only `deduplicateLIDChats` goroutine triggers this path; if any `@lid` chat existed, the deadlock froze every subsequent `CreateMessage` from incoming WhatsApp events, and `handleWebhookForward` never fired (live messages stopped reaching downstream consumers ~5 s after the history-sync debounce). Inlined the two reads as `tx.QueryRow` so the whole transaction stays on the same connection; added a `MaxOpenConns(1)` invariant note in the function header and a regression test (`TestMergeLIDChat_NoDeadlockWithSingleConnPool`) that pins the behavior under the production pool size.

## [v8.5.0+1] - 2026-05-14 (Synced with upstream v8.5.0)

### Upstream Changes
- ~31 whatsmeow protocol updates (security/compatibility patches)
- Native Chatwoot integration: src/infrastructure/chatwoot/{client,sync,sync_test,sync_types,types}.go, src/ui/rest/chatwoot.go, /chatwoot/webhook + /chatwoot/sync* endpoints, 8 CHATWOOT_* env vars
- LID handling improvements: ResolveLIDToPhone/ResolvePhoneToLID primitives, LID-aware auto-reply, group-participants phone fix
- Webhook taxonomy: chat_presence (typing), call.offer (incoming call), contacts_array shape, media captions in payloads, is_from_me top-level field
- feat: healthcheck endpoint, GIF playback, document thumbnails, CTWA Meta Ads referral support, ghost mentions, archived chats filtering
- fix: Docker permission readonly DB on group messages, document thumbnail security, audio extension test parser
- chore: Go 1.25 / Alpine 3.23, dependency updates

Full upstream commit log: git log v8.1.2..v8.5.0

### Fork Changes
- slice 1: reset to upstream/v8.5.0 + reapply release rail (Helm chart, 4 CI workflows, Dockerfile mailcap)
- slice 2: BR phone normalization layer (src/pkg/utils/phone_br.go) + 39 caller sweep across src/usecase/{send,group,message,chat,user,newsletter}.go (preserves v8.1.0+7 ValidateAndNormalizeJID behavior on upstream baseline)
- slice 3: LID dedup + history_sync_complete dispatch (preserves v8.1.0+6 deduplicateLIDChats post-history-sync pass + MergeLIDChat/GetLIDChats chatstorage primitives + NormalizeJIDFromLIDWithContext 30s-timeout variant; new file forward_history_sync.go scopes the fork-specific event)
- slice 6: fork-only delta sweep (proxy support v8.1.0+3, info-request cache v8.1.0+2, S3 image-extension fix v8.1.0+5; OQ8 device_manager.go own-commit due to upstream/any-modernization overlap; audio/PTT v8.1.0+1 and APP_BASE_PATH v8.1.0+1 subsumed by upstream)
- slice 4: chatwoot lockstep cutover gateway-side wiring (8 CHATWOOT_* env vars in Helm + configmap; /chatwoot/webhook route order verified; chatwoot-app Rails cutover documented as separate-repo follow-up)
- slice 5: webhook taxonomy + env audit (docs/webhook-payload.md union of upstream events + fork's history_sync_complete; WHATSAPP_WEBHOOK_INCLUDE_OUTGOING marked deprecated; is_from_me echo-suppression documented)
- fix(webhook): recovered chat_name + sender_name payload fields (v8.1.0+1) missed during slice 6 sweep

### Known follow-ups (out of scope for this upgrade)
- chatwoot-app Rails-side cutover PR (Channel::Whatsapp::Provider rewire)
- Paired-phone validation: trigger each event from staging phone; confirm receipt at test webhook
- Cleanup: usecase callers of new info_cache helpers (left dormant but build-green per Slice 6 agent note)

## [v8.1.2+1] - 2026-01-26 (Synced with upstream v8.1.2)

### Upstream Changes
- feat: add webhook events for newsletters and group.joined
- fix: react to other users' messages by looking up IsFromMe from database (#535)
- fix: webhook event whitelist filtering for groups and proper event names (#539)
- fix(security): prevent cross-device data leak in chat message queries (#525)
- fix(device): sort device list by created_at for stable UI ordering (#528)
- fix: store phone-sent messages in chat history (issue #526) (#530)
- chore: update dependencies (golang.org/x/text to v0.33.0, app version to v8.1.2)

### Fork Changes
- chore: update whatsmeow to latest (v0.0.0-20260126173513-4dbbef8d4d4a)
- fix(docker): add mailcap package for MIME types database

## [v8.1.0+7] - 2026-01-20

### Fixed
- fix(utils): normalize Brazilian phone numbers to prevent duplicate contacts
  - Add ValidateAndNormalizeJID function that handles Brazilian 9-digit mobile normalization
  - Update all callers across send, chat, group, message, newsletter, and user usecases
  - Mark ValidateJidWithLogin as deprecated in favor of the new function

## [v8.1.0+6] - 2026-01-18

### Fixed
- fix(history-sync): resolve LID duplicate chats and context cancellation
  - Add dedicated context with 5s timeout for LID resolution to prevent context cancellation errors
  - Add NormalizeJIDFromLIDWithContext helper for isolated LID lookups
  - Add MergeLIDChat to chatstorage for deduplicating chats with same sender but different JID formats
  - Add post-sync deduplication to merge LID chats after history sync

## [v8.1.0+5] - 2026-01-17

### Fixed
- fix(utils): derive image extension from Content-Type for S3 URLs

## [v8.1.0+4] - 2026-01-15

### Added
- feat(whatsapp): enable full history sync and ON_DEMAND capability
- feat(whatsapp): handle unavailable messages from linked devices
- feat(whatsapp): process ON_DEMAND history sync responses
- feat: add logs directory to .gitignore and create .keep file

### Fixed
- fix(whatsapp): normalize chat_id from LID to phone number in webhook

### Changed
- chore: update dependencies for go.mau.fi/whatsmeow and golang.org/x packages

## [v8.1.0+3] - 2026-01-13

### Added
- feat(proxy): add SOCKS5/HTTP/HTTPS proxy support for WhatsApp connections
- feat(proxy): display external proxy IP in device card UI

### Fixed
- fix(webhook): include caption in payload when auto-downloading media (image, video, video_note)

## [v8.1.0+2] - 2026-01-08

### Added
- feat(cache): add short-term caching for info requests
- feat(webhook): update events list to include history_sync_complete and improve documentation

### Fixed
- fix(cache): cache error responses to prevent repeated API calls
- fix(send): use LID for message delivery with targeted approach
- Various CI workflow fixes for tag patterns and multi-arch builds

### Changed
- refactor(workflow): trigger Helm chart release on version tags only

## [v8.1.0+1] - 2025-01-07

### Added
- feat(helm): add gowa Helm chart for Kubernetes deployment
- feat(webhook): add chat_name to outgoing message payload
- feat(chat): add sender_name field for group message contacts
- feat(whatsapp): add history sync webhook notification
- feat(audio): add OGG Opus conversion for PTT voice notes
- feat(whatsapp): include is_from_me in webhook payload
- feat: add multi-device support guide documentation
- feat: add waveform generation for audio messages
- feat: enhance audio handling with MIME type resolution and duration retrieval

### Fixed
- fix(whatsapp): debounce history sync webhook to wait for all events
- fix(login): use background context for QR channel
- fix(device.go): Fix DeviceMiddleware to allow if APP_BASE_PATH is changed

### Changed
- Updated GitHub Actions workflows to support fork versioning (v8.1.0+1 format)
- Added chart-releaser workflow for Helm chart releases

