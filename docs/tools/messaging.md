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
| `tools.message.targets` | object | `{}` | Named destinations the model can send to without handling a chat ID; see [Named targets](#named-targets) |

Environment variables: `PICOCLAW_TOOLS_MESSAGE_ENABLED`, `PICOCLAW_TOOLS_MESSAGE_MEDIA_ENABLED`.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `content` | string | yes | Message text. When media is present it becomes the caption/body. Empty content is accepted only when media is attached |
| `channel` | string | no | Target channel (for example `telegram`, `discord`). Defaults to the current conversation's channel |
| `chat_id` | string | no | Target chat/user ID. Defaults to the current conversation's chat ID when `channel` is omitted or is the current channel; required when `channel` is a different channel |
| `target` | string | no | Named destination from `tools.message.targets`, used instead of `channel` and `chat_id`. Only advertised when targets are configured |
| `reply_to_message_id` | string | no | Reply target for channels that support threaded replies |
| `media` | array | no | Local media attachments. Only advertised when `media_enabled` is `true` |

Chat IDs are scoped to the channel that issued them, so the current conversation's `chat_id` is never reused on another channel. A send to a different channel without `chat_id` fails with `chat_id is required when targeting channel "<channel>" from a different conversation`, instead of reaching the platform with a foreign ID.

### Named targets

`tools.message.targets` maps an alias to a fixed destination, so the model can write to a chat, a group or a forum topic by name and never sees the platform chat ID:

```json
{
  "tools": {
    "message": {
      "targets": {
        "me": { "channel": "telegram", "chat_id": -1001234567890, "from": ["pico"] },
        "ops": { "channel": "slack", "chat_id": "C0123456789" }
      }
    }
  }
}
```

| Field | Required | Description |
|-------|----------|-------------|
| `channel` | yes | Key of the `channel_list` entry that delivers the message |
| `chat_id` | yes | Platform chat ID, as a string or a number. A Telegram forum topic is `<chat>/<topic>` |
| `from` | no | Sessions allowed to use the target: `*`, `<channel>` or `<channel>:<chat_id>`. Prefer the chat form; a bare channel admits every chat of it |

The model calls `message` with `"target": "me"`; `target` cannot be combined with `channel` or `chat_id`, and the available aliases are listed in the argument description. Raw chat IDs still work through `channel` and `chat_id`.

A target is usable from internal channels (`cli`, `system`, `subagent`), from the destination chat itself and from the sessions listed in `from`. Any other session gets the same `unknown message target` error as for a missing alias, so a public channel cannot reach a private chat just because an alias exists. List `"pico"` in `from` so the Web UI can send.

The destination never appears in tool results or errors: a failed send tells the model `sending message to target "me" failed` and the cause goes to the gateway log. `channel` must exist in `channel_list` and aliases cannot contain whitespace; the config is rejected otherwise. In the `self` tool snapshot the `chat_id` values, and the chat part of `<channel>:<chat_id>` entries in `from`, are shown as `[REDACTED]`.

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
| `message_id` | string | no | Target message ID; defaults to the current inbound message when reacting in the current conversation |
| `channel` | string | no | Target channel. Defaults to the current conversation's channel |
| `chat_id` | string | no | Target chat/user ID. Defaults to the current conversation's chat ID when `channel` is omitted or is the current channel; required when `channel` is a different channel |

Reaction support is checked at call time against the channel implementation (Discord, Telegram, Slack, Feishu, and OneBot implement it); on unsupported channels the tool returns an error and the agent continues normally. The gateway also uses the same capability to acknowledge inbound messages with a working reaction and remove it when the reply is sent.
