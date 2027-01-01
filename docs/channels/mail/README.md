---
title: "Mail Channel"
description: "Connect PicoClaw to a mailbox over IMAP and send threaded replies over SMTP, with optional attachments and OAuth2 authentication."
---
# ✉️ Mail Channel

PicoClaw can talk over e-mail. It reads a mailbox over IMAP (IDLE push when the server supports it, polling otherwise) and answers over SMTP, threading each reply onto the mail it answers. It works with Gmail, Outlook, Fastmail, or any self-hosted IMAP/SMTP server.

## 🛠️ Build

Mail is opt-in: it is **not** included in the default build. Build a custom
binary with `custom_channels` and the `channel_mail` tag:

```bash
make build GO_BUILD_TAGS='goolm,stdjson,custom_channels,channel_mail'
```

Because `custom_channels` switches to an explicit channel set, add every other
`channel_<name>` tag you need to the same `GO_BUILD_TAGS` list; see
[Custom Builds](../../guides/custom-builds).

## 🚀 Quick Start

**1. Add the channel to `~/.picoclaw/config.json`** (no secrets here):

```json
{
  "channel_list": {
    "mail": {
      "enabled": true,
      "type": "mail",
      "allow_from": ["alice@example.org", "@example.com"],
      "settings": {
        "imap_host": "imap.example.com",
        "smtp_host": "smtp.example.com",
        "username": "bot@example.com"
      }
    }
  }
}
```

**2. Put the password in `~/.picoclaw/.security.yml`** (keep it out of `config.json` and out of version control, and restrict it with `chmod 600`):

```yaml
channel_list:
  mail:
    settings:
      password: "app-password"
```

Alternatively export it as an environment variable, which takes precedence: `PICOCLAW_CHANNELS_MAIL_PASSWORD`. The same applies to `smtp_password` and `oauth_token`.

The value in `.security.yml` can also be a reference instead of the literal secret, for instance `password: "file://mail-password"` to read it from a file (the path is relative to the config directory, handy for mounted Docker/Kubernetes secrets). Encrypted `enc://` values are resolved by the same mechanism as for the other channels; see the [security configuration guide](../../security/security_configuration). Saving the config never writes these fields back to `config.json`.

**3. Start the gateway:**

```bash
picoclaw gateway
```

**4. Send a mail** from an allowed address to the mailbox. The reply arrives in the same thread. Each correspondent has one conversation (session), whatever the subject.

> `allow_from` is **mandatory**, but the `From` header alone is trivially forged. By default the channel only accepts a sender when the receiving MTA's topmost `Authentication-Results` header records `dmarc=pass` or `dkim=pass` aligned with the `From` domain; a missing header is treated as unauthenticated and dropped. Set `allow_unauthenticated: true` only when your MTA/delivery setup is trusted and does not add that header. Mail content is untrusted input even after authentication: keep tools and exec behind the provider's normal approval/sandboxing controls.

---

## ⚙️ Settings

| Field | Default | Description |
|-------|---------|-------------|
| `imap_host` | – | IMAP server (required) |
| `imap_port` | `993` (`143` with `imap_plaintext`) | IMAP port; implicit TLS |
| `imap_folder` | `INBOX` | Mailbox folder to watch |
| `imap_plaintext` | `false` | Talk IMAP without TLS. Credentials are sent in cleartext, so non-loopback hosts also require `allow_insecure` |
| `allow_insecure` | `false` | Explicitly allow cleartext IMAP credentials to a non-loopback host (local bridges and tests only; see warning below) |
| `smtp_host` | – | SMTP server (required) |
| `smtp_port` | `587` | `465` or `smtp_implicit_tls` use implicit TLS; otherwise STARTTLS is used whenever the server offers it |
| `smtp_implicit_tls` | `false` | Force implicit TLS on a non-465 port |
| `username` | – | IMAP login; also the sender address when it is an address |
| `password` | – | IMAP password. **Secret: never in `config.json`** |
| `smtp_username`, `smtp_password` | `username`, `password` | Separate SMTP credentials. `smtp_password` is a **secret** |
| `oauth_token` | – | OAuth2 access token. When set, XOAUTH2 replaces the passwords. **Secret** |
| `from_address` | `username` | Sender address, e.g. `Support <support@example.com>` |
| `allow_unauthenticated` | `false` | Accept mail when the receiving MTA did not add a passing, aligned `dmarc=pass`/`dkim=pass` in the topmost `Authentication-Results` (only for a trusted local MTA or local delivery) |
| `default_subject` | `PicoClaw` | Subject for mails that do not answer another mail |
| `poll_interval_secs` | `60` | Polling period when the server has no IDLE |
| `idle_timeout_secs` | `1740` | IDLE is re-issued this often (29 min, per RFC 2177). The IMAP library additionally renews it every 28 min, so the effective period is the smaller of the two |
| `observer_mode` | `false` | Read-only shared-mailbox mode; only dispatches mail addressed to the bot (To/Cc/Delivered-To/X-Original-To), see below |
| `plain_text_only` | `false` | Send `text/plain` only, no HTML part |
| `max_attachment_bytes` | `10485760` | Cap, in total, for attachments in either direction |
| `max_message_bytes` | `26214400` | Inbound message cap (25 MiB); larger messages are skipped using `RFC822.SIZE` before downloading, and oversized text parts are rejected |

`password`, `smtp_password` and `oauth_token` are secrets: supply them through `.security.yml` (`channel_list.mail.settings.*`) or the `PICOCLAW_CHANNELS_MAIL_PASSWORD`, `..._SMTP_PASSWORD` and `..._OAUTH_TOKEN` environment variables. See the [security configuration guide](../../security/security_configuration).

> ⚠️ **Cleartext IMAP:** `imap_plaintext: true` sends the IMAP password or XOAUTH2 bearer token without TLS. It is accepted only for loopback hosts; any other host additionally requires `allow_insecure: true`, which should be reserved for a trusted local bridge or private tunnel.

---

## 📥 Reading the mailbox

- **IDLE with polling fallback.** The server's capabilities are checked after login; without `IDLE` (or when an IDLE attempt fails) the channel polls every `poll_interval_secs` without reconnecting.
- **Reconnection.** A dropped connection is retried with exponential backoff, 1 s doubling up to 1 min. Mail that arrived meanwhile is fetched on reconnect. `Stop` honors its context and closes the active IMAP connection, so a stalled server cannot block shutdown or config reload.
- **UID threshold.** On the first connection the channel records `UIDNEXT` and from then on only fetches `UID threshold:*`, advancing the threshold. If the server changes `UIDVALIDITY` the cursor starts over.
- **Deduplication.** Messages are also de-duplicated by `Message-ID` in memory. A mail without one gets a stable synthetic ID (SHA-256 over host, user, folder, `UIDVALIDITY` and UID); synthetic IDs are never put in reply headers.
- **Size limits.** `max_message_bytes` (default 25 MiB) caps inbound messages: `RFC822.SIZE` is checked before downloading the body, oversized messages are skipped and logged, and text bodies are read with the same limit. `max_attachment_bytes` caps attachments (as a total in both directions).
- **Batches.** Mail is downloaded 10 messages at a time, so a large backlog does not exhaust memory.

### Active mode (default) and `observer_mode`

| | Active | `observer_mode` |
|-|--------|-----------------|
| At start | Reads every **unseen** mail | Ignores the whole backlog, starts at `UIDNEXT` |
| Fetch | `BODY.PEEK[]`, then marks `\Seen` after the message is dispatched | `BODY.PEEK[]`; the mailbox is selected read-only and no flag is ever written |
| Use it when | The mailbox belongs to the bot | A person also reads the mailbox |

In `observer_mode` the channel only dispatches mail addressed to the bot address (`from_address`, or the address in `username`): `To`, `Cc`, `Delivered-To`, `X-Original-To`, `Resent-To` and `Resent-Cc` are checked. Mail intended for other people in a shared mailbox is ignored. If the mailbox delivers to an alias that is not the configured bot address, make `from_address` that alias or use a dedicated folder.

### What the agent sees

```
Subject: <subject>

<body>
```

The body is the `text/plain` part; failing that the HTML part with its markup removed; failing that the first text attachment. Other attachments are saved under `<workspace>/attachments/<message-id>/`, announced as `[file: name]` and handed to the agent as media. Attachments beyond `max_attachment_bytes` are skipped and the agent is told how many.

If the body starts with `/` or `!`, the command is passed through without the `Subject:` prefix so slash commands such as `/help`, `/new` and `/stop` work over mail. The subject stays available in the message context for threaded replies.

---

## 🔐 Who may write

`allow_from` entries are matched case-insensitively:

| Entry | Matches |
|-------|---------|
| `alice@example.org` | that address |
| `@example.org` or `example.org` | any address at exactly that domain (not subdomains) |
| `*` | everyone |

Further guards, all applied before anything reaches the agent:

- **Outbound recipients must also be allowed**: replies and messages sent by the agent can only go to an address matching `allow_from` (including the honored `Reply-To`), so a mailbox cannot be abused as a relay to arbitrary recipients. `allow_from: ["*"]` intentionally allows any recipient. Failed sends return a permanent `ErrSendFailed`.

- **`Reply-To` is honored only if it is allowed too**; otherwise the answer goes to `From`. A permitted sender cannot redirect replies to an arbitrary address.
- **Automated mail is dropped**: `Auto-Submitted` other than `no`, `Precedence: bulk|list|junk`, and bounces from `mailer-daemon`/`postmaster`. Replies carry `Auto-Submitted: auto-generated` so other bots do the same. This prevents mail loops.
- **Sender authentication is required by default**: the topmost `Authentication-Results` must record an aligned `dmarc=pass` or `dkim=pass`; a missing header is rejected unless `allow_unauthenticated` is set. Explicit `spf=fail`, `dkim=fail` or `dmarc=fail` results are always dropped. SPF alone is not treated as aligned sender authentication.
- **Header injection is prevented**: line breaks in subjects are flattened so a sender cannot inject headers into replies.

---

## 📤 Replies

Replies are `multipart/alternative` with the agent's Markdown as plain text and rendered HTML (raw HTML in the Markdown is dropped), wrapped in `multipart/mixed` when files are attached. `In-Reply-To` and `References` use `<angle-bracketed>` IDs, and the subject becomes `Re: …`.

---

## 🔑 OAuth2 (XOAUTH2)

Set `oauth_token` and the channel authenticates with XOAUTH2 on both IMAP and SMTP. The token is static in the config; to rotate it, embed the channel and call `SetTokenSource` with a function that returns a fresh token, which is consulted on every IMAP login and SMTP send. Calling `SetTokenSource` enables XOAUTH2 even when no static `oauth_token` is configured.

Gmail no longer accepts the account password: use an **app password** (requires 2-step verification) or OAuth2.

## Not included

Gmail push notifications (Pub/Sub), OAuth2 token refresh and acquisition, and the web UI form.
