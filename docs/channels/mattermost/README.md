---
description: "Connect PicoClaw to a self-hosted or cloud Mattermost server using a bot token, WebSocket events and the REST API v4."
---
> Back to [README](https://github.com/afjcjsbx/picoclaw/blob/main/README.md)

# Mattermost

PicoClaw connects to Mattermost through the REST API v4 and a single WebSocket connection. Inbound posts arrive as `posted` WebSocket events; replies, typing indicators and direct-message lookups use HTTP against your Mattermost server. There is no polling loop and no public webhook endpoint to configure.

The implementation is designed for small devices: it reuses the existing WebSocket dependency, caps response and WebSocket frame sizes, streams attachments to disk, and keeps only a fixed 1024-entry ring for post de-duplication.

## Configuration

```json
{
  "channel_list": {
    "mattermost": {
      "enabled": true,
      "type": "mattermost",
      "allow_from": ["YOUR_MATTERMOST_USER_ID"],
      "group_trigger": {
        "mention_only": true
      },
      "reasoning_channel_id": "",
      "settings": {
        "base_url": "https://chat.example.com",
        "bot_token": "[NOT_HERE]"
      }
    }
  }
}
```

`bot_token` is a secure field. Store it in `.security.yml` or provide it through the environment:

```yaml
channel_list:
  mattermost:
    settings:
      bot_token: "your-mattermost-bot-token"
```

| Field                 | Type     | Required | Description |
| --------------------- | -------- | -------- | ----------- |
| `enabled`             | bool     | Yes      | Whether to enable the Mattermost channel |
| `base_url`            | string   | Yes      | Mattermost server URL (for example `https://chat.example.com`). A trailing `/` or `/api/v4` suffix is removed automatically |
| `bot_token`           | string   | Yes      | Bot access token; stored securely |
| `allow_from`          | []string | No       | Allowed user IDs or usernames (`@alice`), or `*` for everyone. Empty allows everyone; configure at least your own ID in production |
| `group_trigger`       | object   | No       | Group/channel trigger rules. Defaults to `mention_only: true` |
| `reasoning_channel_id`| string   | No       | Optional target chat ID for reasoning output |

Environment variables:

| Variable | Field |
| --- | --- |
| `PICOCLAW_CHANNELS_MATTERMOST_BASE_URL` | `base_url` |
| `PICOCLAW_CHANNELS_MATTERMOST_BOT_TOKEN` | `bot_token` |

## Setup

1. In Mattermost, create a bot account (System Console → Integrations → Bot Accounts, or `mmctl bot create`) and copy its access token.
2. Add the bot account to the team and channels where it should participate. For direct messages, users can message the bot directly.
3. Set `base_url` to your Mattermost server URL and `bot_token` to the token above. Put the token in `.security.yml` or the environment when possible.
4. Set `allow_from` to the user IDs (or `@usernames`) allowed to talk to the agent.
5. Start PicoClaw:

   ```bash
   picoclaw gateway
   ```

## Chat IDs and targets

Inbound messages use the following chat ID format:

- `channel:<channel_id>` for channels, group messages and direct messages
- `channel:<channel_id>:thread:<root_post_id>` when the post is a reply in a thread

Outbound targets accepted by `chat_id` (for example from the `message` tool) are:

| Target | Meaning |
| --- | --- |
| `channel:<channel_id>` or `#<channel_id>` | Post to a channel by ID |
| `<channel_id>` | Raw channel ID is treated as a channel target |
| `channel:<channel_id>:thread:<root_post_id>` | Reply inside a thread |
| `user:<user_id>` or `mattermost:<user_id>` | Resolve or open a direct channel with the user |
| `@username` | Resolve the username and open a direct channel |

## Behavior and security

- **Event-driven**: one WebSocket goroutine waits for `posted` events and reconnects with exponential backoff only after a disconnect. Typing indicators refresh every 4 seconds while a reply is generated.
- **Mention-only groups**: `group_trigger.mention_only` defaults to `true`, so channels and group conversations require `@botusername`. Direct messages do not require a mention.
- **Bounded memory**: WebSocket frames are capped at 1 MiB, API JSON responses at 64 KiB, and attachments at 25 MiB. Attachments are streamed to temporary files in `picoclaw_media` and registered with the MediaStore.
- **Deduplication**: recent post IDs are tracked in a fixed 1024-entry in-memory ring; bot echoes and system posts are ignored.
- **Error handling**: HTTP 429 responses honor `Retry-After`; 5xx and network failures are retried as temporary errors, while 4xx responses fail permanently.
- **Limits**: outbound text is split at 4000 characters by the Manager. Inbound attachments are supported; outbound file upload is not.
- **Custom builds**: the channel is included in the default build. For a custom build add `channel_mattermost`, for example `GO_BUILD_TAGS='goolm,stdjson,custom_channels,channel_mattermost'`.
