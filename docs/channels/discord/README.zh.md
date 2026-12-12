---
lang: zh
description: "Discord 是一个专为社区设计的免费语音、视频和文本聊天应用。PicoClaw 通过 Discord Bot API 连接到 Discord 服务器，支持接收和发送消息。"
---

> 返回 [README](../../project/README.zh.md)

# Discord

Discord 是一个专为社区设计的免费语音、视频和文本聊天应用。PicoClaw 通过 Discord Bot API 连接到 Discord 服务器，支持接收和发送消息。

## 配置

```json
{
  "channel_list": {
    "discord": {
      "enabled": true,
      "type": "discord",
      "allow_from": ["YOUR_USER_ID"],
      "commands_enabled": true,
      "group_trigger": {
        "mention_only": false
      },
      "settings": {
        "token": "YOUR_BOT_TOKEN",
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

| 字段                       | 类型   | 必填 | 描述                                                                                                       |
| -------------------------- | ------ | ---- | ---------------------------------------------------------------------------------------------------------- |
| enabled                    | bool   | 是   | 是否启用 Discord 频道                                                                                      |
| settings.token             | string | 是   | Discord 机器人 Token                                                                                       |
| allow_from                 | array  | 否   | 用户 ID 白名单，空表示允许所有用户                                                                         |
| commands_enabled           | bool   | 否   | 是否启用此频道的斜杠命令。设为 `false` 会清空 Discord 命令菜单，并由 Agent 拒绝所有斜杠命令，默认为 `true` |
| group_trigger              | object | 否   | 群组触发设置（示例: { "mention_only": false, "observe_unmentioned_group_messages": false }）                |
| settings.allow_dm          | bool   | 否   | 是否接受私信和 DM 中的斜杠命令，默认为 `true`。环境变量：`PICOCLAW_CHANNELS_DISCORD_ALLOW_DM`              |
| settings.allow_attachments | bool   | 否   | 是否下载并处理入站附件，默认为 `true`。环境变量：`PICOCLAW_CHANNELS_DISCORD_ALLOW_ATTACHMENTS`             |
| settings.channel_ids       | array  | 否   | PicoClaw 允许回复的 Discord 服务器频道 ID 白名单；留空表示所有服务器频道                                   |
| settings.events            | object | 否   | 转发给 Agent 的服务器事件通知，默认全部关闭                                                                 |
| settings.events.member_join    | bool | 否 | 将新加入服务器的成员转发给 Agent（例如发送欢迎消息）。需要 Server Members Intent                          |
| settings.events.member_leave   | bool | 否 | 将离开服务器的成员转发给 Agent。需要 Server Members Intent                                               |
| settings.events.message_update | bool | 否 | 将用户编辑的消息转发给 Agent                                                                             |
| settings.events.message_delete | bool | 否 | 将用户删除的消息转发给 Agent                                                                             |
| settings.events.member_channel_id     | string | 否 | 接收成员加入/离开通知的频道，通常是欢迎频道。留空时使用服务器的系统频道                                                |

将 `allow_dm` 设置为 `false` 后，机器人会忽略私信和 DM 中的交互，同时继续处理服务器频道中的提及。

将 `allow_attachments` 设置为 `false` 后，机器人会忽略用户发送的文件。附件不会被下载或转发给 Agent，但消息文本仍会处理；仅包含附件的消息将被忽略。

将 `commands_enabled` 设置为 `false` 后，启动时会清空 Discord 斜杠命令菜单，并由 Agent 拒绝所有斜杠命令。此设置作用于整个 Discord 集成，而不是单个服务器或文本频道。

## 按 tag 隔离会话，并通过 reply 继续

如果希望每个顶层 tag 使用独立上下文，同时让同一 reply chain 中的回复继续该会话，可以配置：

```json
{
  "session": {
    "dimensions": ["chat", "sender", "conversation"]
  }
}
```

Discord 会把 reply chain 的根消息 ID 作为 `conversation`。新的顶层 tag 会创建新 session；回复该 tag、PicoClaw 的回复或同一 reply chain 中的后续消息时，会继续使用该 session。`sender` 维度用于隔离不同用户的上下文。

## 限制可回复的频道

将 `settings.channel_ids` 用作允许 PicoClaw 回复的 Discord 服务器频道白名单。`group_trigger` 仍然决定消息如何触发回复：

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

在此配置下，PicoClaw 仅在列出的两个频道中回复，并会自动回复，无需提及。

- 未列出的服务器频道会被忽略，即使提及机器人。
- 若 `mention_only: true`，列出的频道仅在被明确提及时回复。
- 配置的触发前缀在列出的频道中仍然生效。
- `channel_ids` 不影响私信；是否接受私信由 `settings.allow_dm` 控制。
- `channel_ids` 为空或省略时允许所有服务器频道；`group_trigger` 仍然生效。

## 观察群聊但只在被提及时回复

将 `group_trigger.observe_unmentioned_group_messages` 设为 `true`，并配合 `mention_only: true`（或 `prefixes`），可以让 PicoClaw 读取服务器频道中的聊天但只在被提及时回复：

```json
{
  "group_trigger": {
    "mention_only": true,
    "observe_unmentioned_group_messages": true
  }
}
```

没有被提及的消息会作为临时上下文保留，并注入到下一次提及机器人的回合中。它们不会作为独立的历史记录写入会话；被观察的消息也不会触发输入状态、回应、占位消息，或下载附件。只保留文本和附件文件名。

每个频道最多保留最近 20 条消息，最长保留一小时；更早的内容会自动丢弃。

请填写 Discord 频道 ID，而不是频道名称。在 Discord 中启用开发者模式，然后右键频道并选择**复制频道 ID**。也可以通过 `PICOCLAW_CHANNELS_DISCORD_CHANNEL_IDS` 设置逗号分隔的 ID。

## 服务器频道中的静默回复

在 Discord 服务器频道中，模型可以判断某条消息不需要自己回答。当最终回复恰好是 `[SILENT]`（或 `NO_REPLY`）时，PicoClaw 会取消发送：清理占位消息、👀 回应和输入状态，不在频道中发送任何内容。

静默只影响发送，不影响历史：该 Assistant 回合仍会写入会话历史，因此下一条消息可以正常继续。该标记只在服务器频道中生效；在私信中会作为普通文本发送。匹配时会忽略首尾空白、大小写、不可见格式字符、代码格式以及方括号内的空格，因此 `[ SILENT ]` 和 `` `[SILENT]` `` 同样有效。仅在句子中提及该标记的文本会正常发送；如果真实回复以单独一行的标记结尾，则发送时会去掉标记。

## 服务器事件通知

PicoClaw 可以将 Discord 服务器事件作为系统通知转发给 Agent。这样 Agent 可以欢迎新成员，或在用户编辑或删除此前引用的消息时修正先前的回答。Agent 生成的回复会发送到事件对应的目标频道。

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

- `member_join` 和 `member_leave` 会发送到 `events.member_channel_id`，通常是欢迎频道。留空时使用服务器的系统频道。如果设置了 `channel_ids` 白名单，回退使用的系统频道必须位于白名单中；显式设置的 `events.member_channel_id` 始终优先。
- 成员事件需要在 Discord 开发者门户中启用 **Server Members Intent**。如果未启用，网关会以 disallowed intent 错误拒绝连接。
- `message_update` 和 `message_delete` 会发送到受影响消息所在的频道，并且需要 **Message Content Intent**。常规的 `allow_from`、`channel_ids` 和 `allow_dm` 过滤仍然生效，因此机器人、被禁止的用户或频道中的消息会被忽略。
- 消息事件使用有界的内存消息缓存。PicoClaw 启动前发送的消息无法获知修改前的内容，因此这些消息的编辑和删除会被忽略。
- 每个转发的事件都会启动一次 Agent 回合。请只启用需要的事件，以免产生额外的模型调用。

所有事件选项也可以通过 `PICOCLAW_CHANNELS_DISCORD_EVENTS_JOIN`、`PICOCLAW_CHANNELS_DISCORD_EVENTS_LEAVE`、`PICOCLAW_CHANNELS_DISCORD_EVENTS_UPDATE`、`PICOCLAW_CHANNELS_DISCORD_EVENTS_DELETE` 和 `PICOCLAW_CHANNELS_DISCORD_EVENTS_MEMBER_CHANNEL_ID` 设置。

## 设置流程

1. 前往 [Discord 开发者门户](https://discord.com/developers/applications) 创建一个新的应用
2. 启用 Intents:
   - Message Content Intent
   - Server Members Intent（`member_join` 和 `member_leave` 通知需要）
3. 获取 Bot Token
4. 将 Bot Token 填入配置文件中
5. 邀请机器人加入服务器并授予必要权限(例如发送消息、读取消息历史等)
