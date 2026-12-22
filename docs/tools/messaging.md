---
description: "Messaging tools: send text, files and audio to a chat channel, react to messages, and how they behave inside subagents."
---
# Messaging tools

Messaging tools let the agent talk to chat channels directly. They are most useful in the gateway (where a channel manager delivers messages) and in subagents, which report results to the user through the `message` tool instead of the parent conversation.

| Tool | What it does | Switch (default) |
|------|--------------|------------------|
| `message` | Send text and/or local media to a chat channel | `tools.message.enabled` (`true`) |
| `reaction` | Add a reaction to a message | `tools.reaction.enabled` (`false`) |

## `message`

Sends a message to the user on a chat channel. Supports text-only, media-only, or text with media attachments. Requires a running gateway (or another host that wires a send callback); in a bare CLI session without channel context the call fails with "No target channel/chat specified".

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `tools.message.enabled` | bool | `true` | Register the `message` tool |
| `tools.message.media_enabled` | bool | `false` | Allow local media attachments through the `media` argument |

Environment variables: `PICOCLAW_TOOLS_MESSAGE_ENABLED`, `PICOCLAW_TOOLS_MESSAGE_MEDIA_ENABLED`.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `content` | string | yes | Message text. When media is present it becomes the caption/body. Empty content is accepted only when media is attached |
| `channel` | string | no | Target channel (for example `telegram`, `discord`). Defaults to the current conversation's channel |
| `chat_id` | string | no | Target chat/user ID, or a configured `outbound_targets` alias for the target channel. Defaults to the current conversation's chat ID when `channel` is omitted or matches the current channel; required when `channel` names a different channel |
| `reply_to_message_id` | string | no | Reply target for channels that support threaded replies |
| `media` | array | no | Local media attachments. Only advertised when `media_enabled` is `true` |

When `channel` differs from the current conversation, the current conversation's `chat_id` is not reused: a cross-channel send must pass the destination `chat_id`, otherwise the call fails with `chat_id is required when targeting channel "<channel>" from a different conversation`.

A channel can define destination aliases under `channel_list.<name>.outbound_targets`, mapping a model-safe alias to the real platform chat ID:

```json
{
  "channel_list": {
    "telegram": {
      "enabled": true,
      "type": "telegram",
      "allow_from": ["YOUR_TELEGRAM_USER_ID"],
      "outbound_targets": {
        "me": "-1001234567890/8"
      }
    }
  }
}
```

The agent can then call the `message` (or `reaction`) tool with `"chat_id": "me"`. The tool resolves the alias to the configured destination immediately before sending; the destination chat ID is never placed in the prompt, tool result, or error returned to the model. Aliases are resolved only for the channel that defines them, and raw platform chat IDs still work when passed explicitly.

Enabled `channel_list` entries are also described in the agent's runtime context under `## Configured Channels`, listing each enabled channel's name, type, and `outbound_targets` alias names only (never `allow_from` IDs, destination IDs, tokens, or channel settings). This lets the agent choose an enabled channel name and a destination alias without reading the config file.

Each `media` item has:

| Field | Type | Required | Description |
|-------|------|----------|-------------|
| `path` | string | yes | Path to the local file; relative paths resolve from the workspace |
| `type` | string | no | Optional media type hint: `image`, `audio`, `video`, or `file` |
| `filename` | string | no | Optional display filename |

Media files go through the same read policy as other filesystem reads: protected credential files are refused, and the size limit is `agents.defaults.max_media_size` (20 MB by default). Delivery goes through the shared media store, so [media cleanup](media.md#media-cleanup) applies.

## `reaction`

Adds a lightweight reaction (for example a thumb-up) to a message, defaulting to the current inbound message. It is disabled by default; set `tools.reaction.enabled` to `true` to register it. It fails gracefully on channels that do not implement reactions.

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `tools.reaction.enabled` | bool | `false` | Register the `reaction` tool |

Environment variable: `PICOCLAW_TOOLS_REACTION_ENABLED`.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `message_id` | string | no | Target message ID; defaults to the current inbound message |
| `channel` | string | no | Target channel. Defaults to the current conversation's channel |
| `chat_id` | string | no | Target chat/user ID, or a configured `outbound_targets` alias for the target channel. Defaults to the current conversation's chat ID when `channel` is omitted or matches the current channel; required when `channel` names a different channel |

Reaction support is checked at call time against the channel implementation (Discord, Telegram, Slack, Feishu, and OneBot implement it); on unsupported channels the tool returns an error and the agent continues normally. The gateway also uses the same capability to acknowledge inbound messages with a working reaction and remove it when the reply is sent.
