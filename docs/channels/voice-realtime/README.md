---
title: "Live Voice (Realtime)"
description: "Audio-only, full-duplex realtime voice conversation with PicoClaw. Talk naturally, interrupt at any time, and let the model call PicoClaw tools."
---
> Back to [README](https://github.com/afjcjsbx/picoclaw/blob/main/README.md)

# Live Voice (Realtime)

The `voice_realtime` channel adds an audio-only, full-duplex voice mode. The gateway serves a small browser client at `/voice/` that streams 24 kHz mono PCM audio over WebSocket to a speech-to-speech Realtime API model. The model can call PicoClaw tools while you talk, and you can interrupt it mid-sentence. No video or screen capture is involved.

## Configuration

Add a realtime model to `model_list`:

```json
{
  "model_list": [
    {
      "model_name": "openai-realtime",
      "model": "openai/gpt-realtime-2.1",
      "api_keys": ["sk-your-openai-key"],
      "api_base": "https://api.openai.com/v1"
    }
  ]
}
```

Enable the channel:

```json
{
  "channel_list": {
    "voice_realtime": {
      "enabled": true,
      "type": "voice_realtime",
      "settings": {
        "token": "YOUR_VOICE_REALTIME_TOKEN",
        "model_name": "openai-realtime",
        "voice": "marin",
        "instructions": "",
        "tools_enabled": true
      }
    }
  }
}
```

Store secrets in `~/.picoclaw/.security.yml`:

```yaml
channel_list:
  voice_realtime:
    settings:
      token: "your-secret-token"
model_list:
  openai-realtime:
    api_keys:
      - "sk-your-openai-key"
```

| Field | Required | Default | Description |
|-------|----------|---------|-------------|
| `token` | Yes | — | WebSocket token (`Authorization: Bearer <token>` or `token.<value>` subprotocol) |
| `model_name` | No | auto-detect | `model_list` entry with the realtime model. When empty, the first entry with an API key whose model id contains `realtime` is used |
| `voice` | No | `marin` | Realtime output voice |
| `instructions` | No | built-in prompt | System instructions for the realtime model |
| `tools_enabled` | No | `true` | Expose PicoClaw's core tools to the realtime model through the normal hook/approval pipeline |

## Usage

1. Start the gateway (`picoclaw gateway`).
2. Open `http://localhost:18790/voice/` (microphone access requires `localhost` or HTTPS).
3. Enter the `voice_realtime` token and click **Start talking**.

The page shows live transcripts and tool activity. Use **Mute mic**, **Stop**, or the text box to send a typed turn.

## OpenRouter

OpenRouter's realtime models are in a separate **Realtime alpha** catalog and do not appear in the normal chat model picker. Use the exact model ID `openai/gpt-realtime-2.1`; the endpoint is `wss://openrouter.ai/api/alpha/realtime?model=openai/gpt-realtime-2.1`.

```json
{
  "model_name": "or-realtime",
  "model": "openrouter/openai/gpt-realtime-2.1",
  "api_keys": ["sk-or-v1-..."]
}
```

PicoClaw maps OpenRouter's `/api/v1` base to `/api/alpha/realtime` automatically. The key needs realtime alpha access in the Global data region. OpenRouter rejects caller transcription for this model, so PicoClaw leaves `audio.input.transcription` unset there. Verify access with:

```bash
curl https://openrouter.ai/api/alpha/realtime/models -H "Authorization: Bearer $OPENROUTER_API_KEY"
```

## How it works

- Browser WebSocket `/voice/ws` ↔ gateway ↔ provider WebSocket. Audio is streamed in base64 PCM16 chunks; no full recording is buffered.
- The provider uses server-side VAD with interruption enabled.
- Tool definitions are sent once per session. Tool calls run through `BeforeTool` / `ApproveTool` / `AfterTool`; approval prompts appear in the page and `approve` / `deny` text replies are routed back through the message bus.
- The browser client is a single embedded HTML file with no external assets or dependencies.

## Notes

- The channel supports OpenAI Realtime and OpenRouter realtime alpha endpoints. Video/screen input and native Gemini Live protocol are out of scope.
- `tools.exec.allow_remote` and the normal tool hooks still apply to voice-triggered tool calls.
- The provider's session time limit applies; start a new session when it expires.
