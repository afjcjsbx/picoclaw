---
lang: zh
title: "聊天应用配置"
description: "PicoClaw 支持多种聊天平台，使您的 Agent 能够连接到任何地方，包括 Telegram、Discord、WhatsApp、微信、QQ、钉钉、LINE、企业微信、飞书、Slack、IRC、OneBot、MQTT、MaixCam 等。"
---
# 💬 聊天应用配置

> 返回 [README](../project/README.zh.md)

## 💬 聊天应用集成 (Chat Apps)

PicoClaw 支持多种聊天平台，使您的 Agent 能够连接到任何地方，包括 Telegram、Discord、WhatsApp、微信、QQ、钉钉、LINE、企业微信、飞书、Slack、IRC、OneBot、MQTT、MaixCam 等。

> **注意**: 依赖 HTTP 回调的渠道共用同一个 Gateway HTTP 服务器（`gateway.host`:`gateway.port`，默认 `127.0.0.1:18790`），无需为每个渠道单独配置端口。飞书、钉钉、企业微信这类 Socket/Stream 模式渠道不依赖共享 webhook 服务器来接收入站消息。

### 核心渠道

| 渠道                 | 设置难度    | 特性说明                                  | 文档链接                                                                                                        |
| -------------------- | ----------- | ----------------------------------------- | --------------------------------------------------------------------------------------------------------------- |
| **Telegram**         | ⭐ 简单     | 推荐，支持语音转文字，长轮询无需公网      | [查看文档](../channels/telegram/README.zh.md)                                                                 |
| **Discord**          | ⭐ 简单     | Socket Mode，支持群组/私信，Bot 生态成熟  | [查看文档](../channels/discord/README.zh.md)                                                                  |
| **WhatsApp**         | ⭐⭐⭐ 高级 | 官方 Business Cloud API（Webhook）；旧版扫码/Bridge 已弃用 | [查看文档](#whatsapp)                                                   |
| **微信 (Weixin)**    | ⭐ 简单     | 原生扫码（腾讯 iLink API）                | [查看文档](#weixin)                                                                   |
| **Slack**            | ⭐ 简单     | **Socket Mode** (无需公网 IP)，企业级支持 | [查看文档](../channels/slack/README.zh.md)                                                                    |
| **Matrix**           | ⭐⭐ 中等   | 联邦协议，支持自建 homeserver 与公开服务器 | [查看文档](../channels/matrix/README.zh.md)                                                                  |
| **QQ**               | ⭐⭐ 中等   | 官方机器人 API，适合国内社群              | [查看文档](../channels/qq/README.zh.md)                                                                       |
| **钉钉 (DingTalk)**  | ⭐⭐ 中等   | Stream 模式无需公网，企业办公首选         | [查看文档](../channels/dingtalk/README.zh.md)                                                                 |
| **LINE**             | ⭐⭐⭐ 较难 | 需要 HTTPS Webhook                        | [查看文档](../channels/line/README.zh.md)                                                                     |
| **企业微信 (WeCom)** | ⭐⭐⭐ 较难 | 官方 AI Bot WebSocket 接入，支持流式回复和媒体消息 | [查看文档](../channels/wecom/README.zh.md) |
| **飞书 (Feishu)**    | ⭐⭐⭐ 较难 | 企业级协作，功能丰富                      | [查看文档](../channels/feishu/README.zh.md)                                                                   |
| **IRC**              | ⭐⭐ 中等   | 服务器 + TLS 配置                         | [查看文档](#irc) |
| **OneBot**           | ⭐⭐ 中等   | 兼容 NapCat/Go-CQHTTP，社区生态丰富       | [查看文档](../channels/onebot/README.zh.md)                                                                   |
| **MQTT**             | ⭐ 简单     | 任意 MQTT 客户端通过 Broker 收发消息      | [查看文档](../channels/mqtt/README.zh.md)                                                                     |
| **MaixCam**          | ⭐ 简单     | 专为 AI 摄像头设计的硬件集成通道          | [查看文档](../channels/maixcam/README.zh.md)                                                                  |
| **Pico**             | ⭐ 简单     | PicoClaw 原生协议通道                     |                                                                                                               |

## 仅出站（Outbound-only）渠道

**仅出站渠道**是指在 PicoClaw 中保持启用、可作为 `message` 工具目标，但收到消息时不会启动 Agent 回合的渠道。适用于一个聊天应用作为控制入口（例如 Telegram）、另一个聊天应用只作为发送目标（例如 Discord 公告频道）的场景。

### 支持的渠道

该模式适用于满足以下条件的渠道：

- 入站消息受 `allow_from` 控制；
- 具备出站发送能力，`message` 工具可以向其发送消息。

查看 `docs/channels/<name>/README.md`：如果该渠道文档记录了 `allow_from`，就可以屏蔽入站消息。能够正常回复消息的双向聊天渠道通常也具备主动发送能力，因此可以作为出站目标，但可能受平台限制。部分渠道本身就是仅出站设计，例如可选的 `slack_webhook` 和 `teams_webhook`；它们没有入站路径，不需要使用这里的变通方法。相关构建标签见[自定义构建](custom-builds.md)。

### 将双向渠道设为仅出站

保持渠道 `enabled: true`，这样它的 worker 和发送能力仍然可用；然后把 `allow_from` 设置为一个不可能匹配真实发送者的 ID。**不要使用空数组**：空数组表示“允许所有人”。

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

在这个例子中：

- Telegram 是控制渠道，只有你的 Telegram 用户 ID 可以触发 Agent。
- Discord 保持连接并可发送消息，但所有 Discord 入站消息都会在到达 Agent 之前被 allowlist 丢弃。`"0"` 不是有效的 Discord 用户 ID，因此不会匹配任何真实用户。

如果只希望你自己能在目标渠道触发机器人，请把 `"0"` 换成你对应的平台用户 ID。

### 向仅出站渠道发送消息

在控制渠道中让 Agent 使用 `message` 工具，指定目标渠道和 chat ID：

```json
{
  "content": "Deploy finished.",
  "channel": "discord",
  "chat_id": "123456789012345678"
}
```

`channel` 是 `channel_list` 下的键，不一定等于渠道的 `type`（自定义渠道名称时二者可能不同）。`chat_id` 是平台相关的目标：Discord 频道 ID、Slack 频道 ID、Telegram chat ID，或原生仅出站 webhook 渠道的 webhook 目标名称。Gateway 必须正在运行，并且 `message` 工具必须启用（`tools.message.enabled`，默认 `true`）。完整参数见[消息工具](../tools/messaging.md)。

### 注意事项

- `allow_from: []` 表示“允许所有人”，不是“拒绝所有人”。对于使用数字 ID 的平台，可以使用 `"0"` 这类不会匹配真实用户的哨兵值。
- `allow_from` 只过滤入站消息，不限制出站发送；但机器人仍需具备在目标频道发言所需的平台权限。
- 入站消息会被直接丢弃，不会排队，也不会作为上下文提供给 Agent。
- 某些渠道仍可能对协议级交互（例如 Discord 斜杠命令）返回拒绝消息。如果需要完全静默，请使用原生仅出站渠道，或不授予交互 scope。
- `group_trigger.mention_only` 不能替代此设置：它只过滤群组消息，被 @ 或收到私信时仍会响应。
- `enabled: false` 会同时禁用入站和出站。要让出站可用，渠道必须保持启用。

---

<a id="telegram"></a>
<details>
<summary><b>Telegram</b>（推荐）</summary>

**1. 创建 Bot**

* 打开 Telegram，搜索 `@BotFather`
* 发送 `/newbot`，按提示操作
* 复制 Token

**2. 配置**

```json
{
  "channel_list": {
    "telegram": {
      "enabled": true,
      "type": "telegram",
      "token": "YOUR_BOT_TOKEN",
      "allow_from": ["YOUR_USER_ID"]
    }
  }
}
```

> 通过 Telegram 上的 `@userinfobot` 获取你的 User ID。

**3. 运行**

```bash
picoclaw gateway
```

**4. Telegram 命令菜单（启动时自动注册）**

PicoClaw 使用统一的命令定义来源。启动时会自动将 Telegram 支持的命令（例如 `/start`、`/help`、`/show`、`/list`、`/use`）注册到 Bot 命令菜单，确保菜单展示与实际行为一致。
Telegram 侧保留的是命令菜单注册能力；通用命令的实际执行统一走 Agent Loop 中的 commands executor。

如果注册因网络或 API 短暂异常失败，不会阻塞 channel 启动；系统会在后台自动重试。

你也可以直接在 Telegram 中管理已安装技能：

- `/list skills`
- `/use <skill> <message>`
- `/use <skill>`，然后在下一条消息里发送真正的请求
- `/use clear`

</details>

<a id="discord"></a>
<details>
<summary><b>Discord</b></summary>

**1. 创建 Bot**

* 前往 <https://discord.com/developers/applications>
* 创建应用 → Bot → 添加 Bot
* 复制 Bot Token

**2. 启用 Intents**

* 在 Bot 设置中启用 **MESSAGE CONTENT INTENT**
* （可选）启用 **SERVER MEMBERS INTENT**（如需基于成员数据的白名单）

**3. 获取 User ID**

* Discord 设置 → 高级 → 启用 **开发者模式**
* 右键点击头像 → **复制用户 ID**

**4. 配置**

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

**5. 邀请 Bot**

* OAuth2 → URL Generator
* Scopes: `bot`
* Bot Permissions: `Send Messages`, `Read Message History`
* 打开生成的邀请链接，将 Bot 添加到服务器

**可选：群组触发模式**

默认情况下 Bot 会回复服务器频道中的所有消息。如需仅在 @提及时回复：

```json
{
  "channel_list": {
    "discord": {
      "group_trigger": { "mention_only": true }
    }
  }
}
```

也可通过关键词前缀触发（如 `!bot`）：

```json
{
  "channel_list": {
    "discord": {
      "group_trigger": { "prefixes": ["!bot"] }
    }
  }
}
```

**6. 运行**

```bash
picoclaw gateway
```

</details>

<a id="whatsapp"></a>
<details>
<summary><b>WhatsApp</b>（官方 Business Cloud API）</summary>

PicoClaw 通过 Meta 官方 **WhatsApp Business Cloud API** 接入 WhatsApp。需要 Meta Business 账号、专用的企业电话号码，以及公网 HTTPS 地址供 Meta 投递 Webhook。无需扫码、Node.js Bridge 或第三方 WhatsApp 库。

> **已弃用：** whatsmeow 客户端（`type: "whatsapp_native"`）和 WebSocket Bridge（`type: "whatsapp"`）仍可用于现有部署，但均为非官方方式，可能导致号码被封禁。新部署请使用 `type: "whatsapp_cloud"`。

**1. 创建 Meta 应用**

1. 在 [developers.facebook.com/apps](https://developers.facebook.com/apps) 创建应用，选择 "Connect with customers through WhatsApp"。
2. 关联 WhatsApp Business Account（WABA）和企业电话号码。
3. 获取 **Phone Number ID**（数字 ID，不是电话号码）、**永久 System User access token**、**App Secret**，并自行生成随机 **Verify Token**。

**2. 配置 PicoClaw**

在 `config.json` 中保留非敏感字段：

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

将凭据放在与 `config.json` 同目录的 `.security.yml` 中（例如 `~/.picoclaw/.security.yml`）：

```yaml
channel_list:
  whatsapp_cloud:
    settings:
      access_token: "EAA..."
      app_secret: "0123456789abcdef0123456789abcdef"
      verify_token: "a-long-random-string"
```

限制文件权限并加入版本控制忽略列表：

```bash
chmod 600 ~/.picoclaw/.security.yml
```

`allow_from` 填写 `wa_id`（国家代码 + 号码，仅数字）。留空表示接受所有发送者；`["*"]` 显式表示同样含义。凭据也可通过环境变量提供，环境变量优先级最高：`PICOCLAW_CHANNELS_WHATSAPP_CLOUD_PHONE_NUMBER_ID`、`..._ACCESS_TOKEN`、`..._APP_SECRET`、`..._VERIFY_TOKEN`。

**3. 暴露 Gateway Webhook**

Webhook 挂载在共享 Gateway HTTP 服务器上（默认 `127.0.0.1:18790`）。使用 Cloudflare Tunnel、ngrok 或带 TLS 的反向代理暴露：

```bash
cloudflared tunnel --url http://localhost:18790
```

**4. 在 Meta 后台注册 Webhook**

在 Meta App Dashboard → WhatsApp → Configuration 中设置：

- **Callback URL：** `https://<你的公网地址>/webhook/whatsapp_cloud`
- **Verify Token：** 与 `.security.yml` 中的 `verify_token`（或 `..._VERIFY_TOKEN` 环境变量）完全一致

点击 **Verify and save**，然后订阅 **messages** 字段。Meta 使用 `X-Hub-Signature-256` 对每次投递签名，PicoClaw 会拒绝未签名或签名不匹配的请求。

**5. 运行**

```bash
picoclaw gateway
```

**支持范围**

- 接收文本、图片、音频/语音、视频、文件、贴纸、位置、联系人、按钮和交互回复。
- 入站媒体通过 Graph media 接口下载，并进入 PicoClaw 现有媒体管线。
- 发送文本、图片、音频、视频和文件（流式上传，不会把整个文件读入内存）。
- 超过 Meta 24 小时客服窗口的消息会返回明确错误：必须使用预先审核的模板。模板发送暂未实现。

**旧版配置（已弃用）**

现有配置仍可继续工作：

- `type: "whatsapp_native"` + `settings.use_native: true`：whatsmeow，个人号码扫码配对，需要使用 `-tags whatsapp_native` 编译。
- `type: "whatsapp"` + `settings.bridge_url`：外部 WebSocket Bridge。

</details>

<a id="weixin"></a>
<details>
<summary><b>微信 (Weixin)</b></summary>

PicoClaw 通过腾讯 iLink 官方 API 支持连接微信个人号。

**1. 登录**

运行交互式扫码登录流程：
```bash
picoclaw auth weixin
```
用微信手机端扫描打印出的二维码。登录成功后，token 会自动保存到配置文件。

**2. 配置**

（可选）在 `allow_from` 中填入你的微信用户 ID，限制可以与机器人对话的用户：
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

**3. 运行**
```bash
picoclaw gateway
```

</details>

<a id="matrix"></a>
<details>
<summary><b>Matrix</b></summary>

**1. 准备 Bot 账号**

* 使用你的 homeserver（如 `https://matrix.org` 或自建）
* 创建 Bot 用户并获取 access token

**2. 配置**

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

**3. 运行**

```bash
picoclaw gateway
```

完整选项（`device_id`、`join_on_invite`、`group_trigger`、`placeholder`、`reasoning_channel_id`）请参考 [Matrix 渠道配置指南](../channels/matrix/)。

</details>

<a id="qq"></a>
<details>
<summary><b>QQ</b></summary>

**快速设置（推荐）**

QQ 开放平台提供了一键创建 OpenClaw 兼容机器人的页面：

1. 打开 [QQ 机器人快速创建](https://q.qq.com/qqbot/openclaw/index.html)，扫码登录
2. 机器人自动创建 — 复制 **App ID** 和 **App Secret**
3. 配置 PicoClaw：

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

4. 运行 `picoclaw gateway`，打开 QQ 与机器人聊天

> App Secret 仅显示一次，请立即保存 — 再次查看将强制重置。
>
> 通过快速创建页面创建的机器人初始仅限创建者使用，不支持群聊。如需启用群聊访问，请在 [QQ 开放平台](https://q.qq.com/) 配置沙箱模式。

**手动设置**

如果你更喜欢手动创建机器人：

* 登录 [QQ 开放平台](https://q.qq.com/) 注册成为开发者
* 创建 QQ 机器人 — 自定义头像和名称
* 从机器人设置中复制 **App ID** 和 **App Secret**
* 按上述方式配置并运行 `picoclaw gateway`

</details>

<a id="slack"></a>
<details>
<summary><b>Slack</b></summary>

**1. 创建 Slack App**

* 前往 [Slack API](https://api.slack.com/apps) 创建新应用
* 在 **OAuth & Permissions** 中添加 Bot 权限范围：`chat:write`、`app_mentions:read`、`im:history`、`im:read`、`im:write`
* 将应用安装到你的工作区
* 复制 **Bot Token**（`xoxb-...`）和 **App-Level Token**（`xapp-...`，启用 Socket Mode 后获取）

**2. 配置**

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

**3. 运行**

```bash
picoclaw gateway
```

</details>

<a id="irc"></a>
<details>
<summary><b>IRC</b></summary>

**1. 配置**

```json
{
  "channel_list": {
    "irc": {
      "enabled": true,
      "type": "irc",
      "server": "irc.libera.chat:6697",
      "tls": true,
      "nick": "picoclaw-bot",
      "channels": ["#your-channel"],
      "password": "",
      "allow_from": []
    }
  }
}
```

可选：`nickserv_password` 用于 NickServ 认证，`sasl_user`/`sasl_password` 用于 SASL 认证。

**2. 运行**

```bash
picoclaw gateway
```

Bot 将连接到 IRC 服务器并加入指定的频道。

</details>

<a id="dingtalk"></a>
<details>
<summary><b>钉钉 (DingTalk)</b></summary>

**1. 创建 Bot**

* 前往 [开放平台](https://open.dingtalk.com/)
* 创建内部应用
* 复制 Client ID 和 Client Secret

**2. 配置**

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

> `allow_from` 留空表示允许所有用户，或指定钉钉用户 ID 限制访问。

**3. 运行**

```bash
picoclaw gateway
```

</details>

<a id="line"></a>
<details>
<summary><b>LINE</b></summary>

**1. 创建 LINE Official Account**

- 前往 [LINE Developers Console](https://developers.line.biz/)
- 创建 Provider → 创建 Messaging API Channel
- 复制 **Channel Secret** 和 **Channel Access Token**

**2. 配置**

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

> LINE Webhook 挂载在共享 Gateway 服务器上（`gateway.host`:`gateway.port`，默认 `127.0.0.1:18790`）。

**3. 设置 Webhook URL**

LINE 要求 HTTPS Webhook。使用反向代理或隧道：

```bash
# 示例：使用 ngrok（Gateway 默认端口 18790）
ngrok http 18790
```

然后在 LINE Developers Console 中将 Webhook URL 设置为 `https://your-domain/webhook/line` 并启用 **Use webhook**。

**4. 运行**

```bash
picoclaw gateway
```

> 在群聊中，Bot 仅在被 @提及时回复。回复会引用原始消息。

</details>

<a id="feishu"></a>
<details>
<summary><b>飞书 (Feishu)</b></summary>

PicoClaw 通过 WebSocket/SDK 模式连接飞书 — 无需公网 Webhook URL 或回调服务器。

**1. 创建应用**

* 前往 [飞书开放平台](https://open.feishu.cn/) 创建应用
* 在应用设置中启用 **机器人** 能力
* 创建版本并发布应用（应用必须发布后才能生效）
* 复制 **App ID**（以 `cli_` 开头）和 **App Secret**

**2. 配置**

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

可选：`encrypt_key` 和 `verification_token` 用于事件加密（生产环境推荐）。

**3. 运行并聊天**

```bash
picoclaw gateway
```

打开飞书，搜索你的机器人名称即可开始聊天。也可以将机器人添加到群组 — 使用 `group_trigger.mention_only: true` 设置为仅在 @提及时回复。

完整选项请参考 [飞书渠道配置指南](../channels/feishu/README.zh.md)。

</details>

<a id="wecom"></a>
<details>
<summary><b>企业微信 (WeCom)</b></summary>

PicoClaw 现在将企业微信统一为一个基于 WebSocket 的 AI Bot 渠道。
它不再需要公网 webhook 回调地址。

完整配置说明和迁移说明请参考 [企业微信配置指南](../channels/wecom/README.zh.md)。

**推荐快速接入**

**1. 认证**

```bash
picoclaw auth wecom
```

该命令会显示二维码，等待你在企业微信里确认，然后把 `bot_id` 和 `secret` 写入 `channels.wecom`。

**2. 如需手动配置**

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

**3. 运行**

```bash
picoclaw gateway
```

> 这个分支中旧的 `wecom_app` 和 `wecom_aibot` 配置已经被统一的 `channels.wecom` 替代。

</details>

<a id="onebot"></a>
<details>
<summary><b>OneBot（通过 OneBot 协议连接 QQ）</b></summary>

OneBot 是 QQ 机器人的开放协议。PicoClaw 通过 WebSocket 连接任何 OneBot v11 兼容实现（如 [Lagrange](https://github.com/LagrangeDev/Lagrange.Core)、[NapCat](https://github.com/NapNeko/NapCatQQ)）。

**1. 设置 OneBot 实现**

安装并运行 OneBot v11 兼容的 QQ 机器人框架，启用其 WebSocket 服务器。

**2. 配置**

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

| 字段 | 说明 |
|------|------|
| `ws_url` | OneBot 实现的 WebSocket URL |
| `access_token` | 认证用的访问令牌（如果在 OneBot 中配置了的话） |
| `reconnect_interval` | 重连间隔（秒）（默认：5） |

**3. 运行**

```bash
picoclaw gateway
```

</details>

<a id="maixcam"></a>
<details>
<summary><b>MaixCam</b></summary>

专为 Sipeed AI 摄像头硬件设计的集成通道。

```json
{
  "channel_list": {
    "maixcam": {
      "enabled": true,
      "type": "maixcam"
    }
  }
}
```

```bash
picoclaw gateway
```

</details>

<a id="mqtt"></a>
<details>
<summary><b>MQTT</b></summary>

任意 MQTT 客户端均可通过 Broker 与 PicoClaw 通信。设备或服务向 Broker 发布请求，PicoClaw 订阅后处理并将响应发布回去。

**1. 配置**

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

用户名和密码存储于 `~/.picoclaw/.security.yml`：

```yaml
channel_list:
  mqtt:
    settings:
      username: your_username
      password: your_password
```

**Topic 格式**

```
{prefix}/{agent_id}/{client_id}/request    # 客户端 → PicoClaw
{prefix}/{agent_id}/{client_id}/response   # PicoClaw → 客户端
```

`client_id` 由客户端自行指定，用于区分不同设备或会话。

**2. 运行**

```bash
picoclaw gateway
```

**3. 测试**

```bash
# 发送消息
mosquitto_pub -t "/picoclaw/assistant/device1/request" \
  -m '{"text": "你好"}'

# 订阅响应
mosquitto_sub -t "/picoclaw/assistant/device1/response"
```

完整配置选项请参考 [MQTT 渠道文档](../channels/mqtt/README.zh.md)。

</details>
