---
description: "PicoClaw ships a filesystem tool family for reading, writing, and searching files. Relative paths are resolved from the agent workspace."
---
# Filesystem tools

PicoClaw ships a filesystem tool family for reading, writing, and searching files. Relative paths are resolved from the agent workspace.

| Tool | What it does | Switch (default) |
|------|--------------|------------------|
| `read_file` | Read file contents, in byte-offset or line-numbered mode | `tools.read_file.enabled` (`true`) |
| `write_file` | Create a file; identical and append-shaped rewrites are safe, other replacements require a current full read plus `overwrite=true` | `tools.write_file.enabled` (`true`) |
| `edit_file` | Replace one exact text occurrence in a file | `tools.edit_file.enabled` (`true`) |
| `append_file` | Append content to a file (creates it if missing) | `tools.append_file.enabled` (`true`) |
| `delete_file` | Move a single regular file inside the writable sandbox to the workspace trash | `tools.delete_file.enabled` (`true`) |
| `list_dir` | List directory entries | `tools.list_dir.enabled` (`true`) |
| `search_files` | Regex content search or glob file search | `tools.search_files.enabled` (`true`) |

Every switch follows the environment variable pattern `PICOCLAW_TOOLS_<TOOL>_ENABLED` (for example `PICOCLAW_TOOLS_SEARCH_FILES_ENABLED=false`), except `read_file`, whose settings are configured in JSON only. See the [tool switch table](../reference/tools_configuration.md#tool-switches) for the full list of tools.

## Sandbox and path policy

The filesystem tools are always bound to the agent workspace and the readable/writable sandbox:

- `agents.defaults.restrict_to_workspace` (default `true`) keeps reads and writes inside the workspace.
- `agents.defaults.allow_read_outside_workspace` (default `false`) lets read-only tools access paths outside the workspace while keeping the restriction for writes and for `exec`.
- `tools.allow_read_paths` applies only to read-only filesystem tools; `exec` does not inherit it.
- `tools.allow_write_paths` applies to write tools (`write_file`, `edit_file`, `append_file`, `delete_file`) and to `exec`, which can read and modify every path it is granted.
- The agent's media temporary directory remains available to `exec` for attachment processing as an internal exception; it is not part of the user-configured read allowlist.
- The credential/protected-file policy always wins over allow paths. See [Protected local files](../reference/tools_configuration.md#protected-local-files) for the full deny list and symlink behavior.

These settings are global. There is no per-tool path configuration beyond the switches above.

## `read_file`

The tool selects one of three modes with `tools.read_file.mode`:

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `tools.read_file.enabled` | bool | `true` | Register the `read_file` tool |
| `tools.read_file.mode` | string | `auto` | `auto` = line-numbered text with raw-byte fallback for binary files; `lines` = line-numbered output only; `bytes` = raw byte-offset pagination only |
| `tools.read_file.max_read_file_size` | int | `65536` | Maximum bytes read per call (byte mode), and the default `length` |
| `tools.read_file.max_lines` | int | `2000` | Upper bound on a single line-mode read; `max_lines` requests above it are clamped |
| `tools.read_file.max_line_length` | int | `2000` | Maximum characters per line in the line-numbered view; the remainder is replaced by a ` ... [truncated]` marker |

**Auto mode** (`mode: "auto"`, default) inspects the first 512 bytes of the file. Text files are read in line mode, while binary-looking files fall back to byte mode instead of being rejected. The tool exposes both pagination styles, and passing `offset` or `length` explicitly forces byte mode, which is useful for minified text files with very long lines. For binary files, omitting both reads the default `max_read_file_size` range; passing either one selects raw byte pagination:

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `path` | string | yes | Path to the file to read |
| `start_line` | integer | no | Text files: line number to start from (1-indexed, inclusive). Default: `1` |
| `max_lines` | integer | no | Text files: maximum number of lines to read. Requests above `tools.read_file.max_lines` are clamped |
| `offset` | integer | no | Binary files or raw reads: byte offset to start reading from. Default: `0` |
| `length` | integer | no | Binary files or raw reads: maximum number of bytes to read. Default: `max_read_file_size` |

Passing both line and byte pagination arguments in the same call is rejected. Passing line arguments for a binary file returns an error that points at `offset`/`length`; omitting all pagination arguments lets auto mode pick the right one.

**Byte mode** (`mode: "bytes"`) reads raw content and supports pagination:

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `path` | string | yes | Path to the file to read |
| `offset` | integer | no | Byte offset to start reading from. Default: `0` |
| `length` | integer | no | Maximum number of bytes to read. Default: `max_read_file_size` |

**Line mode** (`mode: "lines"`) returns line-numbered output (`LINE_NUMBER|LINE_CONTENT`, 1-indexed) and supports partial reads of large text files:

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `path` | string | yes | Path to the file to read |
| `start_line` | integer | no | Line number to start from (1-indexed, inclusive). Default: `1` |
| `max_lines` | integer | no | Maximum number of lines to read. Requests above `tools.read_file.max_lines` are clamped |

Using `offset`/`length` in line mode (or `limit`) is rejected with an error, and byte mode rejects line arguments: each fixed mode only accepts its own pagination arguments. Line mode rejects binary-looking files with guidance to switch to `bytes`. Auto mode does not: it falls back to raw bytes automatically.

The line-mode header includes `first_line_byte_offset`, the 0-based byte offset where the first returned line starts. When a line is cut by `tools.read_file.max_line_length` or by the byte budget, the header adds a continuation hint with the raw byte offset of the first byte that was not shown and an inline-safe page size: 8 KiB, capped at `tools.read_file.max_read_file_size`. Follow the hint with `offset`/`length`; auto mode routes those arguments to a raw byte read, and the follow-up header carries the next offset until the line is exhausted. The suggested page keeps the follow-up result inline instead of spilling it to an artifact where the middle of the line would be omitted.

An empty file returns `[file is empty (0 bytes); do not retry]` in every mode, so the model does not keep re-reading a file that has no content.

Lines longer than `tools.read_file.max_line_length` characters are cut after that many characters with a ` ... [truncated]` marker and the read continues with the next line, so a single long line cannot consume the whole byte budget. The header gives the raw offset needed to read the omitted tail, so truncation stays recoverable without re-reading the prefix. If the byte budget itself runs out mid-line, the header points at the first raw byte that was not shown.

Both modes scrub credential-looking values from the rendered content before it reaches the model: well-known token formats and long machine-generated high-entropy strings are replaced with `[FILTERED]`, while ordinary identifiers, prose, and hex hashes stay visible. Headers and line numbers still refer to the raw file, so reads continue normally after a masked value. See [Built-in redaction in search results, file reads, and edit diffs](../security/sensitive_data_filtering.md#built-in-redaction-in-search-results-file-reads-and-edit-diffs).

`read_file` output is exempt from the generic large-base64 omission: a long base64-like run in a file stays visible instead of being replaced by an omission notice. Other tools keep the guard, and data URLs and invisible Unicode are still stripped.

`read_file` is never spilled: it pages the original file itself (the tool marks its own pages, so a result a hook builds under the same name is bounded like any other), and neither the per-result budget nor the per-turn aggregate reduces a page. Its page budget follows the model-aware tool-result budget of the model serving the turn, up as well as down. The page budget is a byte cap derived from the effective inline budget: the effective budget minus a header reserve of up to 512 bytes (at most a quarter of a small budget), with `tools.read_file.max_read_file_size` as the hard upper bound on the page, so one read result stays inline. Spilling it would create a formatted copy and send the model back to that copy, where each oversized page would spill again; eviction replaces an old read result with a pointer to the file instead of archiving a numbered copy. Other tools keep the head+tail spill behavior described in [Large tool results](../reference/tools_configuration.md#large-tool-results).

An identical read of the same session, path, range and file version (size and mtime) returns a short "unchanged" stub instead of the content. A second identical repeat is refused with an explicit `BLOCKED` message telling the model to stop re-reading that range. A different `offset`/`start_line`/`limit` or a modified file proceeds normally. The cache is bounded to 32 entries per read mode (byte and line), so the default auto tool can hold up to 64; entries expire two minutes after the read itself, whatever the number of repeats, and there is no background janitor. Compaction, tool-output eviction, context trimming, `/compact` and `/clear` forget the session's entries, because the earlier result may no longer be in the model's context; the read then returns the content again. When post-turn summarization is enabled, the end-of-turn compaction also forgets them, so the two-minute TTL mainly covers turns without summarization.

## `write_file`

Creates a file with the full content in one call. Writing a new path needs no flags. When the file already exists:

- identical content is a successful no-op and the file is not rewritten;
- content that begins with the entire existing file is treated as an append: only the new suffix is written, so no data is lost and `overwrite` is not needed;
- any other replacement fails unless `overwrite=true` is passed, which replaces the entire file and discards its current contents.

`overwrite=true` is not sufficient by itself for an existing file: the session must also have a current full read of that file version. The first read must cover the whole file (a partial page does not count); a later external modification makes that read stale. When the precondition fails, `write_file` returns a `read_before_write` error naming `read_file`, leaves the file untouched, and the model must call `read_file` again before retrying. Successful `write_file` and `edit_file` calls record the new full-file version for the session, and session compaction/clear forgets the ledger together with the read dedup cache. This mirrors the read-before-write safety rule while keeping identical and append-shaped writes non-destructive.

The failure result keeps the human-readable "file already exists" line and adds a `structured:` JSON object with `error` (`file_exists`), `path`, `resolved_path`, `recommended_action`, `available_actions`, `existing_bytes`, `new_bytes`, and `overwrite_required`. The model can therefore pick the next call from the path and recommended action without probing the filesystem.

On success the tool returns a compact JSON object instead of a prose line (the result is silent, so only the model sees it):

| Field | Description |
|-------|-------------|
| `success` | `true` for a completed write |
| `action` | `created`, `overwritten`, `appended` (append-shaped content), or `unchanged` (identical content) |
| `resolved_path` | Absolute path the write targeted. Relative paths resolve from the workspace in restricted mode and from the process working directory otherwise |
| `bytes_written` | Bytes this call wrote: the full content for create/overwrite, only the new suffix for an append-shaped write, `0` for unchanged |
| `verified` | `true` when the file content was confirmed byte-for-byte: by a read-back after a write, or by the equality comparison that recognizes `unchanged` (no read-back is needed because nothing is written) |

The read-back streams the file through a fixed 32 KiB buffer, so verification does not allocate a second copy of the content; an append-shaped write seeks past the old end and compares only the suffix. For `unchanged`, the equality check that detected the no-op is the verification, so no read-back is performed. If the read-back fails or does not match, the tool returns an error JSON with `success: false`, `action`, `resolved_path`, `bytes_written`, `verified: false`, `error` (`read_back_failed` or `read_back_mismatch`), `message`, and, when the backend provides one, `detail`. The `file_exists` conflict keeps its own payload documented above. The file may still be on disk, so inspect it before retrying. The check verifies the bytes the filesystem returns; `WriteFileAtomic` already fsyncs the file and its directory, so `verified` is an integrity check rather than a durability guarantee.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `path` | string | yes | Path to write |
| `content` | string | yes | Full file content. Standard JSON escaping applies: `\n` for newline, `\\n` for a literal backslash-n |
| `overwrite` | boolean | no | Set to `true` after a current full `read_file` to replace an existing file in full, discarding its current contents. Not needed for new files, identical content, or an append-shaped write. Default: `false` |

For targeted changes, prefer `edit_file` or `append_file`: PicoClaw advertises those alternatives, and makes them the structured `recommended_action`, only when they are enabled. Writes to protected credential paths (and to `write_file`-specific denies such as `/etc/shadow` or the workspace `sessions` directory) are refused; write allow paths do not override the policy.

## `edit_file`

Edits an existing file by replacing a single, exact occurrence of `old_text` with `new_text`, or by applying a V4A patch, and returns a unified diff of the change. Provide either `old_text` + `new_text` or `patch`, never both.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `path` | string | yes | Path to the file to edit |
| `old_text` | string | when `patch` is absent | Exact text to replace; must appear exactly once |
| `new_text` | string | when `patch` is absent | Replacement text |
| `patch` | string | when `old_text`/`new_text` are absent | V4A patch body for this file (see below) |

With `old_text`/`new_text`, the call fails when `old_text` is not found, or when it appears more than once (add more context to make the match unique).

The result carries the unified diff (three context lines, `a/` and `b/` paths) to both the model and the chat UI, so a follow-up turn can inspect the exact context lines the edit matched, including EOF newline transitions, without re-reading the file. The model-facing context lines pass through the same credential scrubber as `read_file`; added and removed lines and the chat preview keep the verbatim text. The diff is only built for files under 64 KiB and 2,000 lines; larger files return the one-line summary plus a note to call `read_file`. To keep a single edit from flooding the model context, the model-facing diff is bounded to 12,288 characters with a head-and-tail window and an explicit omission notice; it stays under the historical 16 KiB inline budget, and on smaller context windows it is cut further to fit the per-result budget of the model serving the turn, so it is not replaced by a generic preview (the turn aggregate can still reduce it to one). The user-facing preview is bounded to 16 KiB. A cut diff is reported as truncated, and `read_file` returns the full contents.

When an `edit_file` replacement or patch fails, the error tells the model to call `read_file` and verify the file's current contents before retrying; successful edits record the current file version for a following `write_file` overwrite.

With `patch`, `edit_file` applies one or more hunks to the file. The patch may be wrapped in `*** Begin Patch` / `*** End Patch` and may include a `*** Update File: <path>` header; the header path must match `path`. Each hunk starts with `@@` (its text is informational) and uses lines prefixed with a space (context), `-` (removed), or `+` (added). `*** End of File` anchors the preceding hunk to the end of the file. Context matching starts after the previous hunk, falls back to the whole file when hunks are not in file order, and must be unique; trailing whitespace differences are tolerated, and matched context lines keep the bytes already in the file. A line containing only a single space is an empty context line; blank lines immediately before a closing directive are treated as formatting. A hunk with no context or removed lines must end with `*** End of File`, which appends its added lines at the end of the file; otherwise the call is rejected because the insertion point is ambiguous. Add, delete, move, and multi-file sections are rejected because `edit_file` edits exactly one existing file. Each matched line keeps its original LF or CRLF ending; inserted lines follow the replaced or adjacent line, so files with mixed line endings are preserved.

```text
*** Begin Patch
*** Update File: internal/server.go
@@ func Start(
 func Start(cfg Config) error {
-	 return oldServer(cfg)
+	 return newServer(cfg)
 }
*** End Patch
```

The file is rewritten in place for both modes.

## `append_file`

Appends content to the end of a file. The file is created if it does not exist, and missing parent directories are created.

The write is an in-place append (`O_APPEND`, then `fsync`), not an atomic rewrite: it keeps the existing file mode, follows symbolic links to their target, and leaves the file in place. `write_file` and `edit_file` replace the file atomically instead. The read policy runs before the append and the write policy after it, so the set of refused paths is the same as for `write_file`.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `path` | string | yes | Path of the file to append to |
| `content` | string | yes | Content to append |

## `delete_file`

Moves a single regular file to the workspace-local trash (`.picoclaw-trash/`) instead of deleting it permanently. Use it to clean up temporary or generated files when `exec` is disabled, while keeping a manual recovery path.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `path` | string | yes | Path of the file to delete (relative paths resolve from the workspace) |

Precautions:

- Only regular files are accepted. Directories, symbolic links, and special files (FIFOs, sockets, devices) are refused; there is no recursive or wildcard deletion.
- Each deletion stores the file under `.picoclaw-trash/` with a unique name and writes `<name>.path` next to it containing the original absolute path. Recovery is manual: move the entry back to that path. The trash is hidden from `list_dir`/`search_files` and refused by the read and write filesystem tools.
- The `exec` safety guard also blocks commands that reference the trash path (hardline pattern, AST path validation on Unix, Windows path scanning, and `cwd` validation). Like the workspace restriction, this is a static best-effort guard, not an OS sandbox; arbitrary scripts or child processes remain outside it.
- The trash lives in the workspace, so the file and the workspace must be on the same filesystem; a cross-filesystem `allow_write_paths` target fails without being deleted. The trash is not pruned automatically.
- The tool shares the write policy with `write_file`: `restrict_to_workspace`, `allow_write_paths`, protected credential and system paths, the workspace `sessions` directory, and memory files (`MEMORY.md`/`USER.md` while memory is enabled) are refused.

## `list_dir`

Lists the entries of a directory. Protected entries (for example `.ssh` and credential files) are hidden by the policy.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `path` | string | yes | Directory to list (relative paths resolve from the workspace) |

## `search_files`

Searches file contents with a regular expression, or finds file names by glob or substring. It is the intended replacement for `grep`, `rg`, `find`, and `ls` in the terminal tool.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `pattern` | string | yes | Regex for content search (an empty pattern matches every line), or a filename pattern for `target: "files"` (see below; an empty pattern lists all files) |
| `target` | string | no | `content` (default) or `files` |
| `path` | string | no | File or directory to search. Default: `.` |
| `file_glob` | string | no | Optional filename pattern applied to content searches (same syntax as `pattern` for `target: "files"`) |
| `limit` | integer | no | Maximum results to return. Default: `50`, maximum: `200` |
| `offset` | integer | no | Number of results to skip (pagination); a result is a match line, or a merged context block when `context` > 0. Default: `0` |
| `order` | string | no | `discovery` (default) or `modified` (newest modification time first; scans the full tree) |
| `output_mode` | string | no | Content searches: `content` (default), `files_only`, or `count` |
| `context` | integer | no | Lines before and after each content match (maximum: `20`). Default: `0` |

Filename patterns accept three forms:

* **Empty pattern** — matches every file, so `{"pattern": "", "target": "files"}` is an `ls -R`-style listing.
* **Plain text** — a pattern without `*`, `?`, `[`, or `{` matches as a substring of the path relative to the search root, so `docker-compose` finds both `docker-compose.yml` and `deploy/docker-compose.prod.yml`.
* **Glob** — a pattern with metacharacters is matched as a glob. A glob containing `/` is matched against the whole relative path; one without `/` is matched against the base name. `*` and `?` do not cross `/`, `**/` matches any number of directories (`src/**/*.ts` also matches `src/main.ts`), and `{a,b}` alternates (`*.{js,ts}`).

Output lines are capped at 240 bytes each. When a match lies beyond that cut, the displayed window moves to keep the matched text visible, with `…` marking both cut sides, so reported matches are never silently dropped from the output.

With `context` greater than zero, matches whose context ranges overlap or touch are merged into a single block (as ripgrep does) instead of reprinting shared lines, and blocks are split at 50 lines so each result row stays small. `offset` and `limit` count these blocks, which makes pagination duplicate-free.

Content results are self-paged: the output is capped by the same model-aware inline budget as other tool results (never above 64 KiB) and paged with `offset`, so a search result is not spilled to an artifact. Eviction replaces an old search result with a stub that names the search to re-run. File-name searches are not line-numbered and keep the generic spill behavior.

Content searches are bounded by a scan budget (5,000 files and 64 MiB of file content). Files are streamed line by line, so there is no per-file size limit: larger files are searched in full as long as they fit the global budget. A single line is retained up to 1 MiB; longer lines are truncated before matching, so a minified file cannot allocate the whole budget with one line. When a file no longer fits in the remaining byte budget it is skipped on its own and the walk continues with the files that still fit, instead of ending the search early. Binary detection looks only at the first 8 KiB: a NUL byte there marks the file as binary and it is skipped, while text in other encodings (Latin-1, mixed byte sequences) is still scanned. Matching runs on UTF-8, so a non-ASCII byte does not match a literal accented character. Matched and context lines are additionally scrubbed of credentials before they reach the model: well-known token formats (Bearer headers, JWTs, `sk-`/`rk-` keys, GitHub tokens, AWS key IDs, Slack and Google keys) and long machine-generated high-entropy strings are replaced with `[FILTERED]`, while ordinary identifiers, prose, and hex hashes stay visible. This redaction works without configuration and is independent of the configured sensitive-data filter.

Searches run inside the readable sandbox. On macOS, searches above your home directory skip TCC-protected folders; target one directly to include it.

Like `ripgrep`, directory walks honor `.gitignore` and `.ignore` files, including nested ones: patterns are gitignore-style (`!` negation, trailing `/` for directories, a leading or embedded `/` anchors to the declaring directory), `.ignore` overrides `.gitignore`, and a deeper file overrides a shallower one. `.git` is always skipped, along with these default directories at any depth: `sessions`, `.artifacts`, `browser`, `.gocache`, `tmp`, and `node_modules`. An explicitly targeted file or directory (via `path`) is searched even when its ancestors are ignored.
