---
description: "PicoClaw tools reference: every tool family, its config.json switch, parameters, and runtime behaviour."
---
# Tools

PicoClaw registers its tools dynamically at runtime. Each one can be enabled or disabled under `tools` in `config.json`; the [tool switch table](../reference/tools_configuration.md#tool-switches) lists every tool with its switch, default state, and documentation.

## Tool families

| Family | Tools | Documentation |
|--------|-------|---------------|
| Filesystem | `read_file`, `write_file`, `edit_file`, `append_file`, `delete_file`, `list_dir`, `search_files` | [Filesystem tools](filesystem.md) |
| Web | `web_search`, `web_fetch` | [Web tools](web.md) |
| Command execution | `exec` | [Exec tool](exec.md) |
| Scheduling | `cron` | [Cron tool](cron.md), [Scheduled tasks and cron jobs](../reference/cron.md) |
| Messaging | `message`, `reaction` | [Messaging tools](messaging.md) |
| Media | `load_image`, `load_video`, `send_file`, `send_tts`, `image_generate` | [Media tools](media.md), [Image generation](image-generation.md) |
| Subagents | `spawn`, `spawn_status` | [Subagent tools](subagents.md) |
| Skills registry | `find_skills`, `install_skill` | [Skills tools](skills.md) |
| MCP | `mcp_<server>_<tool>`, `tool_search`, `tool_describe`, `tool_call` | [MCP tools](mcp.md) |
| Browser automation (MCP) | `mcp_playwright_browser_*` (navigate, snapshot, click, type, screenshot, …) | [Browser automation](browser-automation.md) |
| Browser handoff (MCP) | `mcp_<server>_browser_handoff` | [Browser handoff](browser-handoff.md) |
| Hardware | `i2c`, `spi`, `serial` | [Hardware tools](hardware.md) |
| Planning | `todo` | [Todo planning tool](todo.md) |
| Introspection | `self` | [Self tool](self.md) |
| Memory | `memory` | [Memory tool](memory.md) |
| Session recall | `session_search`, `session_history` | [Session recall tools](session-recall.md); registered only when the legacy context manager is active |
| Seahorse retrieval | `short_grep`, `short_expand` | [Seahorse memory](../architecture/seahorse-memory.md); registered automatically when Seahorse is the active context manager |

## Global settings

These apply to every tool and live in the same `tools` block:

- **Path access** — [`allow_read_paths` and `allow_write_paths`](../reference/tools_configuration.md#path-access) extend the workspace sandbox; protected credential files are always denied.
- **Result filtering** — [`filter_sensitive_data` and `filter_min_length`](../reference/tools_configuration.md#sensitive-data-filtering) redact exact configured secret values from tool results before they reach the model. This is defense in depth, not a DLP boundary; encoded or transformed output bypasses it.
- **Large results** — [model-aware tool-result budgets](../reference/tools_configuration.md#large-tool-results) spill oversized tool output to a workspace artifact with a bounded inline preview.

When a user message arrives while an agent is mid-turn, [steering](../architecture/steering.md) interrupts the tool loop after the current tool (or parallel segment) finishes. Any remaining tool calls in that turn are skipped and receive `"Skipped due to queued user message."` as their result, so the LLM context is complete before the user's message is injected.

Tool visibility can be narrowed per agent and per request, on top of the global switches:

- an `AGENT.md` frontmatter `tools:` list restricts which registered tools an agent can see;
- `turn_profile` can further narrow exposed tools for specific requests (see [Configuration](../guides/configuration.md)).

## Deep dives

- [Image Generation](image-generation.md): configure the `image_generate` tool with OpenAI, Gemini, or OpenRouter models.
- [Browser automation](browser-automation.md): drive a real Chromium browser through Playwright MCP, including CDP and managed-browser setups.
- [Browser handoff](browser-handoff.md): hand payment, sign-in/2FA, CAPTCHA, verification or consent steps to the user in an isolated browser with a live private view, without exposing credentials to the model.
