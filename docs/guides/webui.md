---
description: "The desktop and browser workbench for the PicoClaw core."
---
# Desktop and browser workbench

The separate WebGUI project provides the desktop window, browser dashboard, sign-in, chat, and installer. Its backend starts the `picoclaw gateway` process and connects over a Windows named pipe or a Unix domain socket. [Reference client and integration tracker](https://github.com/afjcjsbx/picoclaw/issues/942)

Clients that integrate directly with the engine can use its [IPC API and Pico protocol](../reference/gateway-api.md).
