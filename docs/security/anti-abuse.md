---
description: "PicoClaw anti-abuse quotas: per-sender inbound rate limiting and daily token budgets per session and per sender."
---
# Anti-Abuse Quotas

PicoClaw provides two independent, opt-in controls for limiting abuse from chat
users:

- a per-sender **inbound rate limit** enforced by the channel layer;
- daily **token budgets** enforced by the agent for a conversation and for a
  sender across a channel.

Both are disabled by default and never affect the outbound platform rate limits
described in [Dynamic Rate Limiting](../reference/rate-limiting.md).

## Per-sender inbound rate limit

The limit is configured per channel instance with the common
`inbound_rate_limit` block:

```json
{
  "channel_list": {
    "telegram": {
      "enabled": true,
      "inbound_rate_limit": {
        "enabled": true,
        "messages_per_minute": 2,
        "burst": 2
      },
      "settings": {
        "token": "YOUR_TELEGRAM_BOT_TOKEN"
      }
    }
  }
}
```

| Field | Type | Default | Description |
|---|---|---|---|
| `enabled` | bool | `false` | Turns the per-sender limit on for this channel instance |
| `messages_per_minute` | int | `2` | Sustained message rate allowed per sender |
| `burst` | int | `2` | Messages a sender may send back-to-back before the sustained rate applies |

The limiter is a token bucket keyed by the channel instance name and the
sender's canonical identity. The bucket starts with `burst` tokens and refills
at `messages_per_minute / 60` tokens per second. With the defaults, a sender can
send two messages immediately and then one message every 30 seconds.

Messages over the limit are dropped before they reach the agent. Dropped
messages do not trigger typing indicators, reactions, placeholders, or any LLM
work. PicoClaw logs the drop at debug level and emits the
`channel.inbound_rate_limited` runtime event.

Rules and validation:

- `enabled: true` with omitted or zero values uses the defaults above.
- Negative `messages_per_minute` or `burst` values reject the configuration.
- Senders without a stable ID are not rate limited.
- The limit applies to messages that would otherwise be processed; messages
  already rejected by `allow_from` are ignored first.
- Control-plane messages bypass the limit: `/stop` and token-form exec approval
  replies (`approve <token>` / `deny <token>`) must never be dropped. The bare
  `approve` / `deny` short form is not exempt because, with no request pending,
  it is ordinary chat and would let a sender bypass the limit by repeating it.

## Daily token budgets

Token budgets use provider-reported token usage and are configured globally for
all agents:

```json
{
  "agents": {
    "defaults": {
      "daily_session_token_budget": 100000,
      "daily_sender_token_budget": 300000
    }
  }
}
```

| Field | Type | Default | Description |
|---|---|---|---|
| `daily_session_token_budget` | int | `0` (off) | Maximum tokens one session may spend per local calendar day |
| `daily_sender_token_budget` | int | `0` (off) | Maximum tokens one sender may spend per local calendar day across a channel |

Environment overrides: `PICOCLAW_AGENTS_DEFAULTS_DAILY_SESSION_TOKEN_BUDGET`
and `PICOCLAW_AGENTS_DEFAULTS_DAILY_SENDER_TOKEN_BUDGET`.

Both limits are checked independently:

- the session budget is keyed by the session key (the conversation);
- the sender budget is keyed by `(channel, canonical sender ID)`, so it applies
  across conversations on that channel.

Behavior:

- PicoClaw checks both budgets before starting a new turn and before every LLM
  call inside a turn. A turn that crosses a budget stops before the next LLM
  call.
- When a budget is exhausted, every blocked message receives a notice with the
  used and limit values and the local-midnight reset. There is no silent mode.
- Sub-turns charge their usage to the root turn's session and sender, so
  delegating work does not bypass the budgets.
- Messages that arrive while a turn is running are checked before they are
  admitted to that turn. When they run as a continuation turn, their usage is
  charged to the sender that admitted the batch; in a mixed-sender group batch
  the most recently admitted sender is used.
- Heartbeat runs are exempt because they have no user sender and are bounded by
  their own configuration.
- The counters reset at local midnight. They persist in
  `<workspace>/state/token_budget.json` (mode `0600`); writes are throttled to
  about once every 30 seconds and flushed on shutdown, so a crash can lose at
  most the last interval.
- Counters are only recorded while at least one budget is enabled. Enabling a
  budget mid-day starts counting from the first LLM call after it is enabled.
- `/new` creates a new session with a fresh session budget. The sender budget is
  unaffected.
- Only provider-reported usage is counted. Requests made to providers that do
  not report token usage cannot be budgeted.

Blocked budgets emit the `agent.token_budget_exceeded` runtime event with
`scope`, `used_tokens`, `limit_tokens`, `channel`, and `sender_id` attributes.
