---
description: "PicoClaw supports SMS through Twilio with signed inbound webhooks and outbound messages via the Twilio REST API."
---
> Back to [README](https://github.com/afjcjsbx/picoclaw/blob/main/README.md)

# SMS (Twilio)

PicoClaw supports SMS through [Twilio](https://www.twilio.com/). Inbound SMS arrive on the shared Gateway HTTP webhook (verified with Twilio's `X-Twilio-Signature`) and replies are sent through the Twilio Messages REST API.

The channel uses only the Go standard library, keeps bounded in-memory state, and runs no background polling loop.

## Configuration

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

`auth_token` is a secure field. Store it in `.security.yml` or provide it through the environment:

```yaml
channel_list:
  sms:
    settings:
      auth_token: "your-twilio-auth-token"
```

| Field | Type | Required | Description |
| --- | --- | --- | --- |
| `enabled` | bool | Yes | Whether to enable the SMS channel |
| `account_sid` | string | Yes | Twilio Account SID (starts with `AC`) |
| `auth_token` | string | Yes | Twilio Auth Token; stored securely |
| `phone_number` | string | Yes | Twilio SMS-capable number in E.164 format, used as the sender |
| `webhook_url` | string | Yes* | Exact public URL Twilio calls; required for signature validation |
| `webhook_path` | string | No | Local webhook path (default: `/webhook/sms`) |
| `insecure_no_signature` | bool | No | Disable signature validation when `webhook_url` is unset (local development only) |
| `allow_from` | array | No | Allowed sender numbers in E.164 format; empty means all senders |
| `reasoning_channel_id` | string | No | Optional ID to route reasoning/thinking output to a separate chat |

\* `webhook_url` may be omitted only when `insecure_no_signature` is `true`. Any client that can reach the webhook can then inject messages, so never use this in production.

Environment variables:

| Variable | Field |
| --- | --- |
| `PICOCLAW_CHANNELS_SMS_ACCOUNT_SID` | `account_sid` |
| `PICOCLAW_CHANNELS_SMS_AUTH_TOKEN` | `auth_token` |
| `PICOCLAW_CHANNELS_SMS_PHONE_NUMBER` | `phone_number` |
| `PICOCLAW_CHANNELS_SMS_WEBHOOK_URL` | `webhook_url` |
| `PICOCLAW_CHANNELS_SMS_WEBHOOK_PATH` | `webhook_path` |
| `PICOCLAW_CHANNELS_SMS_INSECURE_NO_SIGNATURE` | `insecure_no_signature` |

## Setup

1. In the [Twilio Console](https://console.twilio.com/), buy or select a phone number with SMS capability.
2. Copy the **Account SID**, **Auth Token**, and the phone number in E.164 format (for example `+15550001111`).
3. Expose the Gateway HTTP server over HTTPS with a reverse proxy or a tunnel:

   ```bash
   # Gateway default port is 18790
   ngrok http 18790
   ```

4. Set `webhook_url` to the exact public URL, for example `https://your-domain.com/webhook/sms`.
5. In the Twilio phone number settings, set **A message comes in** to that same URL using HTTP `POST`.
6. Set `allow_from` to the phone numbers allowed to talk to the agent, then start the gateway:

   ```bash
   picoclaw gateway
   ```

## Behavior and security

- **Signature validation**: every inbound request must carry a valid `X-Twilio-Signature` (HMAC-SHA1 over the configured `webhook_url` and sorted POST parameters). Missing or invalid signatures receive `403`.
- **Echo prevention**: messages whose `From` equals `phone_number` are ignored, matching Twilio's echo behavior.
- **Replay protection**: recent `MessageSid` values are ignored for 24 hours. The dedup cache is a fixed 256-entry ring with no background cleanup.
- **Text only**: SMS replies have Markdown stripped and are split by the Manager at 1600 characters (about 10 SMS segments). Media/MMS is not supported.
- **Bounded requests**: the webhook body is capped at 64 KiB; the Twilio API response read is capped at 8 KiB.
- **No extra dependencies**: the implementation uses only the Go standard library and runs fully event-driven.

See [Custom Builds](../../guides/custom-builds.md) for the `channel_sms` build tag.
