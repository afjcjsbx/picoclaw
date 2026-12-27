---
description: "PicoClaw 通过 Twilio 支持 SMS：入站 webhook 签名校验，出站通过 Twilio REST API 发送。"
---
> 返回 [README](https://github.com/afjcjsbx/picoclaw/blob/main/README.md)

# SMS (Twilio)

PicoClaw 通过 [Twilio](https://www.twilio.com/) 支持短信。入站短信通过共享 Gateway HTTP webhook 接收（使用 Twilio 的 `X-Twilio-Signature` 校验），回复通过 Twilio Messages REST API 发送。

该渠道仅使用 Go 标准库，内存状态有界，不运行后台轮询循环。

## 配置

```json
{
  "channel_list": {
    "sms": {
      "enabled": true,
      "type": "sms",
      "allow_from": ["+15551234567"],
      "reasoning_channel_id": "",
      "settings": {
        "account_sid": "ACxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx",
        "auth_token": "[NOT_HERE]",
        "phone_number": "+15550001111",
        "webhook_url": "https://your-domain.com/webhook/sms",
        "webhook_path": "/webhook/sms"
      }
    }
  }
}
```

`auth_token` 是安全字段，应存放在 `.security.yml` 或通过环境变量提供：

```yaml
channel_list:
  sms:
    settings:
      auth_token: "your-twilio-auth-token"
```

| 字段 | 类型 | 必填 | 说明 |
| --- | --- | --- | --- |
| `enabled` | bool | 是 | 是否启用 SMS 渠道 |
| `account_sid` | string | 是 | Twilio Account SID（`AC` 开头） |
| `auth_token` | string | 是 | Twilio Auth Token，安全存储 |
| `phone_number` | string | 是 | 具备短信能力的 Twilio 号码，E.164 格式，作为发送方 |
| `webhook_url` | string | 是* | Twilio 调用的完整公网 URL，用于签名校验 |
| `webhook_path` | string | 否 | 本地 webhook 路径（默认 `/webhook/sms`） |
| `insecure_no_signature` | bool | 否 | 未设置 `webhook_url` 时禁用签名校验（仅用于本地开发） |
| `allow_from` | array | 否 | 允许发送短信的号码列表（E.164）；为空表示允许所有号码 |
| `reasoning_channel_id` | string | 否 | 可选的推理内容路由目标 |

\* 仅当 `insecure_no_signature` 为 `true` 时可省略 `webhook_url`。此时任何能访问 webhook 的客户端都能注入消息，切勿用于生产环境。

环境变量：

| 环境变量 | 字段 |
| --- | --- |
| `PICOCLAW_CHANNELS_SMS_ACCOUNT_SID` | `account_sid` |
| `PICOCLAW_CHANNELS_SMS_AUTH_TOKEN` | `auth_token` |
| `PICOCLAW_CHANNELS_SMS_PHONE_NUMBER` | `phone_number` |
| `PICOCLAW_CHANNELS_SMS_WEBHOOK_URL` | `webhook_url` |
| `PICOCLAW_CHANNELS_SMS_WEBHOOK_PATH` | `webhook_path` |
| `PICOCLAW_CHANNELS_SMS_INSECURE_NO_SIGNATURE` | `insecure_no_signature` |

## 设置步骤

1. 在 [Twilio Console](https://console.twilio.com/) 购买或选择带短信功能的电话号码。
2. 复制 **Account SID**、**Auth Token**，以及 E.164 格式的号码（例如 `+15550001111`）。
3. 通过反向代理或隧道以 HTTPS 暴露 Gateway HTTP 服务器：

   ```bash
   # Gateway 默认端口为 18790
   ngrok http 18790
   ```

4. 将 `webhook_url` 设置为完整的公网 URL，例如 `https://your-domain.com/webhook/sms`。
5. 在 Twilio 号码设置中，将 **A message comes in** 设置为同一 URL，方法为 HTTP `POST`。
6. 将 `allow_from` 设置为允许与 Agent 对话的号码，然后启动 gateway：

   ```bash
   picoclaw gateway
   ```

## 行为与安全

- **签名校验**：每个入站请求必须携带有效的 `X-Twilio-Signature`（对配置的 `webhook_url` 和排序后的 POST 参数计算 HMAC-SHA1）。缺失或无效返回 `403`。
- **回声防护**：`From` 等于 `phone_number` 的消息会被忽略。
- **重放防护**：24 小时内重复的 `MessageSid` 会被忽略；去重缓存为固定 256 条环形队列，无后台清理。
- **仅文本**：发送前会移除 Markdown，长消息由 Manager 按 1600 字符（约 10 条短信）拆分；不支持媒体/MMS。
- **有界请求**：webhook 请求体上限 64 KiB，Twilio API 响应读取上限 8 KiB。
- **无额外依赖**：仅使用 Go 标准库，完全事件驱动。

自定义构建标签 `channel_sms` 见 [Custom Builds](../../guides/custom-builds.md)。
