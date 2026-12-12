---
description: "The Telegram channel uses long polling via the Telegram Bot API for bot-based communication."
---
> Back to [README](https://github.com/afjcjsbx/picoclaw/blob/main/README.md)

# Telegram

The Telegram channel uses long polling via the Telegram Bot API for bot-based communication. It supports text messages, media attachments (photos, voice, audio, documents), voice transcription ([setup](../../guides/providers.md#voice-transcription)), and built-in command handling.

## Configuration

```json
{
  "channel_list": {
    "telegram": {
      "enabled": true,
      "type": "telegram",
      "token": "123456789:ABCdefGHIjklMNOpqrsTUVwxyz",
      "allow_from": ["123456789"],
      "placeholder": {
        "enabled": true,
        "text": ["Thinking... 💭"]
      },
      "group_trigger": {
        "mention_only": false
      },
      "reasoning_channel_id": "",
      "proxy": "",
      "use_markdown_v2": false,
      "media_group_delay_ms": 500
    }
  }
}
```

| Field            | Type   | Required | Description                                                        |
| ---------------- | ------ | -------- | ------------------------------------------------------------------ |
| enabled          | bool   | Yes      | Whether to enable the Telegram channel                             |
| token            | string | Yes      | Telegram Bot API Token                                             |
| allow_from       | array  | No       | Allowlist of user IDs; empty means all users are allowed           |
| placeholder      | object | No       | Placeholder message config shown while the agent is working        |
| group_trigger    | object | No       | Group trigger settings (e.g. `{ "mention_only": true, "observe_unmentioned_group_messages": true }`)           |
| reasoning_channel_id | string | No   | Optional chat ID to route reasoning/thinking output to a separate chat |
| base_url         | string | No       | Custom Telegram Bot API server URL (e.g. `https://my-bot-api.example.com/bot`). Leave empty to use the official `api.telegram.org` endpoint |
| proxy            | string | No       | Proxy URL for connecting to the Telegram API (e.g. http://127.0.0.1:7890) |
| use_markdown_v2 | bool   | No       | Enable Telegram MarkdownV2 formatting                              |
| media_group_delay_ms | int | No       | Idle delay before processing Telegram media groups/albums. Defaults to 500 ms |
| streaming.enabled | bool | No | `false` | Enable streaming replies that edit the bot message progressively as the agent generates text |
| streaming.throttle_seconds | int | No | `0` | Minimum seconds between streaming edits |
| streaming.min_growth_chars | int | No | `0` | Minimum character growth before a streaming edit is sent |

## Setup

1. Search for `@BotFather` in Telegram
2. Send the `/newbot` command and follow the prompts to create a new bot
3. Obtain the HTTP API Token
4. Fill in the Token in the configuration file
5. (Optional) Configure `allow_from` to restrict which user IDs can interact (you can get IDs via `@userinfobot`)

## Reactions

The Telegram channel supports message reactions. The gateway acknowledges each inbound message with a 👀 reaction and removes it when the reply is sent, and the `reaction` tool can add the same reaction on demand.

## Group context

Set `group_trigger.observe_unmentioned_group_messages` to `true` together with `mention_only: true` (or `prefixes`) to let PicoClaw read group chatter without replying:

```json
{
  "group_trigger": {
    "mention_only": true,
    "observe_unmentioned_group_messages": true
  }
}
```

Unmentioned messages are kept as ephemeral context and injected into the next turn that mentions the bot. They are not stored as separate history entries, and observed messages never produce typing indicators, 👀 reactions, placeholders, or download attachments. Only text, captions, and short media markers are kept.

The buffer keeps the most recent 20 messages per chat for up to one hour; older chatter is dropped automatically.

## Silent replies in group chats

In group chats the model can decide that a message does not need an answer from it. When its final response is exactly `[SILENT]` (or `NO_REPLY`), PicoClaw suppresses the outbound message: the placeholder, acknowledgement reaction, and typing indicator are cleaned up, and nothing is posted.

Silence is a delivery decision only: the assistant turn is still stored in the conversation history, so the next message continues normally. The marker is recognized only in group chats; in private chats it is delivered as ordinary text. Whitespace, case, invisible format characters, code formatting, and padding inside the brackets are ignored, so `[ SILENT ]` and `` `[SILENT]` `` work too. Prose that merely mentions the marker is delivered, and a real reply that ends with the marker on its own line is delivered without the marker.

## Command approvals

When `tools.exec.unknown_command_policy` is `ask` (the default) and the agent cannot classify a command, it asks the originating user before running it. In Telegram the prompt includes **✅ Approve** and **❌ Deny** inline buttons, so you can answer without retyping `approve <token>` or `deny <token>`. The buttons disappear after a decision, and only the user who started the request can approve or deny it; typing the reply still works.

## Built-in Commands

Telegram auto-registers PicoClaw's top-level bot commands at startup, including `/start`, `/help`, `/show`, `/list`, and `/use`. Setting `channel_list.telegram.commands_enabled` to `false` clears the menu and makes the agent reject all slash commands.

Skill-related commands:

- `/list skills` lists the installed skills visible to the current agent.
- `/list mcp` lists configured MCP servers and whether they are deferred/connected.
- `/list plugins` lists installed plugin packages and their state.
- `/show mcp <server>` lists the active tools for a connected MCP server.
- `/use <skill> <message>` forces a skill for a single request.
- `/use <skill>` arms the skill for your next message in the same chat.
- `/use clear` clears a pending skill override.

Examples:

```text
/list skills
/list mcp
/show mcp github
/use git explain how to squash the last 3 commits
/use git
explain how to squash the last 3 commits
```

When you send a command that accepts sub-commands (for example `/list`), the usage reply includes inline-keyboard buttons for each sub-command that can run without arguments. Tapping a button runs the equivalent slash command without typing it again.

Sending `/use` without arguments opens a **paginated skill picker**. The bot replies with a grid of inline buttons — one per installed skill — plus Previous/Next navigation buttons when there are more than fit on one page. Tapping a skill runs `/use <skill>` and arms that skill for your next message.

Model switching:

- `/list models` shows the configured models as a numbered list.
- `/switch model <index>` switches to the model at that position (for example `/switch model 3`).
- `/switch model <name>` still accepts the exact model name, an unambiguous prefix, and the legacy `/switch model to <name>` form.
- `/switch model` on its own opens a **paginated model picker** with inline-keyboard buttons. Tapping a model runs `/switch model <index>` and switches immediately.

## Advanced Formatting

You can set `use_markdown_v2: true` to enable enhanced formatting options. This allows the bot to utilize the full range of Telegram MarkdownV2 features, including nested styles, spoilers, and custom fixed-width blocks.

```json
{
  "channel_list": {
    "telegram": {
      "enabled": true,
      "type": "telegram",
      "token": "YOUR_BOT_TOKEN",
      "allow_from": ["YOUR_USER_ID"],
      "use_markdown_v2": true
    }
  }
}
```
