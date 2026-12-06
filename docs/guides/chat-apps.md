---
description: "Connect PicoClaw to chat apps: Telegram, Discord, Slack, Matrix, Feishu, WeCom, Weixin, QQ, LINE, MQTT, and more."
title: "Chat Apps Configuration"
---
# 💬 Chat Apps Configuration

> Back to [Guides](./)

## 💬 Chat Apps

Talk to your picoclaw through Telegram, Discord, WhatsApp, Matrix, QQ, DingTalk, LINE, WeCom, Feishu, Slack, IRC, OneBot, MQTT, MaixCam, or Pico (native protocol)

> **Note**: Channels that rely on HTTP callbacks share a single Gateway HTTP server (`gateway.host`:`gateway.port`, default `127.0.0.1:18790`). Socket/stream-based channels such as Feishu, DingTalk, and WeCom do not rely on the shared webhook server for inbound delivery.

| Channel              | Difficulty         | Description                                           | Documentation                                                                                                    |
| -------------------- | ------------------ | ----------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------- |
| **Telegram**         | ⭐ Easy            | Recommended, voice-to-text, long polling (no public IP needed) | [Docs](../channels/telegram/)                                                                  |
| **Discord**          | ⭐ Easy            | Socket Mode, group/DM support, rich bot ecosystem     | [Docs](../channels/discord/)                                                                           |
| **WhatsApp**         | ⭐⭐⭐ Advanced    | Official Business Cloud API (webhook); legacy QR/bridge deprecated | [Docs](#whatsapp)                                                                                     |
| **Weixin**           | ⭐ Easy            | Native QR scan (Tencent iLink API)                    | [Docs](#weixin)                                                                            |
| **Slack**            | ⭐ Easy            | **Socket Mode** (no public IP needed), enterprise     | [Docs](../channels/slack/)                                                                             |
| **Matrix**           | ⭐⭐ Medium        | Federated protocol, self-hosting supported            | [Docs](../channels/matrix/)                                                                            |
| **QQ**               | ⭐⭐ Medium        | Official bot API, Chinese community                   | [Docs](../channels/qq/)                                                                                |
| **DingTalk**         | ⭐⭐ Medium        | Stream mode (no public IP needed), enterprise         | [Docs](../channels/dingtalk/)                                                                          |
| **LINE**             | ⭐⭐⭐ Advanced    | HTTPS Webhook required                                | [Docs](../channels/line/)                                                                              |
| **WeCom (企业微信)** | ⭐⭐⭐ Advanced    | Official AI Bot over WebSocket, streaming + media     | [Docs](../channels/wecom/) |
| **Feishu (飞书)**    | ⭐⭐⭐ Advanced    | Enterprise collaboration, feature-rich                | [Docs](../channels/feishu/)                                                                            |
| **IRC**              | ⭐⭐ Medium        | Server + TLS configuration                            | [Docs](#irc)                                                                                                     |
| **OneBot**           | ⭐⭐ Medium        | NapCat/Go-CQHTTP compatible, community ecosystem      | [Docs](../channels/onebot/)                                                                            |
| **MQTT**             | ⭐ Easy            | Any MQTT client via broker pub/sub                    | [Docs](../channels/mqtt/)                                                                              |
| **MaixCam**          | ⭐ Easy            | Hardware integration channel for Sipeed AI cameras    | [Docs](../channels/maixcam/)                                                                           |
| **Pico**             | ⭐ Easy            | Native PicoClaw protocol channel                      | [Docs](../channels/pico/)                                                                                        |

## Outbound-only channels

An **outbound-only channel** is an enabled channel that PicoClaw can use as a `message` target but that never starts an agent turn for incoming messages. Use it when one chat app is your control surface (for example Telegram) and another is only a destination (for example a Discord announcements channel).

### Supported channels

The pattern applies to channels that:

- enforce `allow_from` on inbound messages, and
- have an outbound sender, so the `message` tool can deliver to them.

Check the channel page under `docs/channels/<name>/README.md`: if it documents `allow_from`, inbound traffic can be blocked. Bidirectional chat channels that can deliver replies generally also expose an outbound sender, so the `message` tool can deliver proactively, subject to platform limits. Some channels are outbound-only by design, such as the optional `slack_webhook` and `teams_webhook` channels; they have no inbound path and do not need this workaround. See [Custom Builds](custom-builds.md) for those build tags.

### Make a bidirectional channel outbound-only

Keep the channel enabled so its worker and sender stay available, then set `allow_from` to an ID that cannot match a real sender. Do **not** use an empty list: empty means "allow everyone".

```json
{
  "channel_list": {
    "telegram": {
      "enabled": true,
      "type": "telegram",
      "allow_from": ["YOUR_TELEGRAM_USER_ID"],
      "settings": {
        "token": "YOUR_TELEGRAM_BOT_TOKEN"
      }
    },
    "discord": {
      "enabled": true,
      "type": "discord",
      "allow_from": ["0"],
      "settings": {
        "token": "YOUR_DISCORD_BOT_TOKEN"
      }
    }
  }
}
```

In this example:

- Telegram is the control channel. Only your Telegram user ID can trigger the agent.
- Discord stays connected and can send messages, but every inbound Discord message is dropped by the allowlist before it reaches the agent. `"0"` is not a valid Discord user ID, so no real user matches it.

If you want only yourself to be able to trigger the bot on the destination channel, use your own platform user ID instead of `"0"`.

### Send to the outbound-only channel

From the control channel, ask the agent to use the `message` tool with the destination channel and chat ID:

```json
{
  "content": "Deploy finished.",
  "channel": "discord",
  "chat_id": "123456789012345678"
}
```

`channel` is the key under `channel_list`, not necessarily the channel `type` (custom channel names can differ). `chat_id` is the platform-specific destination: a Discord channel ID, a Slack channel ID, a Telegram chat ID, or a webhook target name for native output-only webhook channels. The gateway must be running, and the `message` tool must be enabled (`tools.message.enabled`, default `true`). See [Messaging tools](../tools/messaging.md) for the full `message` tool reference.

### Caveats

- `allow_from: []` means "allow all", not "deny all". Use a non-matching sentinel such as `"0"` on numeric-ID platforms.
- `allow_from` filters inbound messages only. It does not restrict outbound sends, but the bot still needs the permissions required to post in the destination.
- Inbound messages are dropped, not queued. The agent cannot use them as context.
- Some channels may still answer protocol-level interactions (for example Discord slash commands) with a denial message. For absolute silence, use a native output-only channel or do not grant the interaction scope.
- `group_trigger.mention_only` is not a substitute: it filters group messages and still responds when the bot is mentioned or receives a DM.
- `enabled: false` disables both directions. The channel must stay enabled for outbound delivery.

<a id="telegram"></a>
<details>
<summary><b>Telegram</b> (Recommended)</summary>

**1. Create a bot**

* Open Telegram, search `@BotFather`
* Send `/newbot`, follow prompts
* Copy the token

**2. Configure**

```json
{
  "channel_list": {
    "telegram": {
      "enabled": true,
      "type": "telegram",
      "token": "YOUR_BOT_TOKEN",
      "allow_from": ["YOUR_USER_ID"],
      "use_markdown_v2": false
    }
  }
}
```

> Get your user ID from `@userinfobot` on Telegram.

**3. Run**

```bash
picoclaw gateway
```

**4. Telegram command menu (auto-registered at startup)**

PicoClaw now keeps command definitions in one shared registry. On startup, Telegram will automatically register supported bot commands (for example `/start`, `/help`, `/show`, `/list`, `/use`) so command menu and runtime behavior stay in sync.
Telegram command menu registration remains channel-local discovery UX; generic command execution is handled centrally in the agent loop via the commands executor.

If command registration fails (network/API transient errors), the channel still starts and PicoClaw retries registration in the background.

You can also inspect skills and MCP servers directly from Telegram:

- `/list skills`
- `/list mcp`
- `/show mcp <server>`
- `/use <skill> <message>`
- `/use <skill>` and then send the actual request in the next message
- `/use clear`

When you send a command that needs a sub-command (for example `/list`), the usage reply includes inline-keyboard buttons for the sub-commands that can run without arguments. Tapping one runs the equivalent slash command, so you do not have to type it again.

Sending `/use` without arguments replies with a paginated skill picker. Tapping a skill runs `/use <skill>` and arms that skill for your next message.

Sending `/switch model` (or `/list models`) replies with a paginated model picker. Tapping a model runs `/switch model <index>` and switches to it immediately.

**4. Advanced Formatting**
You can set use_markdown_v2: true to enable enhanced formatting options. This allows the bot to utilize the full range of Telegram MarkdownV2 features, including nested styles, spoilers, and custom fixed-width blocks.

</details>

<a id="discord"></a>
<details>
<summary><b>Discord</b></summary>

**1. Create a bot**

* Go to <https://discord.com/developers/applications>
* Create an application → Bot → Add Bot
* Copy the bot token

**2. Enable intents**

* In the Bot settings, enable **MESSAGE CONTENT INTENT**
* (Optional) Enable **SERVER MEMBERS INTENT** if you plan to use allow lists based on member data

**3. Get your User ID**
* Discord Settings → Advanced → enable **Developer Mode**
* Right-click your avatar → **Copy User ID**

**4. Configure**

```json
{
  "channel_list": {
    "discord": {
      "enabled": true,
      "type": "discord",
      "token": "YOUR_BOT_TOKEN",
      "allow_from": ["YOUR_USER_ID"]
    }
  }
}
```

**5. Invite the bot**

* OAuth2 → URL Generator
* Scopes: `bot`
* Bot Permissions: `Send Messages`, `Read Message History`
* Open the generated invite URL and add the bot to your server

**Optional: Group trigger mode**

By default the bot responds to all messages in a server channel. To restrict responses to @-mentions only, add:

```json
{
  "channel_list": {
    "discord": {
      "group_trigger": { "mention_only": true }
    }
  }
}
```

You can also trigger by keyword prefixes (e.g. `!bot`):

```json
{
  "channel_list": {
    "discord": {
      "group_trigger": { "prefixes": ["!bot"] }
    }
  }
}
```

**6. Run**

```bash
picoclaw gateway
```

</details>

<a id="whatsapp"></a>
<details>
<summary><b>WhatsApp</b> (official Business Cloud API)</summary>

PicoClaw uses Meta's official **WhatsApp Business Cloud API** for WhatsApp. It needs a Meta Business account, a dedicated business phone number, and a public HTTPS URL so Meta can deliver webhooks. No QR code, Node.js bridge, or third-party WhatsApp library is involved.

> **Deprecated:** the whatsmeow client (`type: "whatsapp_native"`) and the WebSocket bridge (`type: "whatsapp"`) remain available for existing installations, but both are unofficial and can get a number banned. New deployments should use `type: "whatsapp_cloud"`.

**1. Create the Meta app**

1. Create an app at [developers.facebook.com/apps](https://developers.facebook.com/apps) with the "Connect with customers through WhatsApp" use case.
2. Link a WhatsApp Business Account (WABA) and a business phone number.
3. Copy the **Phone Number ID** (numeric, not the phone number), a **permanent System User access token**, the **App Secret**, and choose a random **Verify Token**.

**2. Configure PicoClaw**

Keep the non-secret fields in `config.json`:

```json
{
  "channel_list": {
    "whatsapp_cloud": {
      "enabled": true,
      "type": "whatsapp_cloud",
      "allow_from": ["15551234567"],
      "settings": {
        "phone_number_id": "123456789012345",
        "webhook_path": "/webhook/whatsapp_cloud",
        "api_version": "v20.0"
      }
    }
  }
}
```

Store the credentials in `.security.yml`, next to `config.json` (for example `~/.picoclaw/.security.yml`):

```yaml
channel_list:
  whatsapp_cloud:
    settings:
      access_token: "EAA..."
      app_secret: "0123456789abcdef0123456789abcdef"
      verify_token: "a-long-random-string"
```

Restrict the file and keep it out of version control:

```bash
chmod 600 ~/.picoclaw/.security.yml
```

`allow_from` contains `wa_id` values (country code, digits only). An empty list accepts every sender; `["*"]` does the same explicitly. Credentials can also come from environment variables, which take precedence over both files: `PICOCLAW_CHANNELS_WHATSAPP_CLOUD_PHONE_NUMBER_ID`, `..._ACCESS_TOKEN`, `..._APP_SECRET`, and `..._VERIFY_TOKEN`.

**3. Expose the gateway webhook**

The webhook is mounted on the shared gateway HTTP server (default `127.0.0.1:18790`). Expose it through Cloudflare Tunnel, ngrok, or a reverse proxy with TLS:

```bash
cloudflared tunnel --url http://localhost:18790
```

**4. Register the webhook in Meta**

In the Meta App Dashboard → WhatsApp → Configuration, set:

- **Callback URL:** `https://<your-public-host>/webhook/whatsapp_cloud`
- **Verify Token:** the same value as `verify_token` in `.security.yml` (or the `..._VERIFY_TOKEN` environment variable)

Click **Verify and save**, then subscribe to the **messages** webhook field. Meta verifies the GET handshake and signs every delivery with `X-Hub-Signature-256`; PicoClaw rejects unsigned or mismatched payloads.

**5. Run**

```bash
picoclaw gateway
```

**What is supported**

- Inbound text, image, audio/voice note, video, document, sticker, location, contact, button, and interactive replies.
- Inbound media is downloaded through the Graph media endpoint and passed to the normal PicoClaw media pipeline.
- Outbound text, image, audio, video, and document (streamed upload, no full-file buffering).
- Replies outside Meta's 24-hour customer service window fail with an explicit error: a pre-approved template is required. Template sending is not implemented yet.

**Legacy configuration (deprecated)**

The old clients keep working for existing configs:

- `type: "whatsapp_native"` + `settings.use_native: true`: whatsmeow, QR pairing of a personal number. Requires building with `-tags whatsapp_native`.
- `type: "whatsapp"` + `settings.bridge_url`: external WebSocket bridge.

</details>

<a id="weixin"></a>
<details>
<summary><b>Weixin</b> (WeChat Personal)</summary>

PicoClaw supports connecting to your personal WeChat account using the official Tencent iLink API.

**1. Login**

Run the interactive QR login flow:
```bash
picoclaw auth weixin
```
Scan the printed QR code with your WeChat mobile app. On success, the token is saved to your config.

**2. Configure**

(Optional) Update `allow_from` with your WeChat User ID to restrict who can message the bot:
```json
{
  "channel_list": {
    "weixin": {
      "enabled": true,
      "type": "weixin",
      "token": "YOUR_TOKEN",
      "allow_from": ["YOUR_USER_ID"]
    }
  }
}
```

**3. Run**
```bash
picoclaw gateway
```

</details>

<a id="qq"></a>
<details>
<summary><b>QQ</b></summary>

**Quick setup (recommended)**

QQ Open Platform provides a one-click setup page for OpenClaw-compatible bots:

1. Open [QQ Bot Quick Start](https://q.qq.com/qqbot/openclaw/index.html) and scan the QR code to log in
2. A bot is created automatically — copy the **App ID** and **App Secret**
3. Configure PicoClaw:

```json
{
  "channel_list": {
    "qq": {
      "enabled": true,
      "type": "qq",
      "app_id": "YOUR_APP_ID",
      "app_secret": "YOUR_APP_SECRET",
      "allow_from": []
    }
  }
}
```

4. Run `picoclaw gateway` and open QQ to chat with your bot

> The App Secret is only shown once. Save it immediately — viewing it again will force a reset.
>
> Bots created via the quick setup page are initially for the creator only and do not support group chats. To enable group access, configure sandbox mode on the [QQ Open Platform](https://q.qq.com/).

**Manual setup**

If you prefer to create the bot manually:

* Log in at [QQ Open Platform](https://q.qq.com/) to register as a developer
* Create a QQ bot — customize its avatar and name
* Copy the **App ID** and **App Secret** from the bot settings
* Configure as shown above and run `picoclaw gateway`

</details>

<a id="dingtalk"></a>
<details>
<summary><b>DingTalk</b></summary>

**1. Create a bot**

* Go to [Open Platform](https://open.dingtalk.com/)
* Create an internal app
* Copy Client ID and Client Secret

**2. Configure**

```json
{
  "channel_list": {
    "dingtalk": {
      "enabled": true,
      "type": "dingtalk",
      "client_id": "YOUR_CLIENT_ID",
      "client_secret": "YOUR_CLIENT_SECRET",
      "allow_from": []
    }
  }
}
```

> Set `allow_from` to empty to allow all users, or specify DingTalk user IDs to restrict access.

**3. Run**

```bash
picoclaw gateway
```
</details>

<a id="matrix"></a>
<details>
<summary><b>Matrix</b></summary>

**1. Prepare bot account**

* Use your preferred homeserver (e.g. `https://matrix.org` or self-hosted)
* Create a bot user and obtain its access token

**2. Configure**

```json
{
  "channel_list": {
    "matrix": {
      "enabled": true,
      "type": "matrix",
      "homeserver": "https://matrix.org",
      "user_id": "@your-bot:matrix.org",
      "access_token": "YOUR_MATRIX_ACCESS_TOKEN",
      "allow_from": []
    }
  }
}
```

**3. Run**

```bash
picoclaw gateway
```

For full options (`device_id`, `join_on_invite`, `group_trigger`, `placeholder`, `reasoning_channel_id`), see [Matrix Channel Configuration Guide](../channels/matrix/).

</details>

<a id="line"></a>
<details>
<summary><b>LINE</b></summary>

**1. Create a LINE Official Account**

- Go to [LINE Developers Console](https://developers.line.biz/)
- Create a provider → Create a Messaging API channel
- Copy **Channel Secret** and **Channel Access Token**

**2. Configure**

```json
{
  "channel_list": {
    "line": {
      "enabled": true,
      "type": "line",
      "channel_secret": "YOUR_CHANNEL_SECRET",
      "channel_access_token": "YOUR_CHANNEL_ACCESS_TOKEN",
      "webhook_path": "/webhook/line",
      "allow_from": []
    }
  }
}
```

> LINE webhook is served on the shared Gateway server (`gateway.host`:`gateway.port`, default `127.0.0.1:18790`).

**3. Set up Webhook URL**

LINE requires HTTPS for webhooks. Use a reverse proxy or tunnel:

```bash
# Example with ngrok (gateway default port is 18790)
ngrok http 18790
```

Then set the Webhook URL in LINE Developers Console to `https://your-domain/webhook/line` and enable **Use webhook**.

**4. Run**

```bash
picoclaw gateway
```

> In group chats, the bot responds only when @mentioned. Replies quote the original message.

</details>

<a id="wecom"></a>
<details>
<summary><b>WeCom (企业微信)</b></summary>

PicoClaw now exposes WeCom as a single AI Bot channel over WebSocket.
No public webhook callback URL is required.

See [WeCom Configuration Guide](../channels/wecom/) for the full configuration reference and migration notes.

**Quick Setup - Recommended**

**1. Authenticate**

```bash
picoclaw auth wecom
```

This command shows a QR code, waits for approval in WeCom, and writes `bot_id` + `secret` into `channels.wecom`.

**2. Configure manually if needed**

```json
{
  "channel_list": {
    "wecom": {
      "enabled": true,
      "type": "wecom",
      "bot_id": "YOUR_BOT_ID",
      "secret": "YOUR_SECRET",
      "websocket_url": "wss://openws.work.weixin.qq.com",
      "send_thinking_message": true,
      "allow_from": [],
      "reasoning_channel_id": ""
    }
  }
}
```

**3. Run**

```bash
picoclaw gateway
```

> Legacy `wecom_app` and `wecom_aibot` entries are replaced by the unified `channels.wecom` config in this branch.

</details>

<a id="feishu"></a>
<details>
<summary><b>Feishu (Lark)</b></summary>

PicoClaw connects to Feishu via WebSocket/SDK mode — no public webhook URL or callback server needed.

**1. Create an app**

* Go to [Feishu Open Platform](https://open.feishu.cn/) and create an application
* In the app settings, enable the **Bot** capability
* Create a version and publish the app (the app must be published to take effect)
* Copy the **App ID** (starts with `cli_`) and **App Secret**

**2. Configure**

```json
{
  "channel_list": {
    "feishu": {
      "enabled": true,
      "type": "feishu",
      "app_id": "cli_xxx",
      "app_secret": "YOUR_APP_SECRET",
      "allow_from": []
    }
  }
}
```

Optional fields: `encrypt_key` and `verification_token` for event encryption (recommended for production).

**3. Run and chat**

```bash
picoclaw gateway
```

Open Feishu, search for your bot name, and start chatting. You can also add the bot to a group — use `group_trigger.mention_only: true` to only respond when @mentioned.

For full options, see [Feishu Channel Configuration Guide](../channels/feishu/).

</details>

<a id="slack"></a>
<details>
<summary><b>Slack</b></summary>

**1. Create a Slack app**

* Go to [Slack API](https://api.slack.com/apps) and create a new app
* Under **OAuth & Permissions**, add bot scopes: `chat:write`, `app_mentions:read`, `im:history`, `im:read`, `im:write`
* Install the app to your workspace
* Copy the **Bot Token** (`xoxb-...`) and **App-Level Token** (`xapp-...`, enable Socket Mode to get this)

**2. Configure**

```json
{
  "channel_list": {
    "slack": {
      "enabled": true,
      "type": "slack",
      "bot_token": "xoxb-YOUR-BOT-TOKEN",
      "app_token": "xapp-YOUR-APP-TOKEN",
      "allow_from": []
    }
  }
}
```

**3. Run**

```bash
picoclaw gateway
```

</details>

<a id="irc"></a>
<details>
<summary><b>IRC</b></summary>

**1. Configure**

```json
{
  "channel_list": {
    "irc": {
      "enabled": true,
      "type": "irc",
      "settings": {
        "server": "irc.libera.chat:6697",
        "tls": true,
        "nick": "picoclaw-bot",
        "user": "",
        "real_name": "",
        "channels": ["#your-channel"],
        "password": "",
        "nickserv_password": "",
        "sasl_user": "",
        "sasl_password": "",
        "request_caps": []
      },
      "allow_from": []
    }
  }
}
```

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `server` | Yes | — | IRC server address in `host:port` format |
| `tls` | No | `false` | Enable TLS. Recommended for port 6697 |
| `nick` | Yes | — | Bot's IRC nickname |
| `user` | No | same as `nick` | IRC username (the ident field). Defaults to `nick` when empty |
| `real_name` | No | `""` | Real name field shown in `/whois`. Defaults to `nick` when empty |
| `channels` | Yes | — | List of IRC channels to join on connect (e.g. `["#general"]`) |
| `password` | No | — | Server password (for password-protected servers). Stored in `.security.yml` |
| `nickserv_password` | No | — | NickServ identify password sent on connect. Stored in `.security.yml` |
| `sasl_user` | No | — | SASL PLAIN username for SASL authentication |
| `sasl_password` | No | — | SASL PLAIN password. Stored in `.security.yml` |
| `request_caps` | No | `[]` | Additional IRCv3 capability names to request during capability negotiation |
| `allow_from` | No | `[]` | Allowlist of IRC nicks; empty means all nicks are allowed |

**2. Run**

```bash
picoclaw gateway
```

The bot connects to the IRC server, negotiates capabilities, authenticates (if configured), and joins the listed channels.

</details>

<a id="onebot"></a>
<details>
<summary><b>OneBot (QQ via OneBot protocol)</b></summary>

OneBot is an open protocol for QQ bots. PicoClaw connects to any OneBot v11 compatible implementation (e.g., [Lagrange](https://github.com/LagrangeDev/Lagrange.Core), [NapCat](https://github.com/NapNeko/NapCatQQ)) via WebSocket.

**1. Set up a OneBot implementation**

Install and run a OneBot v11 compatible QQ bot framework. Enable its WebSocket server.

**2. Configure**

```json
{
  "channel_list": {
    "onebot": {
      "enabled": true,
      "type": "onebot",
      "ws_url": "ws://127.0.0.1:8080",
      "access_token": "",
      "allow_from": []
    }
  }
}
```

| Field | Description |
|-------|-------------|
| `ws_url` | WebSocket URL of the OneBot implementation |
| `access_token` | Access token for authentication (if configured in OneBot) |
| `reconnect_interval` | Reconnect interval in seconds (default: 5) |

**3. Run**

```bash
picoclaw gateway
```

</details>

<a id="mqtt"></a>
<details>
<summary><b>MQTT</b></summary>

Any MQTT client can communicate with PicoClaw via a broker. Devices or services publish requests to the broker; PicoClaw subscribes, processes them, and publishes responses back.

**1. Configure**

```json
{
  "channel_list": {
    "mqtt": {
      "enabled": true,
      "type": "mqtt",
      "settings": {
        "broker": "ssl://your-broker:8883",
        "agent_id": "assistant",
        "topic_prefix": "/picoclaw",
        "keep_alive": 60,
        "qos": 0
      }
    }
  }
}
```

Username and password go in `~/.picoclaw/.security.yml`:

```yaml
channel_list:
  mqtt:
    settings:
      username: your_username
      password: your_password
```

**Topic format**

```
{prefix}/{agent_id}/{client_id}/request    # Client → PicoClaw
{prefix}/{agent_id}/{client_id}/response   # PicoClaw → Client
```

`client_id` is set by your client application to identify different devices or sessions.

**2. Run**

```bash
picoclaw gateway
```

**3. Test**

```bash
# Send a message
mosquitto_pub -t "/picoclaw/assistant/device1/request" \
  -m '{"text": "Hello"}'

# Subscribe to responses
mosquitto_sub -t "/picoclaw/assistant/device1/response"
```

For full configuration options see [MQTT Channel Docs](../channels/mqtt/).

</details>

<a id="slack_webhook"></a>
<details>
<summary><b>Slack Webhook (outbound-only)</b></summary>

`slack_webhook` is an **outbound-only** channel. PicoClaw can deliver messages to Slack via Incoming Webhooks, but it never receives or processes inbound messages from Slack. Use it as a notification destination alongside a bidirectional control channel.

**1. Create a Slack Incoming Webhook**

1. Go to [Slack API apps](https://api.slack.com/apps), create or open your app.
2. Navigate to **Incoming Webhooks** and enable it.
3. Click **Add New Webhook to Workspace**, select the target channel, and copy the HTTPS URL.

**2. Configure**

```json
{
  "channel_list": {
    "slack_webhook": {
      "enabled": true,
      "type": "slack_webhook",
      "settings": {
        "webhooks": {
          "default": {
            "webhook_url": "NOT_HERE",
            "username": "PicoClaw",
            "icon_emoji": ":robot_face:"
          }
        }
      }
    }
  }
}
```

Store the actual webhook URL in `~/.picoclaw/.security.yml`:

```yaml
channel_list:
  slack_webhook:
    settings:
      webhooks:
        default:
          webhook_url: "https://hooks.slack.com/services/..."
```

**Configuration fields**

| Field | Required | Description |
|-------|----------|-------------|
| `webhooks` | Yes | Map of named webhook targets. A `default` target is required |
| `webhooks.<name>.webhook_url` | Yes | HTTPS Incoming Webhook URL (must use `https://`) |
| `webhooks.<name>.username` | No | Display name override for the bot in Slack |
| `webhooks.<name>.icon_emoji` | No | Emoji override for the bot icon in Slack (e.g. `:robot_face:`) |

**3. Send a message to Slack**

Use the `message` tool from any control channel and pass the webhook target name as `chat_id` (defaults to `default` when omitted):

```
Send the deployment summary to slack_webhook
```

**4. Run**

```bash
picoclaw gateway
```

</details>

<a id="teams_webhook"></a>
<details>
<summary><b>Teams Webhook (outbound-only)</b></summary>

`teams_webhook` is an **outbound-only** channel. PicoClaw can deliver messages to Microsoft Teams via Power Automate workflow webhooks, but it never receives or processes inbound messages from Teams.

**1. Create a Teams Incoming Webhook**

1. In Microsoft Teams, open the channel or chat you want to post to.
2. Go to **Connectors** (or use Power Automate to create a workflow with an HTTP trigger) and add an **Incoming Webhook**.
3. Copy the generated HTTPS URL.

**2. Configure**

```json
{
  "channel_list": {
    "teams_webhook": {
      "enabled": true,
      "type": "teams_webhook",
      "settings": {
        "webhooks": {
          "default": {
            "webhook_url": "NOT_HERE",
            "title": "PicoClaw Notification"
          }
        }
      }
    }
  }
}
```

Store the actual webhook URL in `~/.picoclaw/.security.yml`:

```yaml
channel_list:
  teams_webhook:
    settings:
      webhooks:
        default:
          webhook_url: "https://prod-xx.westeurope.logic.azure.com/..."
```

**Configuration fields**

| Field | Required | Description |
|-------|----------|-------------|
| `webhooks` | Yes | Map of named webhook targets. A `default` target is required |
| `webhooks.<name>.webhook_url` | Yes | HTTPS Power Automate webhook URL (must use `https://`) |
| `webhooks.<name>.title` | No | Card title shown in the Teams message. Defaults to `PicoClaw Notification` |

**3. Send a message to Teams**

Use the `message` tool from any control channel and pass the webhook target name as `chat_id` (defaults to `default` when omitted):

```
Send the alert to teams_webhook
```

**4. Run**

```bash
picoclaw gateway
```

</details>
