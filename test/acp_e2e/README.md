# PicoClaw ACP end-to-end tests

Black-box tests for `picoclaw acp`. They build the real binary with
`-tags goolm,stdjson,acp`, spawn it over stdin/stdout, and drive it with
newline-delimited JSON-RPC 2.0. The LLM is a local OpenAI-compatible HTTP
server with scripted replies, so the tests are deterministic, offline, and do
not need credentials.

## Run

```bash
GOTOOLCHAIN=auto go test -tags acp -count=1 -timeout 20m ./test/acp_e2e -v
```

The first run builds the binary once (about 30-60s); later runs reuse the Go
build cache. Some tests intentionally assert the behavior required by the ACP
schema, not the current behavior, so a red test marks a review finding.

To run only the green regression set:

```bash
GOTOOLCHAIN=auto go test -tags acp -count=1 -timeout 15m ./test/acp_e2e \
  -run 'TestInitialize|TestJSONRPCFraming|TestStdout|TestSessionNewValidation|TestSessionConfig|TestSessionLimit|TestSessionLoad(Replays|Unknown|WhileActive|DoesNotLeak)|TestPermission|TestCancelActive|TestCancelIdle|TestCancelUnknown|TestCancelAfter|TestCancelWhile(Tool|Permission)|TestDoubleCancel|TestCancelDoesNotLeak|TestPromptText|TestPromptContent|TestSlash|TestSecondPrompt|TestConcurrent|TestProviderFailure|TestReasoning|TestEmptyPrompt|TestTool(Result|Call|Failure|Kind)|TestFileWrite|TestWrite|TestDiff|TestPlanMode|TestMissingFile|TestEOF|TestPermissionPending|TestModel(Selection|Switch|Flag)|TestSetSessionModel|TestSetConfig|TestSetMode|TestMessageUnderLimit'
```

## Coverage

| File | Area |
|---|---|
| `harness_test.go` | Binary build, NDJSON client, fake OpenAI-compatible server, permission policies |
| `protocol_test.go` | `initialize`, JSON-RPC framing, batch/id validation, stdout hygiene |
| `session_test.go` | `session/new` validation, config shape, limit, `session/load` replay and restart persistence |
| `prompt_test.go` | Content blocks, stop reasons, slash commands, concurrency, provider failures, reasoning, max tool iterations |
| `tools_test.go` | Tool lifecycle, failed results, write/edit/append diffs, redaction, large/binary files, plan mode, kind mapping |
| `permissions_test.go` | allow/reject once/always, remembered scope, malformed responses, cancel while pending, secret redaction, safe commands |
| `config_test.go` | model/mode config options, per-session isolation, model switch mid-turn, `--model`, fallbacks |
| `cancellation_test.go` | active/idle/unknown/immediate cancel, cancel while tool or permission is pending, no leaked output |
| `shutdown_test.go` | stdin EOF, SIGINT, SIGTERM, shutdown during a turn, permission pending at shutdown |
| `stream_test.go` | token streaming, reasoning chunks, tool-turn text, fallback to non-streaming |
| `limits_test.go` | `--max-message-bytes`, oversized messages, just-under-limit messages |

## Known failing expectations (review findings)

These tests fail on the reviewed revision and document defects:

| Test | Finding |
|---|---|
| `TestSIGTERMExitsCleanly`, `TestSIGINTExitsCleanly`, `TestSignalDuringTurnDoesNotHang` | Signals do not terminate the process while stdin is open; `Peer.Serve` blocks in `bufio.Scanner.Scan` and closing `os.Stdin` does not interrupt a blocking read. |
| `TestOversizedMessageDoesNotKillTheProcess`, `TestCustomMessageLimitRejectsOversize` | A single line above `--max-message-bytes` exits the whole process with code 3 and no JSON-RPC error, dropping every live session. |
| `TestSessionNewRequiresCWD`, `TestSessionNewRequiresAbsoluteCWD` | `session/new` accepts a missing or relative `cwd` when it resolves to the process working directory; ACP requires an absolute path. |
| `TestModelFallbacksSurviveSessionPolicy` | The per-session model policy always rewrites the model and collapses the configured fallback chain to one candidate. |
| `TestCancelImmediatelyAfterPrompt` | A `session/cancel` that arrives before the prompt handler registers its turn is a no-op; the turn runs to `end_turn`. |
| `TestCancelResolvesPendingToolCall` | Canceling a turn drops the final tool updates, leaving the client with a tool call stuck in `pending`. |
| `TestStreamingEmitsAppendedChunks` | Token streaming is never used: the runtime clears `cfg.Channels`, so `channelStreamingConfig("acp")` is always disabled and `BeginStream` is dead code. |
| `TestToolTurnInterimTextIsDelivered` | Assistant text that accompanies a tool call is dropped by the Pico-specific "explanation duplicates tool card" dedupe; ACP tool cards have no explanation. |
| `TestMaxToolIterationsStopReason` | Hitting `max_tool_iterations` returns `end_turn` instead of ACP `max_turn_requests`. |
