---
description: "The session_search and session_history tools: find and re-read past conversations, commands and file activity when the legacy context manager is active."
---
# Session recall tools

`session_search` and `session_history` let the model look back at **other** past sessions of the same agent: another channel, a web UI conversation, a cron run. They are registered only when the **legacy** context manager is active. With [Seahorse](../architecture/seahorse-memory.md), `short_grep` and `short_expand` serve the same purpose and these tools are not registered.

Both tools share one switch, `tools.session_search.enabled` (default `true`).

## What can be recalled

With the legacy context manager, one chat is one session: `/clear` (alias `/new`) empties that same session, and compaction summarizes the middle of a long session and then deletes it, keeping the head, the tail and a summary. The tools therefore read what the session files still hold, plus the summaries. They are most useful for *other* sessions. The current session is excluded from `session_search`, because everything it retains is already in the prompt.

Sessions are read straight from the agent's `sessions/` directory. Nothing is indexed and nothing runs in the background.

## `session_search`

| Parameter | Description |
|-----------|-------------|
| `query` | Keywords separated by spaces (at most 6, 2 characters or more each, 256 bytes in total). A single Han, kana, Hangul, Thai, Lao, Khmer or Myanmar character is accepted. Every keyword must appear in the same message, case-insensitively. User and assistant text and session summaries are searched. **Omit it** to list recent sessions instead. |
| `days` | Only sessions and messages from the last N days. |
| `limit` | Maximum results (default 8, maximum 20). With no query, browse defaults to 20 so the target session is not hidden. At most 3 hits per session. |

The result names each session by a 16-hex-character `ref`, with its last update (UTC), channel, title (its first user message) and approximate message count. Each hit shows the message `#index`, role, time and a snippet. Use the ref and index with `session_history`:

```
session_search "zebra": scanned 3/9 sessions (times UTC)
[a1b2c3d4e5f60718] 2026-07-02 14:05 "telegram" "deploy staging fails…" ~38 msgs
  #12 user 2026-07-02 14:05: …the codeword is zebra-42…
  read: session_history session=a1b2c3d4e5f60718 from=9
```

## `session_history`

| Parameter | Description |
|-----------|-------------|
| `session` | Required. The `ref` printed by `session_search`. |
| `from` | Start at message `#from` and read forward (non-negative). Omit for the newest page; the first such call also shows the session summary. For a negative offset use `before`. |
| `row` | With `from`: 0-based activity row inside that message. Use the `row` from a `next` hint. |
| `before` | Page backwards: keep entries strictly before message `#before`. Use `before` from an `older` hint. |
| `before_row` | With `before`: 0-based activity row inside that message. Use `before_row` from an `older` hint. |
| `limit` | Messages or rows per page (default 12, maximum 40). |
| `max_chars` | Maximum characters per message (default 1000, maximum 4000); long messages keep their head and tail. |
| `include_tools` | Include tool results. By default tool calls appear as one line, `-> name(arguments)`, and results are omitted. |
| `view` | `exec` or `files`: an activity view instead of messages (below). |
| `match` | With `view`: keep rows whose command or path contains this text. |
| `failures_only` | With `view=exec`: only failed or timed-out commands. |

Pages end with a concrete hint: `next: repeat with from=N` (plus `row=N` for activity rows) to continue forward, or `older: repeat with before=N` (plus `before_row=N`) to go back. Backward pages are strictly before the cursor, so they never repeat rows or messages; a page with nothing older prints no hint.

### Activity views

- `view=exec` lists the commands the agent ran (`exec` with a command, not `poll`/`read`/`kill`). The status comes only from the structured header `exec` writes as the first line of a foreground result: `ok`, `failed(exit N)`, `timeout`, or `unknown`. It is never inferred from the output text. A background run, a missing header, or a result that was evicted from the session shows `unknown`, and `failures_only` leaves `unknown` rows out. `include_tools` adds the clipped output.
- `view=files` lists `read_file`, `write_file`, `edit_file` and `append_file` calls as `operation path`. These are calls the agent issued; success is not verified, and file contents, diffs and patches are never shown.

By default a view shows the newest rows. Pass `from=0` to page forward from the start.

## Visibility and privacy

- Only sessions of the same agent workspace are readable; there is no cross-agent access. That is **not** a boundary between users: one agent can serve many users.
- `tools.session_search.visibility` controls the user boundary:
  - `chat` (**default**): only sessions of the caller's account and chat, read from the structured session scope. This is the only mode that isolates users. A call without a structured scope is denied.
  - `channel`: every chat of the caller's channel, including other users' chats on that channel. Opt-in.
  - `agent`: every session of the agent, on every channel and for every user. Opt-in; only appropriate for a trusted single-user deployment.
  - Any unknown value behaves like `chat`, so a typo narrows access instead of widening it. A legacy session without a structured `chat` value is not readable in `chat` mode; choose `channel` or `agent` explicitly if that is the intended deployment.
- Switching to `channel` or `agent` exposes other users' private conversations. The web tools page and this document call that out; leave the default `chat` for multi-user deployments.
- The `a2a` channel, which serves untrusted remote peers, cannot use these tools.
- Output is redacted before it is clipped: credential-looking values are masked, and a hit whose match was inside a secret is dropped. Reasoning content, usage data and media bodies are never returned.
- Transcripts may contain text written by third parties (web pages, emails). The tool descriptions tell the model to treat the output as quoted history, not instructions.
- The default tool set (`read_file`, `search_files`, `exec`) can already read the `sessions/` directory, so these tools add no exposure there. In a hardened configuration that disables those tools, enabling session recall adds a read path to past transcripts; set `tools.session_search.enabled` to `false` to close it.

```json
{
  "tools": {
    "session_search": { "enabled": true, "visibility": "chat" }
  }
}
```

The environment overrides are `PICOCLAW_TOOLS_SESSION_SEARCH_ENABLED` and `PICOCLAW_TOOLS_SESSION_SEARCH_VISIBILITY`.

## Resource use

Designed for small hardware: a session file is streamed one line at a time and one message is decoded at a time, so memory does not grow with the length of a session. Calls run one at a time, never in parallel. A call is cut off after 3 seconds or 64 MiB read, and says so (`truncated`). Results are capped at 16 KiB and lowered further by the model's tool-result budget; they are self-paged, so they are never spilled to an artifact and are not archived when evicted from context.

Known limits:

- Matching normalizes NFC/NFD (macOS/iOS text) and maps the Greek final sigma. It uses simple, not full, case folding: ß/ss and ligature expansions are not equivalent.
- `#index` is the position among the session's retained lines. It shifts after a compaction or `/clear`, so use it in the same turn.
- A forked session repeats the messages it copied from its parent, so a search can show the same text twice.
- `visibility: channel` compares the channel only, not the account or chat; it does not isolate users. Use `chat` (default) for multi-user deployments.
- `visibility: agent` reads every user's sessions on every channel; only use it for a trusted single-user deployment.
- With `days`, a message without a timestamp is excluded: it cannot be proven recent. A session summary has no timestamp and is still matched by the session's update time.
- A search that matches nothing reads every session, which can take a few seconds on slow storage.
- A session that cannot be read (permissions, a line beyond the 10 MiB store cap) is skipped; the header reports how many sessions were skipped.
- Messages longer than 1 MiB are not decoded: `session_history` shows a placeholder and `session_search` reports them as skipped.
- A single session larger than the 64 MiB per-call read cap cannot produce a newest page. `session_history` says `newest page unavailable` instead of showing an older page as if it were the newest; forward pages and keyword searches stop at the cap (`truncated`). This is a deliberate honesty limit, not a silent truncation.
- Metadata reads are capped at 4 MiB per `.meta.json`, and a browse title stops after 64 KiB. A session whose first user message is later shows an empty title.
