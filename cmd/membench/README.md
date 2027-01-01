# membench

End-to-end memory benchmark for PicoClaw's Seahorse context manager.

It runs the real `AgentLoop` for each question (Seahorse context assembly,
compaction, `short_grep`/`short_expand` tools) and compares it against a
full-history raw baseline. It reports:

- LoCoMo accuracy (`--dataset locomo`) or LongMemEval_S accuracy
  (`--dataset longmemeval_s`), overall and per category/question type;
- provider-reported context tokens used for the initial answer call and
  `tokens_saved_pct` relative to the full-history baseline;
- total answer-phase tokens (including tool iterations) and summarizer tokens
  used for compaction.

## Dataset formats

- **LoCoMo**: `locomo10.json` from `snap-research/locomo`. Turns keep their
  speaker/roles and session timestamps; `blip_caption` is included in the turn
  text. Category 5 (adversarial) questions use an abstention judge.
- **LongMemEval_S**: `longmemeval_s_cleaned.json` from
  `xiaowu0162/longmemeval-cleaned` (file can be passed directly with `--data`).
  Sessions keep roles, dates and the `Current Date` prompt. The judge uses the
  official per-type prompts (temporal off-by-one, knowledge update,
  single-session preference, abstention). If a directory contains more than one
  matching JSON file, pass the exact dataset file with `--data`.

## Modes

- `seahorse`: real Seahorse context manager, compaction prepared once per
  conversation with `/compact`, then one isolated workspace copy per question.
- `legacy`: PicoClaw's legacy context manager with the same token budget.
- `full`: full-history raw baseline (no compaction or truncation). This is the
  reference for `tokens_saved_pct`. It requires an answer model whose real
  provider context window can hold the entire conversation; the evaluator fails
  the sample if the provider reports a context-length overflow or if compaction
  is triggered, rather than reporting a compacted history as `full`.

Methodology note: `seahorse` exposes `short_grep`/`short_expand` through the real
Seahorse context manager, while `legacy` and `full` run with all tools disabled.
Accuracy differences therefore include the retrieval-tool capability, not only
context management. `tokens_saved_pct` compares only the initial answer call;
the total answer-phase tokens (including tool iterations) are reported
separately as `answer_context_tokens`.

Both answer and judge models must be configured; `--judge-model` defaults to
`--model`, and the summarizer uses the same agent model. `--retries` (>= 1)
sets the transient-error retry budget for answer, summarizer and judge calls.

## Usage

```bash
# LoCoMo smoke test (1 conversation, 2 questions)
MEMBENCH_API_BASE=http://host/v1 \
MEMBENCH_API_KEY=... \
MEMBENCH_MODEL=<model> \
go run ./cmd/membench run \
  --dataset locomo --data build/memdata/locomo10.json \
  --mode seahorse,full --budget 4000 \
  --max-samples 1 --limit 2 --out build/memout

# Full LoCoMo run
go run ./cmd/membench run \
  --dataset locomo --data build/memdata/locomo10.json \
  --mode seahorse,full --budget 4000 --concurrency 8 --out build/memout

# LongMemEval_S
go run ./cmd/membench run \
  --dataset longmemeval_s --data path/to/longmemeval_s.json \
  --mode seahorse,full --budget 4000 --sample-concurrency 8 \
  --out build/memout-lme

# Re-print a saved comparison
go run ./cmd/membench report --out build/memout
```

The provider protocol can be selected with `--provider` (for example
`opencode-go`, with `--api-base https://opencode.ai/inference/go`). The judge
uses the same production provider layer, including model-ID normalization,
protocol routing and session headers. Use `--judge-provider`,
`--judge-api-base`, `--judge-api-key` and `--judge-model` to score with a
different provider, endpoint or model.

`--budget` sets the agent `context_window` for `seahorse` and `legacy` modes.
Seahorse reserves output tokens, system prompt and tool definitions from this
window, so the effective history budget is smaller than `--budget`.

`--max-tokens` bounds answer-generation calls. Summarizer calls use the context
manager's own compaction budget, and the judge is capped separately at 64
output tokens because its verdict is only a short yes/no reply.

## Output

- `eval_<mode>_<sample>.json`: per-sample results with every question's answer,
  judge verdict, token usage (`answer`, `first_answer`, `summarizer`) and
  category metrics. Written incrementally as each sample completes.
- `results.json`: aggregated metrics per mode, including `accuracy_pct`,
  `by_category`, `context_tokens`, `tokens_saved_pct`,
  `total_context_tokens` and summarizer token counters.

A new `run`/`eval` clears previous `eval_*.json` and `results.json` files in
`--out` before starting, so results from different datasets or modes are never
mixed.

If a sample fails, the evaluator logs the error and continues with the other
samples and modes, still saving and printing the results collected so far; the
command exits non-zero at the end to signal the failed samples.

`tokens_saved_pct` is computed from the initial answer call input tokens
(`context_tokens`) against `full`. When `full` is not part of the run, the
field is `null` and the table prints `N/A`.

`accuracy_pct` comes from the LLM judge. `f1` / `token_f1` is a diagnostic
case-insensitive whitespace token-overlap F1; it does not apply the official
LoCoMo punctuation, article and stemming normalization, so compare it only
within this harness rather than with published LoCoMo F1 numbers.

## Migration notes

- The `membench ingest` subcommand was removed: `run`/`eval` now seed and
  prepare workspaces automatically.
- The token-retrieval `--eval-mode token` was removed; only LLM-judge
  evaluation (`llm` / `judge`) is supported.
- `--mode all` now runs `seahorse`, `legacy` and `full`.
