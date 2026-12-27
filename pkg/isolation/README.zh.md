# `pkg/isolation`

> 面向用户的文档：[子进程隔离](../../docs/security/isolation.zh.md)。本文件是包级实现参考。

`pkg/isolation` 为 `picoclaw` 启动的子进程提供进程级隔离能力。

它当前不会把 `picoclaw` 主进程自身放进沙箱中运行。

## 生效范围

当前生效范围是子进程启动链路：

- `exec` 工具
- `claude-cli`、`codex-cli` 等 CLI provider
- 进程型 hooks
- MCP `stdio` server

## 一句话理解

- `picoclaw` 主进程仍运行在宿主环境中。
- 所有子进程都应先经过 `pkg/isolation` 的统一启动入口。
- 入口会根据配置和平台，为子进程施加对应隔离。

## 架构

当前实现可以分为四层：

1. 配置层：读取 `config.Config.Isolation`，并通过 `isolation.Configure(cfg)` 注入运行时。
2. 实例目录层：解析 `config.GetHome()`，准备实例目录，并构建运行时用户环境目录。
3. 平台后端层：Linux 使用 `bwrap`；macOS 通过 `sandbox-exec` 使用 Seatbelt；Windows 使用受限 token、低完整性级别和 `Job Object`。
4. 统一启动层：`PrepareCommand(cmd)`、`Start(cmd)`、`Run(cmd)`。

所有启动子进程的接入点都应复用这组入口，而不是各自直接调用 `cmd.Start` 或 `cmd.Run`。

## 配置

隔离配置位于：

```json
{
  "isolation": {
    "enabled": false,
    "expose_paths": [],
    "block_network": false
  }
}
```

字段说明：

- `enabled`：是否启用子进程隔离。默认值：`false`。
- `expose_paths`：显式把宿主路径带入隔离环境。仅在 `enabled=true` 时生效。Linux 支持路径重映射；macOS 仅支持源路径和目标路径相同。
- `block_network`：将子进程置于独立网络命名空间，使其无法访问宿主机回环服务（loopback）、云实例元数据端点（如 `169.254.169.254`）、旁路服务等。默认值：`false`（共享宿主网络）。**仅支持 Linux**；在 macOS 和 Windows 上设置此项将在预检阶段返回错误。

示例：

```json
{
  "isolation": {
    "enabled": true,
    "expose_paths": [
      {
        "source": "/opt/toolchains/go",
        "target": "/opt/toolchains/go",
        "mode": "ro"
      },
      {
        "source": "/data/shared-assets",
        "target": "/opt/picoclaw-instance-a/workspace/assets",
        "mode": "rw"
      }
    ]
  }
}
```

### `block_network` 安全说明

默认情况下（`block_network: false`），子进程共享宿主机网络命名空间，可以访问宿主机的本地回环服务、
云实例元数据端点（如 `http://169.254.169.254/`）、旁路服务和本地数据库。
具备网络能力的运行时（`curl`、`python`、`node` 等）均可用于数据外泄；exec 工具的命令级防护不足以充当网络边界。

启用 `block_network: true` 后，若内核支持网络命名空间，bubblewrap 会添加 `--unshare-net` 标志，将子进程放入仅含回环接口（`lo`）的全新网络命名空间。
对宿主服务或公网的连接将以"连接被拒绝"/"网络不可达"失败；若内核拒绝 `--unshare-net`，PicoClaw 会记录警告并省略该标志，子进程将继续共享宿主机网络。

**启用 `block_network: true` 后会受影响的功能：**

- 沙箱内的 `curl`、`wget` 及其他 HTTP 客户端。
- `git fetch`/`git clone`/`git push` 等网络操作。
- 下载包的包管理器（`pip`、`npm`、`apt` 等）。
- 自身需要访问互联网的 MCP server。
- 所有依赖子进程出站网络调用的 agent 工具。

**替代方案：** 若 agent 需要经过过滤的互联网出站访问，但不能访问宿主本地服务，可考虑运行出站代理并通过代理路由流量，而非使用 `block_network`。

`expose_paths` 规则：

- `source`：宿主机路径。
- `target`：隔离环境内的目标路径。
- `mode`：只能是 `ro` 或 `rw`。
- `target` 为空时，默认等于 `source`。
- 同一个 `target` 最终只能保留一条规则。
- 后加载的配置会覆盖先加载的同目标规则。

平台说明：

- Linux 会真实使用 `source -> target` 挂载视图。Linux 在启动时探测 bubblewrap 命名空间支持情况。挂载命名空间和文件系统视图始终保持启用；当内核以 `Creating new namespace failed` 拒绝可选 flag（`--unshare-pid`、`--unshare-user`、`--unshare-ipc`、`--unshare-net`）时，会记录警告并省略该 flag（同时说明安全权衡）。非命名空间错误（例如 Docker 容器默认屏蔽 `/proc`）仍会失败并给出明确提示（Docker 修复：添加 `--security-opt systempaths=unconfined`；Kubernetes 修复：设置 `procMount: Unmasked`）。如需完全关闭隔离，在 `config.json` 中设置 `"isolation.enabled": false`（风险：无文件系统隔离）。
- Linux 会拒绝 `expose_paths` 中 `target` 路径经过位于可写挂载点内的符号链接的规则。
  这可防止沙箱内的 agent 在工作区植入符号链接并将挂载目标重定向到宿主机的任意路径
  （bwrap < 0.12.0 的 CVE-2026-87766）。系统级符号链接（如 Debian 的 `/bin -> usr/bin`）
  位于只读挂载点下，不受此检查影响。如遇拒绝，请删除该符号链接或选择不经过它的目标路径。
- macOS 要求 `target` 与 `source` 相同；Seatbelt 不支持路径重映射。
- Windows 当前不支持 `expose_paths`。

## 实例根与目录

实例根遵循 `config.GetHome()`：

- 如果设置了 `PICOCLAW_HOME`，使用该值。
- 否则默认使用用户目录下的 `.picoclaw`。

如果 `config.GetHome()` 在隔离开启时最终回退到当前目录 `.`，启动应直接失败。

默认实例目录包括：

- 实例根本身
- `skills`
- `logs`
- `cache`
- `state`
- `runtime-user-env`

`workspace` 优先使用 `cfg.WorkspacePath()` 的结果；未显式配置时才按默认规则派生。

Windows 还会额外准备：

- `runtime-user-env/AppData/Roaming`
- `runtime-user-env/AppData/Local`

## 用户环境重定向

隔离开启后，子进程会收到重定向到实例目录下的独立用户环境。

Linux 和 macOS 注入变量：

- `HOME`
- `TMPDIR`
- `XDG_CONFIG_HOME`
- `XDG_CACHE_HOME`
- `XDG_STATE_HOME`

Windows 注入变量：

- `USERPROFILE`
- `HOME`
- `TEMP`
- `TMP`
- `APPDATA`
- `LOCALAPPDATA`

这些路径都会指向实例根下的 `runtime-user-env`。

## 环境变量继承

隔离**开启**时，子进程只会从父进程继承一组范围较小的环境变量。父 shell 中设置的其他所有变量（包括各类 API 密钥和机密）均会被排除。

基础允许集涵盖运行时必需项：`PATH`、`HOME`、`USER`、`LANG`、`LC_ALL`、`TERM`、`SHELL`、`TMPDIR`，以及所有以 `XDG_` 开头的变量。Windows 上还会额外包含 Windows 专属变量。

各启动位置可声明子进程所需的额外变量或厂商命名空间前缀，例如：

- **claude-cli provider**：`ANTHROPIC_*`、`CLAUDE_*`、代理变量（`HTTP_PROXY`、`HTTPS_PROXY`、`NO_PROXY` 及其小写形式）、`SSL_CERT_FILE`、`NODE_EXTRA_CA_CERTS`。
- **codex-cli provider**：`OPENAI_*`、`CODEX_*`，以及相同的代理与 TLS 变量。
- **MCP stdio 服务端**：仅基础集，除非服务端配置中设置了 `inherit_env: true`（此时传入完整父环境）。
- **进程钩子**：基础集加上钩子配置中显式声明的变量（`Env` 字段）。
- **Delta Chat RPC 服务端**：基础集加上 `DC_ACCOUNTS_PATH`。
- **Weixin 语音解码器**（ffmpeg / silk）：仅基础集。

隔离**关闭**时，所有子进程均完整继承父进程环境（与现有行为一致）。

所有启动位置使用的工具函数为 `isolation.InheritedEnv(extra ...string)`，模式末尾加 `*` 表示前缀匹配。

CLI provider 没有自己的环境变量配置项：启用隔离时，上述列表之外的变量（例如使用 Bedrock 的 `claude` CLI 所需的 `AWS_*`）不会被传递。

## 平台行为

### Linux

Linux 后端当前依赖 `bwrap`（`bubblewrap`）。

能力：

- 最小文件系统视图
- `pid namespace`（必需；沙箱拥有独立 PID 表，`/proc` 只描述自身进程）
- `ipc namespace`
- 子进程用户环境重定向
- `source -> target` 只读或读写挂载
- 沙箱内始终丢弃全部 Linux 特权（`--cap-drop ALL`）
- 新会话（`--new-session`）：沙盒在独立 session 中运行，不持有控制终端，从而阻止通过 TIOCSTI 注入终端字符（CVE-2017-5226）
- 每次沙箱独立的临时 `/tmp` tmpfs，供硬编码 `/tmp` 的工具使用；不会暴露宿主 `/tmp`
- 可选网络命名空间隔离（`block_network: true`）

**不建议以 root 运行 PicoClaw。** 当有效 uid 为 0 时，bwrap 不会自动创建 user namespace，沙箱进程在 `--cap-drop` 之后仍会保留完整的宿主特权集。PicoClaw 会在内核支持 user namespace 时于 root 模式下额外传入 `--unshare-user`，在新的 user namespace 中将 CapEff 清零；若内核不支持，则会记录警告并省略该 flag，`--cap-drop ALL` 仍会清空能力集。以 root 运行的风险面仍大于使用专用非特权用户。

实例根目录内的默认挂载范围刻意收窄：

| 路径 | 权限 | 用途 |
|------|------|------|
| `<root>/workspace` | rw | 代理的工作区目录 |
| `<root>/runtime-user-env` | rw | 重定向后的 `HOME`、`TMPDIR`、XDG 目录 |
| `<root>/skills` | ro | 沙箱可执行的 skill 脚本 |

`config.json`（含 API 密钥）、`.security.yml`、`logs`、`cache`、`state` 及实例根目录下的其他文件**不会被挂载**，沙箱内的命令无法读取或修改宿主配置。

最小运行时系统路径（`/usr`、`/bin`、`/lib`、`/lib64`、`/etc/resolv.conf` 等）以只读方式挂载。

运行时还会按需补充可执行文件本身、其所在目录、生效后的工作目录，以及命令行中的绝对路径参数。工作目录仅在已被可写规则覆盖时（`workspace`、`runtime-user-env` 或显式 `rw` 的 `expose_paths`）才以读写方式挂载，否则以只读方式挂载，避免已记住的 `cwd` 扩大可写边界。若工作目录是符号链接（或路径中包含符号链接分量），会先解析为规范路径再进行挂载，以兼容 bubblewrap 0.12 及更高版本（该版本禁止将符号链接路径用作 bind-mount 目标）。

命令行绝对路径参数的自动挂载规则如下：

- 参数须是不含空白字符、控制字符或 Shell 元字符（`;`、`&`、`|`、`<`、`>`、`(`、`)`、`$`、反引号、引号、`\`、`*`、`?`、`[`、`]`、`{`、`}`）的纯绝对路径 token。传给 `sh -c` 的命令字符串因此永远不会被当作路径。
- `/proc`、`/sys`、`/dev` 下的路径永远不会从宿主自动挂载。沙箱会提供自己的 `/proc` 和 `/dev`，不会暴露宿主的伪文件系统状态。
- 已存在的路径以**只读**方式挂载。命令行传入的目录不会成为沙箱的可写漏洞；可写位置来自 `expose_paths` 或生效后的工作目录。
- 不存在的路径会将其**父目录**以**读写**方式挂载，使命令可以创建输出文件（例如 Weixin SILK 语音解码器将输出写入尚未存在的文件时）。
- 过于宽泛的路径会被**拒绝**：`/`、`/` 直接子目录（如 `/home`、`/etc`、`/tmp`、`/proc`）、当前用户的家目录及其所有祖先目录。每个被拒绝的路径只记录一条警告日志。如需访问这些路径，请在 `config.json` 的 `isolation.expose_paths` 中显式配置。
- 若挂载计划中已有覆盖该路径的规则（精确匹配或其祖先目录），则不再追加新规则，避免冲突的模式叠加。

**重新暴露实例根目录。** 如果运维人员确实需要让沙箱看到完整的实例根目录，可以在 `expose_paths` 中添加一条 target 等于实例根的规则：

```json
{
  "isolation": {
    "enabled": true,
    "expose_paths": [
      { "source": "/home/alice/.picoclaw", "target": "/home/alice/.picoclaw", "mode": "rw" }
    ]
  }
}
```

该规则会在默认规则之后合并，恢复完整根目录视图。代理系统提示中的沙箱边界通知也会同步更新（`PicoClaw instance root: … writable`）。

**`PICOCLAW_CONFIG` 环境变量。** Linux 隔离启用时，`exec` 子进程不会接收 `PICOCLAW_CONFIG`，因为 `config.json` 未被挂载，该路径在沙箱内不存在。`PICOCLAW_HOME` 仍会传入。

**需要额外 `expose_paths` 的 spawn site。** 部分频道和钩子会在实例根目录下存储数据，启用隔离时需要显式配置 `expose_paths`：

| Spawn site | 所需路径 | 建议规则 |
|-----------|----------|---------|
| Delta Chat RPC 服务 | `~/.picoclaw/deltachat/<channel>` (rw) | 在 `expose_paths` 中添加该目录 |
| 脚本在实例根下的 process hook | hook 脚本目录（ro 或 rw） | 将 hook 目录加入 `expose_paths` |
| 工作目录在实例根下的插件 MCP stdio 服务 | 插件目录（ro） | 加入 `expose_paths` |

Weixin SILK 语音解码器使用 OS 临时目录（`/tmp`），不在实例根下，无需额外规则。

缺少 `bwrap` 时不会自动回退。

安装示例：

- `apt install bubblewrap`
- `dnf install bubblewrap`
- `yum install bubblewrap`
- `pacman -S bubblewrap`
- `apk add bubblewrap`

#### 支持的 bubblewrap 版本

| 版本范围              | 支持状态                                                                                   |
|-----------------------|--------------------------------------------------------------------------------------------|
| < 0.3.3               | **启动时拒绝。** 0.1.x 和 0.2.x 缺少 PicoClaw 始终传递的 `--` 参数分隔符，运行时会出现晦涩的 `Unknown option --` 错误。 |
| >= 0.3.3，< 0.12.0    | 允许运行，但会记录一次性警告。CVE-2026-87766（沙箱搭建期间的符号链接遍历漏洞，可在沙箱外创建文件）尚未修复。发行版软件包可能携带版本字符串无法体现的反向移植补丁；建议升级 bubblewrap 或使用包含该补丁的发行版构建。 |
| >= 0.12.0             | 完全支持，推荐使用。CVE-2026-87766 已修复。                                                |

无论版本如何，**始终拒绝** setuid 模式的 bubblewrap 二进制文件。setuid 执行模型是特权提升类 CVE（如 CVE-2026-41163）的攻击面。bubblewrap 0.12+ 已不再使用 setuid；请移除 setuid 位，或安装 0.12+ 版本的软件包。

如果需要临时关闭隔离：

```json
{
  "isolation": {
    "enabled": false
  }
}
```

关闭隔离后，子进程访问或修改更多宿主文件的风险会明显上升。

### Windows

Windows 隔离当前提供的是进程级限制，例如 restricted token、low integrity、job object，以及用户环境目录重定向。

`expose_paths` 目前不支持 Windows。如果配置了该字段，启动应直接失败，而不是假装这些路径已经被暴露进隔离环境。

Windows 后端当前使用：

- 受限 primary token
- 低完整性级别
- `Job Object`
- 子进程用户环境重定向

它当前不会实现真正的 `source -> target` 文件系统重映射。

### macOS

macOS 后端通过 `/usr/bin/sandbox-exec` 使用默认拒绝的 Seatbelt 配置文件。
它允许在 PicoClaw 实例根目录和明确配置的 `rw` 路径下写入，并按需开放系统文件、命令、配置的工作目录和绝对路径参数。网络访问保持开启，与 Linux 行为一致。
Apple 已弃用 `sandbox-exec`，未来 macOS 版本可能移除它；如果该命令不存在，隔离启动会失败。

### 其他平台

当在未支持的平台上显式开启隔离时，上层运行时应将其视为不支持的配置，而不是假装隔离成功。

## 日志与排障

隔离开启后，PicoClaw 会打印生成后的隔离计划，便于排障。

Linux 日志名：

- `linux isolation mount plan`

Windows 日志名：

- `windows isolation access rules`

macOS 调试日志名：`macOS Seatbelt profile prepared`。

如果你怀疑隔离未生效，先检查这些日志里是否出现了不应暴露的宿主路径。

## 与 `restrict_to_workspace` 的关系

- `restrict_to_workspace` 限制的是 agent 默认可访问的路径。
- `pkg/isolation` 限制的是子进程运行时能看到什么文件系统，以及它的用户环境指向哪里。

两者互补，不互相替代。

## 当前限制

- Linux 基于 `bwrap` 实现，而不是纯内建 isolation runtime。
- Linux 默认启用独立的 `pid` namespace；Docker 容器需要添加 `--security-opt systempaths=unconfined`。
- Windows 还没有对所有允许/拒绝路径做完整 ACL 落地。
- macOS Seatbelt 不支持 `source -> target` 路径重映射，并依赖 Apple 已弃用的 `sandbox-exec` 命令。
- 当前隔离的是子进程，不是 `picoclaw` 主进程自身。

## 建议阅读顺序

如果你是第一次看这部分代码，建议按这个顺序阅读：

1. `pkg/config/config.go`
2. `pkg/isolation/runtime.go`
3. `pkg/isolation/platform_linux.go`
4. `pkg/isolation/platform_windows.go`
5. 调用点：
6. `pkg/tools/shell.go`
7. `pkg/providers/*.go`
8. `pkg/agent/hook_process.go`
9. `pkg/mcp/manager.go`

这样能最快建立对配置模型、运行流程和平台边界的整体理解。
