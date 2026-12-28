# Push to ARK

Info Hub can send units and your own chat requests to the Inbox of an ARK server.
ARK's assistant then sorts each item into a project, or you file it yourself.

## Setup

1. In ARK, open **Settings > Agent access > Inbox push tokens** and create a token.
   ARK shows it once. It starts with `arki_` and can only create Inbox items and read
   the status of the items it created.
2. In Info Hub, open **Settings > ARK** and fill in:
   - **ARK server URL**, for example `https://ark.example.com`.
   - **Inbox push token**: paste the token. The field is cleared after saving and shows
     only the last four characters from then on. **Remove token** deletes it.
   - **ARK project id** (optional): send everything to one ARK project instead of your
     personal Inbox.
   - **@ARK from my chats**: turn on to send your own `@ARK` messages (see below).
3. Click **Test connection**. It shows the ARK user, the token label and the rate limits.

The token is not stored in `config/settings.local.json`. It is kept in
`config/ark-token.local.json` (ignored by Git), encrypted with Windows DPAPI for the
current Windows user (pure Go via `crypt32.dll` with `CGO_ENABLED=0`; legacy `plain`
records remain readable for lossless migration and are re-encrypted to `dpapi` on save).
On other systems the file is stored with mode `0600` (readable only by its owner).
The settings API returns only whether a token is set and its last four characters;
all ARK requests are made by the Info Hub service, never by the browser.

The URL, project and @ARK switch are saved in `config/settings.local.json` as `ark.url`,
`ark.project` and `ark.mentions`. The local YAML can also set `ark.proxy` (`auto`,
`direct` or a proxy URL), `ark.timeout_seconds`, `ark.infohub_url` (the address used
for links back to Info Hub; default is this dashboard's address),
`ark.mention_settle_seconds` (default `90`) and `ark.mention_organize_wait_seconds`
(default `900`). External edits to `config/hub.local.yaml` or `config/settings.local.json`
are hot-reloaded automatically by the background loops (every 3s).

## Push a unit

Right-click a card in Today, Explore or the graph and choose **Push to ARK**. The menu
shows the result: **Pushed to ARK**, **Already pushed to ARK**, or the error from ARK.
The item contains the title, the summary, the dates, the last eight evidence messages,
the chat name, the first sender, a link back to the unit and the unit's own tags
(not `type:`, `source:`, `channel:` or `person:`). Unit kinds map to ARK kinds:
todo -> task, topic -> idea, event, decision, question and resource keep their names,
announcement, digest and note -> note.

A pushed unit gets the tag `ark:pushed` and shows **Pushed to ARK** with a link to the
item in ARK. Pushing it again is safe: Info Hub sends the same idempotency key
(`infohub-unit-<id>`), so ARK returns the existing item instead of creating a second one.

## @ARK from your chats

With **@ARK from my chats** on, start a message with `@ARK` in any synced chat:

```text
@ARK Ask the lab for the updated GPU schedule
```

Info Hub waits for the AI organizer to file the message's conversation (up to
`ark.mention_organize_wait_seconds`, queuing it at the front of the AI queue via
`UrgentPending` wakeup), gathers the shared task context (replied message, nearby
conversation, related units and attachments), and forms a unit using AI (falling back to
deterministic rules). If the message is already filed under a unit, that unit is reused.
A message that is only `@ARK` in reply to another message (or with nearby chat context)
still pushes cleanly; only an empty message with no reply and no nearby messages is
rejected. The item records the chat, the sender, safe `http`/`https` source links
(`Original:` and `Original @ARK message:`), and the source (`feishu` for Feishu,
otherwise the source's own name).

Only your own account can trigger this, checked by account id as for `@infohub`:

- Desktop chat sources: the sender's id must be the signed-in account.
- Feishu: the sender's open_id must be the user logged in to that organization's
  `lark-cli` profile (`lark-cli contact +get-user --as user`, checked again daily).
  Set `owner_id` on an entry in `sources.lark.accounts` to fix it by hand.

Display names never count. `@ARK` messages from other people are not sent; they are
logged and listed as **ignored**. Messages sent before the switch was turned on are
never sent. Each message is sent once (key `infohub-msg-<message id>`), however often
sync reads it again.

**Settings > ARK > Recent @ARK messages** lists each request with its state:
queued, pushed (with the ARK status and a link), waiting to retry, failed, or ignored.
Requests made while ARK is not configured wait until it is.

## Errors and retries

Info Hub retries only when ARK is busy or unreachable (HTTP 429, 5xx or a network error),
reusing the same idempotency key and waiting as long as ARK's `Retry-After` asks. A
right-click push gives up after three tries and shows the error. Chat requests keep
retrying in the background with growing pauses.

Other errors are shown and not retried:

- **Token rejected**: the token is wrong, revoked or expired. Create a new one in ARK.
  Chat requests keep trying, at least ten minutes apart, so a new token picks them up.
- **Project not allowed**: the token cannot push to the configured ARK project.
- **Looks like a credential**: ARK refuses text that looks like a password or key.
  Remove it from the unit or message and push again.
- **Too large** or **invalid field**: shorten the unit or check the project id.

**Retry** next to a failed or ignored request queues it again. The sender check runs
again before anything is sent.
