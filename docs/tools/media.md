---
description: "Media tools move images, files, and generated audio between the workspace and the chat."
---
# Media tools

Media tools move images, files, and generated audio between the workspace and the chat.

| Tool | What it does | Switch (default) |
|------|--------------|------------------|
| `load_image` | Load a local image file or http(s) image URL into the model context (vision) | `tools.load_image.enabled` (`true`) |
| `load_video` | Ask a video-capable model a question about a local or http(s) video | `tools.load_video.enabled` (`false`) |
| `send_file` | Send a local file to the current chat | `tools.send_file.enabled` (`true`) |
| `send_tts` | Synthesize speech and send it as an audio file | `tools.send_tts.enabled` (`false`) |
| `image_generate` | Generate an image and send it to the chat | `tools.image_generate.enabled` (`false`) |

`load_image`, `send_file`, and `message` media share the same read policy: protected credential files are refused, and every file is limited to `agents.defaults.max_media_size` (default 20 MB, `PICOCLAW_AGENTS_DEFAULTS_MAX_MEDIA_SIZE`).

## `load_image`

Adds a local image (or an image fetched from an http(s) URL) to the conversation so vision-capable models can see it. Supported formats: JPEG, PNG, GIF, WebP, and BMP; the agent is expected to analyze the image in its next response.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `path` | string | yes | Path to the local image file (relative paths resolve from the workspace) or an `http(s)` URL |

URL loads stream straight into a `0600` file in the media dir (capped at `max_media_size`, 30 s timeout; only a 512-byte sniff buffer is held in memory) and the file is removed with the session's media scope. A response that is not an image, exceeds the cap, or returns a non-200 status leaves nothing on disk. Loopback, private, link-local, and CGNAT targets are refused (checked at dial time on every resolved address), at most 3 redirects are followed with each hop re-checked, and the type is sniffed from the bytes, not the `Content-Type` header.

Oversized images are downscaled before they reach the model: `agents.defaults.vision_max_image_dimension` (default `1568` px longest edge) and `agents.defaults.vision_jpeg_quality` (default `85`) control the resize.

## `load_video`

Answers a question about a video. Unlike `load_image`, the clip is not added to the conversation: the tool sends it, with a fixed "describe everything, then answer" prompt, to a separate video-capable model and returns only that model's text, as JSON (`{"success": true, "analysis": "..."}`; on failure `{"success": false, "error": "...", "analysis": "<advice>"}`).

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `video_url` | string | yes | `http(s)` URL of a directly downloadable video, a local path, or a `file://` URL |
| `question` | string | yes | What to find out about the video |

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `tools.load_video.enabled` | bool | `false` | Register the tool |
| `tools.load_video.model_name` | string | agent's model | `model_list` entry that receives the video (`PICOCLAW_TOOLS_LOAD_VIDEO_MODEL_NAME`) |
| `tools.load_video.timeout_seconds` | int | `180` | Timeout of one model request (`PICOCLAW_TOOLS_LOAD_VIDEO_TIMEOUT_SECONDS`) |
| `tools.load_video.temperature` | float | `0.1` | Sampling temperature |

Limits and behavior:

- **Formats:** `.mp4`, `.webm`, `.mov`, `.avi`, `.mkv`, `.mpeg`, `.mpg`, checked against the file's content, not its name (a renamed text file is refused). MIME sent: `video/mp4` for mp4/avi/mkv, `video/webm`, `video/mov`, `video/mpeg`.
- **Size:** the base64 payload may not exceed 20 MiB, i.e. a clip of at most 15 MiB; there is no resizing or re-encoding. Above 8 MiB a warning is logged. Oversized files are refused before being read.
- **URLs:** no page extraction (a YouTube watch page is not a video). The download is streamed to a private temp file (60 s per attempt, 3 attempts with 2 s/4 s backoff on network errors, 408, 429 and 5xx; at most 5 redirects), and deleted afterwards. Loopback, private, link-local and metadata targets are refused at dial time and on every redirect hop. A user-supplied local file is never modified or deleted. Local paths follow the same read policy as `load_image` (workspace restriction, protected files).
- **Memory:** the upload is streamed file → base64 → socket with an exact `Content-Length`, so memory stays at a few KiB whatever the clip size. One analysis runs at a time and the whole call is capped at 10 minutes.
- **Model:** the entry must speak OpenAI-style chat completions and accept `video_url` content parts (for example `google/gemini-2.5-pro` through OpenRouter). Anthropic, Gemini-native, Bedrock, Azure, OAuth and CLI providers are not supported by this tool, and there is no provider fallback. An empty answer is retried once, then reported as an error.

## `send_file`

Sends one or more local files (images, documents, archives, …) to the user on the current chat channel.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `path` | string | one of `path`/`paths` | Path to a single local file. Relative paths resolve from the workspace |
| `paths` | string[] | one of `path`/`paths` | Paths to multiple local files. Relative paths resolve from the workspace |
| `filename` | string | no | Optional display filename for a single-file call. Defaults to the basename of `path` |

Pass `paths` to send several files together in one call; `path` and `paths` may also be combined. All paths are validated before any file is registered, so an invalid, protected, directory, or oversized entry fails the whole call. Each file is copied into the shared media store and the files are delivered in order by the channel (channels that support it, such as Telegram, may group images into a media group). `filename` is rejected when sending more than one file; multiple files use their basenames. If the channel is not running (no gateway), the call fails. Files larger than `agents.defaults.max_media_size` are refused.

## `send_tts`

Synthesizes speech from text and sends it as an audio reply. On channels that support native voice notes (for example Telegram), TTS audio is delivered as a voice message when the provider returns OGG/OPUS, MP3, or M4A; other formats are sent as regular audio files.

| Argument | Type | Required | Description |
|----------|------|----------|-------------|
| `text` | string | yes | Text to synthesize. Write it in a concise, spoken style: no markdown, emojis, or code |
| `filename` | string | no | Optional filename for the audio file (for example `response.ogg`) |

Configuration:

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `tools.send_tts.enabled` | bool | `false` | Register the tool |
| `voice.mode` | string | `off` | Default automatic TTS mode: `off`, `on` (only after inbound audio), or `tts` (every reply) |

Even when enabled, the tool is only registered when PicoClaw detects a TTS provider: set `voice.tts_model_name` to a TTS-capable entry in `model_list` (see [Configuration](../guides/configuration.md) and [Providers](../guides/providers.md)). If the tool is enabled but no provider is found, PicoClaw logs a warning at startup and the tool stays unavailable.

## `image_generate`

Generates an image from a prompt with an image-capable OpenAI, Gemini, or OpenRouter model and sends it to the current chat. Generation downloads are limited by `agents.defaults.max_media_size`.

Configuration summary: `tools.image_generate.enabled` (default `false`) and `tools.image_generate.model_name` (alias of the `model_list` entry to use; `PICOCLAW_TOOLS_IMAGE_GENERATE_MODEL_NAME`). Full setup and supported arguments are documented in the [image generation guide](image-generation.md).

## Images in conversation history

A user image is sent inline on the turn that carries it. In later turns the image is represented by an `[image:/path]` tag in the session history, and the model can call `load_image` to load the file again. Inbound files stay in the media store until the cleanup window below expires them, so a follow-up question about a recent image can still reopen it.

## Audio in conversation

When the model handling the turn accepts audio input natively, inbound voice notes and recorded clips are sent directly to that model as inline audio content instead of being transcribed first. This applies to known audio-capable model families (for example `openai/gpt-4o-audio-preview` and `gemini/gemini-2.5-flash`) and to any model entry that declares audio in `input_modalities`:

```json
{
  "model_name": "my-audio-model",
  "model": "openai/my-audio-model",
  "input_modalities": ["text", "audio"]
}
```

`input_modalities` is authoritative when set. Without it, known families are detected by model name, but only while `voice.model_name` is unset: a configured transcription model is an explicit choice, so it keeps transcribing for models that are merely recognized by name. Declare `input_modalities` with `audio` to send clips natively anyway. A native clip is not echoed by `voice.echo_transcription`, since nothing is transcribed.

How a clip is delivered:

- Only providers that forward `input_audio` parts on Chat Completions (OpenAI with an API key, OpenRouter, LiteLLM, vLLM, and OpenCode Go chat routes) or Gemini inline data carry audio natively. OpenAI requests that carry audio use Chat Completions instead of the Responses API, which has no audio input. Every other provider, including Anthropic, Bedrock, CLI, Mistral, Azure OpenAI, OpenCode Go Responses routes, and OpenAI OAuth (Codex), always falls back to transcription.
- A clip is only inlined in a container the model's wire format accepts: wav and mp3 for OpenAI-style models, plus aac, ogg, flac and aiff for Gemini. Any other clip (for example a Telegram ogg voice note sent to an OpenAI model) is transcribed instead, clip by clip, so a message can mix both.
- When the active model is text-only, PicoClaw transcribes the clip with `voice.model_name` (or the legacy ASR fallback) and sends the transcript instead. Clips above `agents.defaults.max_media_size` are not inlined and are transcribed too; without a transcriber the model only sees the `[audio:/path]` tag.
- A turn that carries an image still goes to `agents.defaults.image_model`: a voice clip in the same message stays inline only when that model takes audio too, and is transcribed otherwise.
- If a call fails over to a fallback model that cannot take the clip, the clip is replaced by a short note for that call instead of being sent.
- Like images, audio is only inlined on the turn that carries it, and later turns keep the `[audio:/path]` tag.

## Media cleanup

Inbound and outbound media files are stored in a shared media directory (`picoclaw_media` under the system temporary directory). A background cleaner deletes stale files so long-running gateways do not accumulate data.

| Config | Type | Default | Description |
|--------|------|---------|-------------|
| `tools.media_cleanup.enabled` | bool | `true` | Enable the media cleaner |
| `tools.media_cleanup.max_age_minutes` | int | `30` | Delete media files older than this |
| `tools.media_cleanup.interval_minutes` | int | `5` | How often the cleaner runs |

Environment variables use the `PICOCLAW_MEDIA_CLEANUP_` prefix: `PICOCLAW_MEDIA_CLEANUP_ENABLED`, `PICOCLAW_MEDIA_CLEANUP_MAX_AGE`, `PICOCLAW_MEDIA_CLEANUP_INTERVAL`.

The cleaner runs inside the gateway (and is rebuilt on hot reload). The agent's read allowlist automatically includes the media directory so tools and models can resolve `media://` references; other tools cannot read outside their sandbox.
