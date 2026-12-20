---
description: "Discord is a free voice, video, and text chat application designed for communities."
---

> Back to [README](https://github.com/afjcjsbx/picoclaw/blob/main/README.md)

# Discord

Discord is a free voice, video, and text chat application designed for communities. PicoClaw connects to Discord servers via the Discord Bot API, supporting both receiving and sending messages.

## Configuration

```json
{
  "agents": {
    "defaults": {
      "tool_feedback": {
        "enabled": true,
        "max_args_length": 300
      }
    }
  },
  "channel_list": {
    "discord": {
      "enabled": true,
      "type": "discord",
      "allow_from": ["YOUR_USER_ID"],
      "commands_enabled": true,
      "placeholder": {
        "enabled": true,
        "text": ["Thinking... 💭"]
      },
      "group_trigger": {
        "mention_only": false
      },
      "reasoning_channel_id": "",
      "settings": {
        "token": "YOUR_BOT_TOKEN",
        "proxy": "",
        "allow_dm": true,
        "allow_attachments": true,
        "channel_ids": ["YOUR_ENABLED_CHANNEL_ID"],
        "events": {
          "member_join": false,
          "member_leave": false,
          "message_update": false,
          "message_delete": false,
          "member_channel_id": "YOUR_WELCOME_CHANNEL_ID"
        }
      }
    }
  }
}
```

| Field                      | Type   | Required | Description                                                                                                                                            |
| -------------------------- | ------ | -------- | ------------------------------------------------------------------------------------------------------------------------------------------------------ |
| enabled                    | bool   | Yes      | Whether to enable the Discord channel                                                                                                                  |
| settings.token             | string | Yes      | Discord Bot Token                                                                                                                                      |
| allow_from                 | array  | No       | Allowlist of user IDs; empty means all users are allowed                                                                                               |
| commands_enabled           | bool   | No       | Whether slash commands are enabled on this channel; set to `false` to clear the Discord command menu and reject all slash commands. Defaults to `true` |
| placeholder                | object | No       | Placeholder message config shown while the agent is working                                                                                            |
| group_trigger              | object | No       | Group trigger settings (example: { "mention_only": false, "observe_unmentioned_group_messages": false })                                                            |
| reasoning_channel_id       | string | No       | Optional target channel ID for reasoning/thinking output                                                                                               |
| settings.proxy             | string | No       | HTTP/SOCKS5 proxy URL for the Discord connection (e.g. `http://127.0.0.1:7890`). Env: `PICOCLAW_CHANNELS_DISCORD_PROXY`                                |
| settings.allow_dm          | bool   | No       | Whether the bot accepts direct messages and DM slash commands. Defaults to `true`. Env: `PICOCLAW_CHANNELS_DISCORD_ALLOW_DM`                           |
| settings.allow_attachments | bool   | No       | Whether inbound attachments are downloaded and processed. Defaults to `true`. Env: `PICOCLAW_CHANNELS_DISCORD_ALLOW_ATTACHMENTS`                       |
| settings.channel_ids       | array  | No       | Allowlist of Discord server channel IDs where PicoClaw may respond; empty means all server channels                                                    |
| settings.events            | object | No       | Server event notifications forwarded to the agent. All events are disabled by default                                                                  |
| settings.events.member_join    | bool | No   | Forward new server members to the agent (for example to send a welcome message). Requires the Server Members Intent                               |
| settings.events.member_leave   | bool | No   | Forward members who left the server to the agent. Requires the Server Members Intent                                                            |
| settings.events.message_update | bool | No   | Forward user message edits to the agent                                                                                                        |
| settings.events.message_delete | bool | No   | Forward user message deletions to the agent                                                                                                    |
| settings.events.member_channel_id     | string | No | Channel that receives member join/leave notices, typically the welcome channel. When empty, the guild system channel is used                                                  |

Set `allow_dm` to `false` to make the bot ignore direct messages and DM interactions while continuing to handle mentions in guild channels.

Set `allow_attachments` to `false` to ignore files sent to the bot. Attachments are not downloaded or forwarded to the agent, while message text is still processed. Attachment-only messages are ignored.

Set `commands_enabled` to `false` to clear the Discord slash command menu at startup and make the agent reject all slash commands. The setting applies to the whole Discord integration, not to an individual guild or text channel.

## Separate sessions per tag and continue them with replies

To give each top-level tag its own context while keeping replies in that context, configure:

```json
{
  "session": {
    "dimensions": ["chat", "sender", "conversation"]
  }
}
```

Discord uses the root message of a reply chain as the `conversation` value. A new top-level tag starts a new session. Replying to that tag, to a PicoClaw response, or to a later message in the same reply chain continues the same session. The `sender` dimension keeps different users' contexts separate.

## Restrict responses to selected channels

Use `settings.channel_ids` as an allowlist of Discord server channels where PicoClaw may respond. `group_trigger` still controls how a message triggers a response:

```json
{
  "group_trigger": {
    "mention_only": false
  },
  "settings": {
    "channel_ids": ["123456789012345678", "234567890123456789"]
  }
}
```

With this configuration, PicoClaw responds only in the two listed channels and responds automatically without a mention.

- Unlisted server channels are ignored, even when the bot is mentioned.
- Set `mention_only: true` to require explicit mentions in listed channels.
- Configured trigger prefixes still apply in listed channels.
- Direct messages are unaffected by `channel_ids`; `settings.allow_dm` controls whether they are accepted.
- An empty or omitted `channel_ids` list allows all server channels; `group_trigger` still applies.

## Observe group messages without replying

Set `group_trigger.observe_unmentioned_group_messages` to `true` together with `mention_only: true` (or `prefixes`) to let PicoClaw read guild chatter without replying:

```json
{
  "group_trigger": {
    "mention_only": true,
    "observe_unmentioned_group_messages": true
  }
}
```

Unmentioned messages are kept as ephemeral context and injected into the next turn that mentions the bot. They are not stored as separate history entries, and observed messages never produce typing indicators, reactions, placeholders, or download attachments. Only text and attachment filenames are kept.

The buffer keeps the most recent 20 messages per channel for up to one hour; older chatter is dropped automatically.

Use Discord channel IDs, not channel names. Enable Developer Mode in Discord, then right-click a channel and choose **Copy Channel ID**. The list can also be set with `PICOCLAW_CHANNELS_DISCORD_CHANNEL_IDS` as comma-separated IDs.

## Silent replies in guild channels

In Discord guild channels the model can decide that a message does not need an answer from it. When its final response is exactly `[SILENT]` (or `NO_REPLY`), PicoClaw suppresses the outbound message: the placeholder, acknowledgement reaction, and typing indicator are cleaned up, and nothing is posted.

Silence is a delivery decision only: the assistant turn is still stored in the conversation history, so the next message continues normally. The marker is recognized only in guild channels; in direct messages it is delivered as ordinary text. Whitespace, case, invisible format characters, code formatting, and padding inside the brackets are ignored, so `[ SILENT ]` and `` `[SILENT]` `` work too. Prose that merely mentions the marker is delivered, and a real reply that ends with the marker on its own line is delivered without the marker.

## Server event notifications

PicoClaw can forward Discord server events to the agent as system notices. This lets the agent welcome new members or correct an earlier answer when a user edits or deletes a message it referenced. Any reply the agent produces is posted in the event's target channel.

```json
{
  "settings": {
    "events": {
      "member_join": true,
      "member_leave": true,
      "message_update": true,
      "message_delete": true,
      "member_channel_id": "123456789012345678"
    }
  }
}
```

- `member_join` and `member_leave` are delivered to `events.member_channel_id`, typically the welcome channel. When `member_channel_id` is empty, the guild system channel is used. With a non-empty `channel_ids` allowlist, the fallback system channel must be in the allowlist; an explicit `events.member_channel_id` always wins.
- Member events require the **Server Members Intent** in the Discord Developer Portal. If it is missing, the gateway rejects the connection with a disallowed intent error.
- `message_update` and `message_delete` are delivered to the channel containing the affected message and require the **Message Content Intent**. The regular `allow_from`, `channel_ids`, and `allow_dm` filters apply, so messages from bots and disallowed users or channels are ignored.
- Message events use a bounded in-memory cache of the most recent messages. Edits and deletions of messages sent before PicoClaw started are ignored because their previous content is unknown.
- Every forwarded event starts an agent turn. Enable only the events you need to avoid unnecessary model calls.

All event options are also available through `PICOCLAW_CHANNELS_DISCORD_EVENTS_JOIN`, `PICOCLAW_CHANNELS_DISCORD_EVENTS_LEAVE`, `PICOCLAW_CHANNELS_DISCORD_EVENTS_UPDATE`, `PICOCLAW_CHANNELS_DISCORD_EVENTS_DELETE`, and `PICOCLAW_CHANNELS_DISCORD_EVENTS_MEMBER_CHANNEL_ID`.

## Visible Execution Feedback

Discord can show three different kinds of "working" feedback:

1. Typing indicator: automatic, no extra config needed.
2. Placeholder message: enable `channel_list.discord.placeholder.enabled` to send a visible `Thinking...` message that is later edited into the final reply.
3. Tool execution feedback: enable `agents.defaults.tool_feedback.enabled` to send a short message before each tool call, for example:

```text
🔧 `web_search`
Checking the latest PicoClaw release notes before I answer.
```

If you only see `Bot is typing`, check that `placeholder.enabled` or `tool_feedback.enabled` is actually set in your runtime config.

## Setup

1. Go to the [Discord Developer Portal](https://discord.com/developers/applications) and create a new application
2. Enable Intents:
   - Message Content Intent
   - Server Members Intent (required for `member_join` and `member_leave` notifications)
3. Obtain the Bot Token
4. Fill in the Bot Token in the configuration file
5. Invite the bot to your server and grant the necessary permissions (e.g. Send Messages, Read Message History)
