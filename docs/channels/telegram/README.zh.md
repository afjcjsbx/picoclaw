---
lang: zh
description: "Telegram Channel 通过 Telegram 机器人 API 使用长轮询实现基于机器人的通信。它支持文本消息、媒体附件（照片、语音、音频、文档）、语音转录（配置见提供商与模型配置），以及内置命令处理器。"
---
> 返回 [README](../../project/README.zh.md)

# Telegram

Telegram Channel 通过 Telegram 机器人 API 使用长轮询实现基于机器人的通信。它支持文本消息、媒体附件（照片、语音、音频、文档）、语音转录（配置见[提供商与模型配置](../../guides/providers.zh.md#语音转录)），以及内置命令处理器。

## 配置

```json
{
  "channel_list": {
    "telegram": {
      "enabled": true,
      "type": "telegram",
      "token": "123456789:ABCdefGHIjklMNOpqrsTUVwxyz",
      "allow_from": ["123456789"],
      "proxy": "",
      "use_markdown_v2": false
    }
  }
}
```

| 字段             | 类型   | 必填 | 描述                                                      |
| ---------------- | ------ | ---- | --------------------------------------------------------- |
| enabled          | bool   | 是   | 是否启用 Telegram 频道                                    |
| token            | string | 是   | Telegram 机器人 API Token                                 |
| allow_from       | array  | 否   | 用户ID白名单，空表示允许所有用户                          |
| proxy            | string | 否   | 连接 Telegram API 的代理 URL (例如 http://127.0.0.1:7890) |
| group_trigger    | object | 否   | 群组触发设置（例如 `{ "mention_only": true, "observe_unmentioned_group_messages": true }`） |
| use_markdown_v2 | bool   | 否   | 启用 Telegram MarkdownV2 格式化                           |

## 设置流程

1. 在 Telegram 中搜索 `@BotFather`
2. 发送 `/newbot` 命令并按照提示创建新机器人
3. 获取 HTTP API Token
4. 将 Token 填入配置文件中
5. (可选) 配置 `allow_from` 以限制允许互动的用户 ID (可通过 `@userinfobot` 获取 ID)

## 消息表情回应

Telegram 频道支持消息表情回应（reaction）。收到消息时，网关会自动添加 👀 表情，并在回复发送后移除；`reaction` 工具也可以按需添加该表情。

## 观察群聊但只在被提及时回复

将 `group_trigger.observe_unmentioned_group_messages` 设为 `true`，并配合 `mention_only: true`（或 `prefixes`），可以让 PicoClaw 读取群聊但只在被提及时回复：

```json
{
  "group_trigger": {
    "mention_only": true,
    "observe_unmentioned_group_messages": true
  }
}
```

没有被提及的消息会作为临时上下文保留，并注入到下一次提及机器人的回合中。它们不会作为独立的历史记录写入会话；被观察的消息也不会触发输入状态、👀 回应、占位消息，或下载附件。只保留文本、caption 和简短的媒体标记。

每个聊天最多保留最近 20 条消息，最长保留一小时；更早的内容会自动丢弃。

## 群聊中的静默回复

在群聊中，模型可以判断某条消息不需要自己回答。当最终回复恰好是 `[SILENT]`（或 `NO_REPLY`）时，PicoClaw 会取消发送：清理占位消息、👀 回应和输入状态，不在群里发送任何内容。

静默只影响发送，不影响历史：该 Assistant 回合仍会写入会话历史，因此下一条消息可以正常继续。该标记只在群聊中生效；在私聊中会作为普通文本发送。匹配时会忽略首尾空白、大小写、不可见格式字符、代码格式以及方括号内的空格，因此 `[ SILENT ]` 和 `` `[SILENT]` `` 同样有效。仅在句子中提及该标记的文本会正常发送；如果真实回复以单独一行的标记结尾，则发送时会去掉标记。

## 命令审批

当 `tools.exec.unknown_command_policy` 为 `ask`（默认值）且 Agent 无法判定命令风险时，会先向发起请求的用户询问。在 Telegram 中，审批消息带有 **✅ Approve** 和 **❌ Deny** 行内按钮，点击即可回答，无需重新输入 `approve <token>` 或 `deny <token>`。做出选择后按钮会消失，且只有发起请求的用户可以批准或拒绝；直接输入回复仍然有效。

## 内置命令

Telegram 会在启动时自动注册 PicoClaw 的顶级 Bot 命令，包括 `/start`、`/help`、`/show`、`/list` 和 `/use`。将 `channel_list.telegram.commands_enabled` 设为 `false` 会清空菜单，并由 Agent 拒绝所有斜杠命令。

与技能相关的命令：

- `/list skills`：列出当前 Agent 可见的已安装技能。
- `/use <skill> <message>`：只在本次请求中强制使用指定技能。
- `/use <skill>`：为同一聊天中的下一条消息预先启用该技能。
- `/use clear`：清除待应用的技能覆盖。

示例：

```text
/list skills
/use git explain how to squash the last 3 commits
/use git
explain how to squash the last 3 commits
```

## 高级格式化

您可以设置 `use_markdown_v2: true` 来启用增强的格式化选项。这允许机器人使用 Telegram MarkdownV2 的全部功能，包括嵌套样式、剧透和自定义等宽代码块。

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
