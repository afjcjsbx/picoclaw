# Prompt injection defense

PicoClaw wraps untrusted external content in a nonce-marked boundary before it
reaches the model:

- web search and web fetch results, including persisted truncated web artifacts;
- MCP text and error results, large MCP artifacts, and plugin MCP tool results;
- inbound messages from groups/channels and unrecognized direct senders;
- plugin MCP hook context appended to a prompt, hook-respond tool results, and
  tool results replaced by an `after_tool` hook (hook wrapping is idempotent on
  an existing authentic envelope, and raw hook results carry provenance for a
  single envelope at provider projection);
- A2A tool results and inbound A2A channel messages (always untrusted);
- session recall results (`session_search` and `session_history`);
- seahorse retrieval results (`short_grep`, `short_expand`), stored memory
  files injected into the system prompt, over-limit memory tool entries, and
  legacy/seahorse context summaries.

Each boundary header carries `Source:` and `Trust:` metadata (`untrusted` for
external ingress, `unknown` for mixed-provenance stored memory/summaries), and
single-line metadata values are passed through the shared header sanitizer
(control/newline removal, invisible-character stripping, whitespace collapse,
and truncation). Boundary ids are derived deterministically from the session
scope and sanitized content with a process-local key, so the same message or
summary keeps a byte-identical envelope across prompt rebuilds while external
content cannot forge a valid id.

The body is sanitized before wrapping: model chat-template special tokens and
forged boundary markers are neutralized, including both `EXTERNAL_UNTRUSTED_CONTENT`
and `UNTRUSTED_EXTERNAL_CONTENT` spellings, arbitrary marker attributes,
fullwidth characters, angle-bracket homoglyphs, and zero-width characters.
Suspicious-phrase detection folds invisibles, compatibility forms, combining
marks, leetspeak, and common Cyrillic/Greek confusables before matching; hits
are logged for monitoring and never block a result. This is defense in depth,
not a guarantee that every model will follow the boundary.

Raw external content is what session history and audit retain. Inbound messages
and tool results store the raw text plus provenance metadata; the nonce-marked
boundary is applied only when projecting the request to the model provider.
This keeps stored content readable, avoids re-wrapping the same payload across
turns, and leaves the provider projection as the single wrapping boundary.

Persisted untrusted artifacts carry a provenance marker with the raw payload;
`read_file` tags every protected page with provenance and the boundary is
applied once in the provider projection, so reading an artifact later cannot
bypass the boundary and artifacts are not double-wrapped.

## Trust policy

Trust comes from source metadata and follows the channel access policy. Direct
messages are trusted when `allow_from` is empty (the channel accepts everyone),
contains `*`, or matches the sender's platform or canonical ID. Group and
channel messages remain untrusted even when their sender is allowlisted. On an
open channel, use `allow_from` with the owner's IDs if only the owner should
retain trusted-DM behavior.

Inbound A2A channel messages are always untrusted: the A2A channel authenticates
remote peers with bearer tokens rather than `allow_from`, so those messages do
not inherit trusted-direct behavior. Local process hooks remain trusted host
configuration; external context they inject through the hook context and
hook-respond paths is wrapped when `wrap_hook_context` is enabled.

## Configuration

Under `tools.prompt_injection`, `enabled` is the master switch. `wrap_web`,
`wrap_untrusted_channels`, `wrap_mcp_results`, `wrap_hook_context`,
`wrap_a2a`, and `wrap_recall` control each ingress family. `wrap_recall`
covers stored and recalled context: session recall, seahorse tools, memory
injection, and context summaries. `log_suspicious`
enables warning logs and `max_wrapped_chars` limits the sanitized input body in
runes before it is wrapped; keeping the envelope intact prevents truncation
from removing its closing marker. Environment overrides use the
`PICOCLAW_TOOLS_PROMPT_INJECTION_` prefix.

Defaults enable all protection for configs loaded through PicoClaw because the
loader overlays user values onto `DefaultConfig`. When constructing `Config`
with a direct `json.Unmarshal`, initialize it from `DefaultConfig` first; a bare
zero-value struct cannot distinguish an omitted `enabled` field from `false`.

This wrapper does not prevent unsafe tool actions or data exfiltration. Keep
tool permissions, execution restrictions, and secret filtering enabled.
