---
lang: zh
description: "使用 Bot Token、WebSocket 事件和 REST API v4 将 PicoClaw 连接到自建或云端 Mattermost 服务器。"
---
> 返回 [README](../../project/README.zh.md)

# Mattermost

PicoClaw 通过 REST API v4 和一条 WebSocket 连接接入 Mattermost。入站消息以 `posted` WebSocket 事件到达；回复、正在输入提示和私信解析通过 HTTP 调用 Mattermost 服务器。无需配置公网 Webhook，也没有轮询循环。

实现针对小型设备优化：复用现有 WebSocket 依赖，限制响应和 WebSocket 帧大小，附件流式写入磁盘，去重仅保留固定大小的 1024 项环形缓冲区。

## 配置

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

`bot_token` 是安全字段，建议保存在 `.security.yml` 或通过环境变量提供：

```yaml
channel_list:
  mattermost:
    settings:
      bot_token: "your-mattermost-bot-token"
```

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `enabled` | bool | 是 | 是否启用 Mattermost 渠道 |
| `base_url` | string | 是 | Mattermost 服务器地址（例如 `https://chat.example.com`），末尾 `/` 或 `/api/v4` 会自动移除 |
| `bot_token` | string | 是 | Bot 访问令牌，安全存储 |
| `allow_from` | []string | 否 | 允许的用户 ID 或用户名（`@alice`），`*` 表示所有人；为空时允许所有人，生产环境建议限制为自己的 ID |
| `group_trigger` | object | 否 | 群组/频道触发规则，默认 `mention_only: true` |
| `reasoning_channel_id` | string | 否 | 可选的思考内容输出目标会话 ID |

环境变量：

| 环境变量 | 字段 |
| --- | --- |
| `PICOCLAW_CHANNELS_MATTERMOST_BASE_URL` | `base_url` |
| `PICOCLAW_CHANNELS_MATTERMOST_BOT_TOKEN` | `bot_token` |

## 配置步骤

1. 在 Mattermost 中创建 Bot 账号（系统控制台 → 集成 → Bot 账号，或使用 `mmctl bot create`），复制访问令牌。
2. 将 Bot 加入需要参与的团队和频道。用户也可以直接向 Bot 发送私信。
3. 设置 `base_url` 和 `bot_token`。建议将令牌放在 `.security.yml` 或环境变量中。
4. 将 `allow_from` 设置为允许与 Agent 对话的用户 ID（或 `@用户名`）。
5. 启动 PicoClaw：

   ```bash
   picoclaw gateway
   ```

## 会话 ID 与目标格式

入站消息使用以下会话 ID：

- `channel:<channel_id>`：频道、群组消息和私信
- `channel:<channel_id>:thread:<root_post_id>`：线程回复

`chat_id`（例如 `message` 工具）支持的目标格式：

| 目标 | 含义 |
| --- | --- |
| `channel:<channel_id>` 或 `#<channel_id>` | 按 ID 发送到频道 |
| `<channel_id>` | 不带前缀的频道 ID |
| `channel:<channel_id>:thread:<root_post_id>` | 在线程中回复 |
| `user:<user_id>` 或 `mattermost:<user_id>` | 解析或创建与该用户的私信频道 |
| `@username` | 解析用户名并创建私信频道 |

## 行为与安全

- **事件驱动**：单个 WebSocket 协程等待 `posted` 事件，仅在断开后按指数退避重连；生成回复期间每 4 秒刷新一次正在输入状态。
- **群组提及**：`group_trigger.mention_only` 默认 `true`，频道和群组对话需要 `@botusername`；私信无需提及。
- **内存有界**：WebSocket 帧上限 1 MiB，API JSON 响应上限 64 KiB，附件上限 25 MiB；附件流式写入 `picoclaw_media` 临时目录并注册到 MediaStore。
- **去重**：使用固定 1024 项的环形缓冲区记录最近帖子 ID，忽略 Bot 自己发送的消息和系统帖子。
- **错误处理**：HTTP 429 遵循 `Retry-After`；5xx 和网络错误按临时错误重试，4xx 永久失败。
- **限制**：出站文本由 Manager 按 4000 字符拆分；支持入站附件，暂不支持出站文件上传。
- **自定义构建**：默认构建已包含该渠道；自定义构建需添加 `channel_mattermost` 标签，例如 `GO_BUILD_TAGS='goolm,stdjson,custom_channels,channel_mattermost'`。
