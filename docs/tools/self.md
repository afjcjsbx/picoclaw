---
description: "The self tool: read PicoClaw's effective configuration with credentials redacted, and optionally switch the model used by the current session."
---
# Self Tool

The `self` tool lets the model inspect PicoClaw's effective configuration and, when explicitly enabled, change the model used by the current conversation for subsequent turns. It is disabled by default.

## Configuration

> The snapshot removes credentials, but it still reveals non-secret operational configuration such as workspace paths, model names, MCP commands and channel settings. Enable the tool only for users and channels you trust with that information.

```json
{
  "tools": {
    "self": {
      "enabled": true,
      "write": false
    }
  }
}
```

| Key | Type | Default | Description |
|-----|------|---------|-------------|
| `tools.self.enabled` | bool | `false` | Registers the `self` tool. |
| `tools.self.write` | bool | `false` | Enables `set_model` and `reset_model`. When false the tool is read-only. |

Environment overrides: `PICOCLAW_TOOLS_SELF_ENABLED` and `PICOCLAW_TOOLS_SELF_WRITE`.

In the Web UI, open **Tools**, find `self`, and use the main switch to enable it. The **Allow model changes** switch controls `tools.self.write`.

## Actions

### `get_config`

Returns the effective configuration as JSON. The response has this shape:

```json
{
  "config": { "...": "..." },
  "session": {
    "agent_id": "main",
    "model": "fast-model",
    "model_overridden": true
  },
  "write": true
}
```

`session` is present when the tool runs inside an agent turn. `model` is the model that will serve the next turn; `model_overridden` is true when it comes from `set_model` rather than the configured agent.

The snapshot covers the same configuration PicoClaw is running with, including `agents`, `model_list`, `channel_list`, `tools`, `session`, `gateway`, plugins and hooks.

#### Redaction

Credentials are never included:

- `SecureString` and `SecureStrings` fields (model API keys, channel tokens, web search keys, MCP OAuth tokens, and so on) are omitted by their JSON marshaling.
- Plaintext credential fields are replaced with `[REDACTED]`, including names like `api_key`, `token`, `secret`, `password`, `passphrase`, `credential` or `authorization`.
- Values inside `env`, `env_set`, `environment`, `headers` and `custom_headers` maps are replaced with `[REDACTED]` while their names remain visible.
- `channel_list.*.allow_from` entries and `channel_list.*.reasoning_channel_id` are replaced with `[REDACTED]`. The `*` wildcard and an empty list stay visible, so the model can still tell whether a channel accepts everyone. Identifiers inside channel-specific `settings` are not covered.
- `tools.message.targets.*.chat_id` is replaced with `[REDACTED]`, and so is the chat part of `<channel>:<chat_id>` entries in `from`; alias names and channels stay visible.
- Strings that embed a credential assignment such as `token=...`, `api_key=...` or `password=...` are replaced with `[REDACTED]`.
- Credentials embedded in a URL (`scheme://user:password@host`) are removed while the endpoint stays visible.

Redaction is best effort for unusual custom plugin payloads. The tool never returns the actual provider API key or channel token.

### `set_model`

```json
{"action": "set_model", "model": "fast-model"}
```

`model` must be a `model_name` from `config.model_list`. The change applies to the current session only and starts on the next turn; the turn that calls the tool finishes on its current model.

Session model overrides are kept in memory:

- `/clear` restores the configured model.
- `/model <name>` replaces the session override and changes the agent's model.
- A config reload drops every session override.
- Restarting PicoClaw drops every session override.

### `reset_model`

```json
{"action": "reset_model"}
```

Drops the session override so the configured agent model applies again. It is idempotent.

## Read-only mode

With `tools.self.write: false` (the default when the tool is enabled), `get_config` works but `set_model` and `reset_model` return an error. The tool description tells the model that it is in read-only mode.

## Examples

Inspect the configuration:

```json
{"action": "get_config"}
```

Switch the current conversation to a cheaper model:

```json
{"action": "set_model", "model": "cheap-model"}
```

Return to the configured model:

```json
{"action": "reset_model"}
```

## Related

- [Tools configuration reference](../reference/tools_configuration.md#tool-switches)
- [Configuration guide](../guides/configuration.md)
- [Model list and providers](../guides/providers.md)
