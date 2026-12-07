# Weixin iLink channel plugin / 微信 iLink 渠道插件

## English

This optional ABI v1 example implements QR sign-in and direct text messages. The native driver is the default and remains available on targets without a supported SQLite driver, including Linux MIPS and NetBSD. The Go gateway holds credentials, executes allowed HTTPS requests, and persists the poll cursor, inbox and outgoing receipts in a private SQLite store. An uncertain send is recorded for inspection to avoid duplicate replies.

From this directory, with the Extism JS compiler v1.7.0 and Binaryen version_116 on PATH, run:

```sh
node --test plugin.test.js
extism-js plugin.js -i plugin.d.ts -o channel.wasm
```

Copy only `plugin.json` and the compiled `channel.wasm` into a dedicated package directory writable only by its owner. Stop the gateway. Run `picoclaw plugin add weixin-ilink --path <package-directory> --enable` and start the gateway again. To return to the native driver, stop the gateway, run `picoclaw plugin disable weixin-ilink`, then restart. Keep the same profile when switching so the driver can recover the account checkpoint. Use only one receiver for the account.

To exercise the compiled guest with the real host and synthetic iLink responses, set `PICOCLAW_QA_WEIXIN_PACKAGE` to the absolute package directory and run this command from the repository root:

```sh
go test -count=1 -tags weixin_wasm_integration -run '^TestWeixinWasmSyntheticAcceptance$' ./pkg/channels/weixin
```

## 中文

此可选插件采用 ABI v1，支持扫码绑定和私聊文本。网关默认使用原生驱动。Linux MIPS、NetBSD 等缺少适用 SQLite 驱动的平台也可继续使用原生驱动。Go 宿主管理凭据、执行允许的 HTTPS 请求，并用私有 SQLite 保存轮询游标、收件箱和发送回执。发送结果未知时保留记录，避免重复回复。

在本目录使用 Extism JS 编译器 v1.7.0 和 Binaryen version_116，运行上面的两条命令测试并生成 Wasm。将 `plugin.json` 和 `channel.wasm` 放入仅所有者可写的独立包目录。先停网关，执行 `picoclaw plugin add weixin-ilink --path <包目录> --enable`，再启动网关。回切原生驱动时停网关、执行 `picoclaw plugin disable weixin-ilink`，然后重启。两种驱动使用同一份运行数据来恢复绑定和收发进度，同一账号只运行一个接收端。

如需验证编译后的插件，将 `PICOCLAW_QA_WEIXIN_PACKAGE` 设为包的绝对路径，并在仓库根目录执行上面的 Go 测试。测试使用真实宿主和合成 iLink 响应，无需微信账号或模型。
