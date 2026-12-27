---
lang: zh
title: "工具配置"
description: "PicoClaw 的工具配置位于 config.json 的 tools 字段中。在将工具结果发送给 LLM 之前，PicoClaw 可以从输出中过滤敏感值（API 密钥、令牌、密码）。这可以防止 LLM 看到自己的凭据。"
---
# 🔧 工具配置

> 返回 [README](../project/README.zh.md)

PicoClaw 的工具配置位于 `config.json` 的 `tools` 字段中。

## 目录结构

```json
{
  "tools": {
    "web": {
      ...
    },
    "mcp": {
      ...
    },
    "exec": {
      ...
    },
    "cron": {
      ...
    },
    "skills": {
      ...
    }
  }
}
```

## 敏感数据过滤

在将工具结果发送给 LLM 之前，PicoClaw 可以从输出中脱敏精确匹配的敏感值（API 密钥、令牌、密码）。这只是纵深防御，不是数据防泄漏（DLP）边界。

> **纵深防御，而非 DLP 保证。** 只有精确配置的值会被替换。Base64、十六进制、字符间空格、反转、压缩、分块或由模型重建的形式都会绕过过滤器。它也不覆盖磁盘产物、日志、频道消息或模型最终回答。不要依赖它阻止凭据外泄。

详细说明请参阅[敏感数据过滤](../security/sensitive_data_filtering.zh.md)。

| 配置项 | 类型 | 默认值 | 描述 |
|--------|------|--------|------|
| `filter_sensitive_data` | bool | `true` | 启用/禁用过滤 |
| `filter_min_length` | int | `8` | 触发过滤的最小内容长度 |

## 大型工具结果

超过有效工具结果预算（按 Unicode 字符数，而非字节数；预算随模型上下文窗口缩放）的工具结果不会完整注入模型上下文。PicoClaw 会将完整文本保存为 agent 工作区中的本地产物（`<workspace>/.artifacts/tool/`），同时在上下文中保留**有界的头尾预览**：先是一条诚实、前置的截断提示（包含真实的省略字符数），随后是输出的前若干千字符与最后若干千字符，最后是指向完整产物的指针。保留有用的内联内容意味着模型通常无需重新读取产物即可作答。当 `read_file` 支持字节范围（`bytes` 与 `auto` 模式）时，转存提示还会给出被省略部分起点与其最后一页的精确字节偏移（尾部已在预览中）、安全分页大小，并建议对超大结果使用 `search_files` 或 `exec`（grep/sed），避免模型猜一个会再次转存的长度。在不接受 `offset`/`length` 的 `lines` 模式下，提示改为说明该工具自己的分页参数；没有 `read_file` 时则建议使用 `search_files` 或 `exec`。`read_file` 与 `search_files` 的内容结果以及 `session_search`/`session_history` 的结果会标记为已自行分页：每次分页都受有效内联预算限制，单结果预算和单轮预算都不会缩减它们，因为转存会让模型去读取一份带格式的副本，而每次过大的分页又会再次转存，形成循环。`search_files` 的输出上限同样跟随模型感知预算，并使用 `offset` 分页。它还会对同一文件版本的相同读取去重：第一次重复返回“未变化”存根，第二次直接拦截；不同范围或文件已修改时正常返回。产物路径同时以结构化 `[file:...]` 标签暴露，模型可用 `read_file`（配合 `offset`/`length`）读取，或用 `send_file` 转发。预览不会移除工具自身的截断提示（例如 `read_file` 的“使用 offset=… 再次调用”提示会保留在头部）。可识别的 JSON 信封——`web_fetch` 的 `{url, status, extractor, truncated, length, text}` 结果，以及 MCP 工具形如 `{"result": <text>, ...}` 的文本载荷——会以其正文（即信封包裹的文本）保存：包裹内容保留真实换行，后接携带该对象中其余字段的 `<web-fetch-metadata>` 或 `<mcp-result-metadata>` 块。MCP 文本载荷仅对名称以 `mcp_` 开头的工具识别；`CallToolResult` 协议层的 `structuredContent` 与 `_meta` 字段独立于文本内容，不包含在此重写中。这样产物仍可被 `read_file`/`search_files` 分页，而不会变成一整行转义换行；无法识别的 JSON 载荷（例如 `exec`）则原样保存。`read_file` 与 `search_files` 的结果不会被归档：它们会被替换为指向原文件或原搜索的存根，因此淘汰过程不会写入带行号的副本。`session_search` 与 `session_history` 的结果同样不会被归档，淘汰过程不会把私有对话记录再复制一份到磁盘。此行为与 MCP 工具已有的大文本处理一致，并适用于除已自行分页的 `read_file` 分页、`search_files` 内容结果以及 `session_search`/`session_history` 结果之外的所有工具，包括由 `AfterTool` 钩子产生或替换的结果；产物会自动清理（早于 `tools.artifact_max_age_hours`，默认 24 小时；或超出每个目录最新的 `tools.artifact_max_files` 个文件，默认 128 个）。清理是尽力而为的，并按目录节流：每个目录最多每分钟重新扫描一次，连续跳过扫描的写入达到 8 次后会强制重新扫描，因此一次密集转存的回合不会在每次写入时都扫描整个目录。

| 配置项 | 类型 | 默认值 | 描述 |
|--------|------|--------|------|
| `artifact_max_files` | int | `128` | 按时间清理后，每个产物目录（`.artifacts/tool`、`.artifacts/mcp` 以及 exec 转存目录）保留的最大文件数。设为 `0` 或负值可禁用数量上限。 |
| `artifact_max_age_hours` | int | `24` | 产物文件在被清理前的最大保留时长（小时）。设为 `0` 或负值可禁用按时间清理。 |

工具层（工具结果规范化与 MCP 文本产物）和上下文清理层写入的产物基于内容寻址（`<tool>_<16 位十六进制 sha256>.txt`、`tool_result_<16 位十六进制 sha256>.txt`、`tool_args_<16 位十六进制 sha256>.json`）：相同字节再次写入会复用同一个文件并刷新其保留时间，相同内容会得到相同路径，循环检测因此能够识别。流式 exec 转存是例外：`exec_*.log` 在命令运行期间通过 `os.CreateTemp` 创建，相同输出仍会得到新路径；其 `<tmp>/picoclaw-artifacts/tool` 回退目录不含 `.artifacts` 段，因此读取这些文件也不会被识别为产物分页。

预算按每个回合实际服务的模型解析，而不是只为 agent 的主模型计算一次。模型路由选择轻量模型，或 fallback 链切换到其他候选时，工具结果预算以及回合中 compaction/trim 的窗口都会跟随该模型。有两条路径有意保留 agent 配置的窗口：预检的 proactive budget check 在路由选择模型之前运行；回合结束后的 compaction 使用 agent 的窗口，因为会话的生命周期长于该回合。通过配置重载更改默认模型会重建 agent 并重新计算起始值。

有效单结果预算为 `clamp(上下文窗口的 15% 换算成 rune, 4 KiB, 64 KiB)`。PicoClaw 的 token 估算器按 2.5 rune/token 计算，因此 15% 的窗口等于 `context_window * 0.375` rune：32k token 对应 12k rune，128k 对应 48k，200k 达到 64 KiB 上限。模型未声明 `context_window` 时使用历史上的 16 KiB 预算，而不信任 `max_tokens * 4` 的兜底值。另有单轮聚合目标：`clamp(上下文窗口的 30% 换算成 rune, 16 KiB, 128 KiB)`（下限不会超过窗口的一半，因此极小的窗口可能低于 4 KiB 和 16 KiB），且仅在声明了 `context_window` 时生效，因为由 `max_tokens` 推测出的窗口不应开始缩减单结果预算本会保留的内容；它只统计本轮仍保留在上下文中的工具结果，因此压缩或清理释放上下文时也会释放预算；一批工具结果超过该目标时，先缩减最大的结果，但小于 6 KiB 的结果、已转存为预览的结果以及已自行分页的 `read_file`/`search_files`/`session_search`/`session_history` 结果不会被缩减，因此聚合目标是软目标而不是硬上限。聚合目标永远不会缩减已自行分页的 `read_file` 或 `search_files` 结果；它们自己的分页上限使内容保持内联，因此读取文件或执行搜索不会产生产物。

截断与转存是两个不同的环节。部分工具会在进入上述转存层之前先限制自身的原始输出：`exec` 对超过 `tools.exec.max_output_chars`（默认 `50000`）的前台输出保留前 40% 与后 60%，并以 `[OUTPUT TRUNCATED - N chars omitted out of T total]` 提示分隔；行模式的 `read_file` 会把 `max_lines` 请求钳制到 `tools.read_file.max_lines`，并将超过 `tools.read_file.max_line_length` 的行截断为 ` ... [truncated]` 标记；MCP 文本结果在超过 `tools.mcp.max_inline_text_chars` 时对脱敏文本保留前 40% 与后 60%，并以 `[MCP RESULT TRUNCATED - N chars omitted out of T total]` 提示分隔，完整原文仍写入自身的 `.artifacts/mcp` 产物。

当工具自行截断输出时（`exec`、`web_fetch`，以及自身产物写入失败的 MCP 文本结果），转存保存的是**截断前的原文**而非截断视图，内联预览显示完整输出的真实开头与结尾——被省略的中间部分仍可从产物中读取。未超过有效预算的结果通常不会被转存。`web_fetch` 将 `maxChars` 默认设为同一有效预算，且按调用只能调低；当较小的值截断预览时，完整页面**即使未超过内联预算也会被转存**，服务端上限为 `2,000,000` 个字符，并在结果前置一条指向产物的警告。若页面超过该上限，产物保留头尾窗口并附带 `[ARTIFACT TRUNCATED - N chars omitted out of T total]` 提示，警告会指向结构化端点或更窄的来源。

> **安全提示 —— 产物未经过滤。** 产物文件在工具结果规范化阶段写入，该阶段**早于** `filter_sensitive_data` 的应用。过滤器只对随后注入模型上下文的内容进行脱敏，因此磁盘上的产物保留了**未过滤**的原始输出（MCP 大文本产物一直如此，现在适用于所有工具）。例如，一个很大的 `exec` 结果即使启用了过滤，也可能把明文凭据写入工作区或其 `<tmp>/picoclaw-artifacts/tool` 回退目录。目录（`0700`）与文件（`0600`）权限受限，但内容未脱敏，且产物路径会暴露给模型——模型可以读取它，或用 `send_file` 转发原始文件。请将工作区产物视为敏感数据。详见[敏感数据过滤](../security/sensitive_data_filtering.zh.md#大型工具结果产物)。

## Web 工具

Web 工具用于网页搜索和抓取。

### Web Fetcher
用于抓取和处理网页内容的通用设置。

| 配置项              | 类型   | 默认值        | 描述                                                                                   |
|---------------------|--------|---------------|----------------------------------------------------------------------------------------|
| `enabled`           | bool   | true          | 启用网页抓取功能。                                                                     |
| `fetch_limit_bytes` | int    | 10485760      | 抓取网页负载的最大大小，单位为字节（默认 10MB）。                                      |
| `format`            | string | "plaintext"   | 抓取内容的输出格式。选项：`plaintext` 或 `markdown`（推荐）。                          |

### 百度搜索

使用[千帆 AI 搜索 API](https://cloud.baidu.com/doc/qianfan-api/s/Wmbq4z7e5)，国内访问稳定，中文搜索效果好。

| 配置项        | 类型   | 默认值                                                          | 描述                  |
|---------------|--------|----------------------------------------------------------------|-----------------------|
| `enabled`     | bool   | false                                                          | 启用百度搜索          |
| `api_key`     | string | -                                                              | 千帆 API 密钥         |
| `base_url`    | string | `https://qianfan.baidubce.com/v2/ai_search/web_search`        | 百度搜索 API URL      |
| `max_results` | int    | 10                                                             | 最大结果数            |

```json
{
  "tools": {
    "web": {
      "baidu_search": {
        "enabled": true,
        "api_key": "YOUR_BAIDU_QIANFAN_API_KEY",
        "max_results": 10
      }
    }
  }
}
```

### Tavily

| 配置项        | 类型   | 默认值 | 描述                              |
|---------------|--------|--------|-----------------------------------|
| `enabled`     | bool   | false  | 启用 Tavily 搜索                  |
| `api_key`     | string | -      | Tavily API 密钥                   |
| `base_url`    | string | -      | 自定义 Tavily API 基础 URL        |
| `max_results` | int    | 0      | 最大结果数（0 = 默认）            |

### GLM Search

| 配置项          | 类型   | 默认值                                               | 描述                  |
|-----------------|--------|------------------------------------------------------|-----------------------|
| `enabled`       | bool   | false                                                | 启用 GLM 搜索        |
| `api_key`       | string | -                                                    | GLM API 密钥          |
| `base_url`      | string | `https://open.bigmodel.cn/api/paas/v4/web_search`   | GLM Search API URL    |
| `search_engine` | string | `search_std`                                         | 搜索引擎类型          |
| `max_results`   | int    | 5                                                    | 最大结果数            |

### Keenable

| 配置项        | 类型     | 默认值                    | 描述                                     |
|---------------|----------|---------------------------|------------------------------------------|
| `enabled`     | bool     | true                      | 启用 Keenable 搜索（无需 API Key）       |
| `api_keys`    | string[] | -                         | 可选 API 密钥，用于提高速率限制          |
| `base_url`    | string   | `https://api.keenable.ai` | Keenable API 基础 URL                    |
| `max_results` | int      | 5                         | 最大结果数                               |

### Perplexity

> ⚠️ 国内访问困难，建议搭配代理使用。

| 配置项        | 类型     | 默认值 | 描述                                           |
|---------------|----------|--------|------------------------------------------------|
| `enabled`     | bool     | false  | 启用 Perplexity 搜索                           |
| `api_key`     | string   | -      | Perplexity API 密钥                            |
| `api_keys`    | string[] | -      | 多个 API 密钥轮换（优先于 `api_key`）          |
| `max_results` | int      | 5      | 最大结果数                                     |

### Brave

> ⚠️ 国内访问困难，建议搭配代理使用。

| 配置项        | 类型     | 默认值 | 描述                                           |
|---------------|----------|--------|------------------------------------------------|
| `enabled`     | bool     | false  | 启用 Brave 搜索                                |
| `api_key`     | string   | -      | Brave Search API 密钥                          |
| `api_keys`    | string[] | -      | 多个 API 密钥轮换（优先于 `api_key`）          |
| `max_results` | int      | 5      | 最大结果数                                     |

### SearXNG

| 配置项        | 类型   | 默认值                   | 描述                  |
|---------------|--------|--------------------------|-----------------------|
| `enabled`     | bool   | false                    | 启用 SearXNG 搜索     |
| `base_url`    | string | `http://localhost:8888`  | SearXNG 实例 URL      |
| `max_results` | int    | 5                        | 最大结果数            |

### 其他 Web 设置

| 配置项                   | 类型     | 默认值 | 描述                                           |
|--------------------------|----------|--------|-------------------------------------------------|
| `prefer_native`          | bool     | true   | 优先使用 provider 原生搜索而非配置的搜索引擎    |
| `private_host_whitelist` | string[] | `[]`   | 允许 Web 抓取的私有/内部主机白名单              |

## Exec 工具

Exec 工具用于执行 shell 命令。

| 配置项                 | 类型  | 默认值 | 描述                           |
|------------------------|-------|--------|--------------------------------|
| `enabled`              | bool  | true   | 启用 exec 工具                 |
| `enable_deny_patterns` | bool  | true   | **已弃用。** 同时控制默认 shell 结构拦截和 AST 风险分类器；未设置下列专用开关时仍生效 |
| `default_deny_enabled` | bool  | true   | 启用内置 shell 结构拦截（命令替换、管道到 shell、shell heredoc）；设置后覆盖 `enable_deny_patterns` |
| `risk_classifier_enabled` | bool  | true   | 启用 AST 风险分类器；设置后覆盖 `enable_deny_patterns` |
| `unknown_command_policy` | string | "ask" | 分类器无法解析命令时的处理方式：`ask`（默认）、`allow`、`block`；`command_rules` 的 allow 规则会绕过此审批 |
| `approval_timeout_seconds` | int | 300 | 未知命令批准请求等待用户回复的秒数，超时后命令被拒绝 |
| `custom_deny_patterns` | array | []     | **已弃用。** 请改用 `command_rules` 的 `action: "deny"`；始终生效 |
| `custom_allow_patterns` | array | []     | **已弃用。** 请改用 `command_rules` 的 `action: "allow"`；整条命令匹配，仅豁免默认拒绝规则 |
| `command_rules` | array | []     | 统一的允许/拒绝列表（仅 JSON）。每项包含 `pattern`（正则，自动锚定）和 `action`（`allow` 或 `deny`）；`deny` 优先于 `allow` |
| `risk_overrides` | array | []     | 通过配置扩展命令风险表（仅 JSON）。每项包含 `pattern`（正则，自动锚定）和 `level`（风险级别，或 `allow`/`block`） |

### 禁用 Exec 工具

要完全禁用 `exec` 工具，请将 `enabled` 设置为 `false`：

**通过配置文件：**
```json
{
  "tools": {
    "exec": {
      "enabled": false
    }
  }
}
```

**通过环境变量：**
```bash
PICOCLAW_TOOLS_EXEC_ENABLED=false
```

> **注意：** 禁用后，代理将无法执行 shell 命令。这也会影响 Cron 工具运行计划 shell 命令的能力。

### 功能说明

- **`enable_deny_patterns`**：设为 `false` 可禁用可选的 shell 结构拦截和 AST 风险分类器；硬性底线规则和 `custom_deny_patterns` 仍然生效
- **`unknown_command_policy`**：`ask`（默认）会向发起命令的用户发送带令牌的批准请求；超时、渠道不可用或自动化发送者（cron、heartbeat）都会拒绝。`allow` 恢复无审批运行，`block` 直接拒绝未知命令
- **`custom_deny_patterns`**：添加自定义拒绝正则模式；即使关闭内置拦截也始终生效，且不会被自定义允许规则豁免
- **`custom_allow_patterns`**：整条命令匹配，仅豁免默认 shell 结构拦截规则；不会豁免风险分类器
- **`command_rules`**：统一的允许/拒绝列表。`allow` 豁免默认拦截、风险分类器与未知命令审批；`deny` 始终拒绝且优先于 `allow`
- **`risk_overrides`**：为命令或命令模式固定风险策略。`allow` 视为已知低风险；`block` 一律拒绝；风险级别则替换内置评级

### 始终生效的硬性底线规则

以下灾难性命令属于不可关闭的底线规则：即使 `enable_deny_patterns` 设为 `false`，它们仍会被拦截，且自定义允许规则无法豁免：

- Fork 炸弹：`:(){ :|:& };:`
- 磁盘格式化/分区：`mkfs`、`mkfs.*`、`diskpart`、`format C:`
- 原始磁盘访问：`dd if=`、写入 `/dev/sd*` 等块设备
- 递归删除根目录：`rm -rf /`、`rm -rf /*`
- 电源状态变更：`shutdown`、`reboot`、`poweroff`
- 自我保护：终止 PicoClaw 进程或服务、删除状态目录（`~/.picoclaw`、`$HOME/.picoclaw`、`$PICOCLAW_HOME` 或 `PICOCLAW_HOME`），或删除正在运行的可执行文件
- 硬性底线和自定义拒绝规则匹配前会解析 `$IFS`、ANSI-C `$'...'` 字符串、反斜杠换行续行和 AST 引号拼接

### 默认拦截的 Shell 结构

在 Unix 上，AST 风险分类器是命令危险性的唯一来源。正则默认拒绝集只覆盖分类器无法检查的结构；这些模式默认启用，可通过 `enable_deny_patterns: false` 关闭：

- 命令替换：`$()`、反引号
- 管道到 shell：`| sh`、`| bash`（以及其他 POSIX shell）
- Shell heredoc：`sh <<EOF`、`bash <<'EOF'`

`sudo`、`chmod`、`chown`、`kill`、`git push`、`docker run`、`eval`、`source` 等命令由风险表分类；使用 `risk_threshold` 调整。

Windows 没有 AST 分类器，因此其正则底线保留等价的通用命令模式以及 PowerShell 专用检查：递归 `Remove-Item`（含 `rm`/`ri`/`del` 别名）、`Clear-Disk`、`Format-Volume`、`vssadmin delete shadows`、`bcdedit /set`、`reg delete`、`icacls /grant Everyone`、`iwr ... | iex` 等下载后执行管道、`taskkill /F`、`Stop-Process -Force`。

### 已知架构限制

exec 守卫仅验证发送给 PicoClaw 的顶层命令。它**不会**递归检查该命令启动后由构建工具或脚本生成的子进程。

以下工作流在初始命令被允许后可以绕过直接命令守卫：

- `make run`
- `go run ./cmd/...`
- `cargo run`
- `npm run build`

这意味着守卫对于拦截明显危险的直接命令很有用，但它**不是**未审查构建管道的完整沙箱。如果你的威胁模型包括工作区中的不受信任代码，请使用更强的隔离措施，如容器、虚拟机或围绕构建和运行命令的审批流程。

### 配置示例

```json
{
  "tools": {
    "exec": {
      "enable_deny_patterns": true,
      "custom_deny_patterns": [
        "\\brm\\s+-r\\b",
        "\\bkillall\\s+python"
      ]
    }
  }
}
```

## Cron 工具

Cron 工具用于调度周期性任务。

| 配置项                 | 类型 | 默认值 | 描述                                |
|------------------------|------|--------|-------------------------------------|
| `exec_timeout_minutes` | int  | 5      | 执行超时时间（分钟），0 表示无限制  |
| `allow_command`        | bool | false  | 允许 cron 任务执行 shell 命令       |
| `max_concurrent`       | int  | 5      | 同时执行的任务数上限；0 表示无限制。超出上限的到期任务会被跳过并记录为 `skipped` |

<a id="mcp-tool"></a>
## MCP 工具

MCP 工具支持与外部 Model Context Protocol 服务器集成。

### 工具发现（延迟加载）

当连接多个 MCP 服务器时，同时暴露数百个工具可能会耗尽 LLM 的上下文窗口并增加 API 成本。**Discovery** 功能通过默认*隐藏* MCP 工具来解决此问题。

LLM 不会加载所有工具，而是获得稳定的 `tool_search`/`tool_describe`/`tool_call` 桥接工具。当 LLM 需要特定功能时，它会搜索隐藏的工具库；搜索结果包含匹配工具的名称、描述和 JSON 参数模式。如果模式已不在上下文中（例如历史被压缩后），模型可用 `tool_describe` 按精确名称重新加载。随后模型通过 `tool_call` 使用精确名称和参数调用匹配工具。延迟工具的模式不会进入提供方工具列表，因此发现过程不会改变 `tools=`，也不会使提示缓存失效。

### 全局配置

| 配置项      | 类型   | 默认值 | 描述                                 |
|-------------|--------|--------|--------------------------------------|
| `enabled`   | bool   | false  | 全局启用 MCP 集成                    |
| `discovery` | object | `{}`   | 工具发现配置（见下文）               |
| `max_inline_text_chars` | int | 16384 | MCP 文本的内联头尾预算：超过后保留脱敏文本的前 40% 与后 60%（附省略提示），完整原文保存为工作区产物 |
| `servers`   | object | `{}`   | 服务器名称到服务器配置的映射         |

超过 `max_inline_text_chars` 的 MCP 文本结果不会被丢弃：模型上下文保留脱敏文本的前 40% 与后 60%（以 `[MCP RESULT TRUNCATED - N chars omitted out of T total]` 提示分隔），完整原始载荷保存到 `<workspace>/.artifacts/mcp/` 并通过 `[file:...]` 产物路径暴露。若该产物写入失败，内联仍保留有界的头尾视图，完整载荷则交给上层转存（`<workspace>/.artifacts/tool/`）保存。

### Discovery 配置（`discovery`）

| 配置项               | 类型 | 默认值 | 描述                                                                                                          |
|----------------------|------|--------|---------------------------------------------------------------------------------------------------------------|
| `enabled`            | bool | false  | 如果为 true，MCP 工具将被隐藏并按需通过搜索加载。如果为 false，所有工具都会被加载                             |
| `ttl`                | int  | 5      | 已弃用并忽略。延迟工具在整个会话中都可经 `tool_call` 调用                                                     |
| `max_search_results` | int  | 5      | 每次搜索查询返回的最大工具数                                                                                  |

### 单服务器配置

| 配置项     | 类型   | 必需     | 描述                               |
|------------|--------|----------|------------------------------------|
| `enabled`  | bool   | 是       | 启用此 MCP 服务器                  |
| `type`     | string | 否       | 传输类型：`stdio`、`sse`、`http`   |
| `command`  | string | stdio    | stdio 传输的可执行命令             |
| `args`     | array  | 否       | stdio 传输的命令参数               |
| `env`      | object | 否       | stdio 进程的环境变量               |
| `env_file` | string | 否       | stdio 进程的环境文件路径           |
| `lazy` | bool | 否 | 仅 stdio：首次调用工具时才启动进程，工具列表来自磁盘缓存。默认 `false`。 |
| `idle_timeout_seconds` | int | 否 | 配合 `lazy`：空闲这么多秒后停止进程，下次调用时重新启动。`0`（默认）表示不停止。进程内存中的状态会丢失。 |
| `url`      | string | sse/http | `sse`/`http` 传输的端点 URL        |
| `headers`  | object | 否       | `sse`/`http` 传输的 HTTP 头        |
| `allow_tools` | array | 否 | 非空时，仅注册此服务器列出的原始工具名（不区分大小写）；其余工具一律忽略。为空表示允许全部。 |
| `exclude_tools` | array | 否 | 不注册此服务器列出的原始工具名（不区分大小写）。在 `allow_tools` 之后应用，因此同名时排除优先生效。 |

### 传输行为

- 如果省略 `type`，传输方式将自动检测：
    - 设置了 `url` → `sse`
    - 设置了 `command` → `stdio`
- `http` 和 `sse` 都使用 `url` + 可选的 `headers`。
- `env` 和 `env_file` 仅应用于 `stdio` 服务器。

### 配置示例

#### 1) Stdio MCP 服务器

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "filesystem": {
          "enabled": true,
          "command": "npx",
          "args": [
            "-y",
            "@modelcontextprotocol/server-filesystem",
            "/tmp"
          ]
        }
      }
    }
  }
}
```

#### 2) 远程 SSE/HTTP MCP 服务器

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "servers": {
        "remote-mcp": {
          "enabled": true,
          "type": "sse",
          "url": "https://example.com/mcp",
          "headers": {
            "Authorization": "Bearer YOUR_TOKEN"
          }
        }
      }
    }
  }
}
```

#### 3) 启用工具发现的大规模 MCP 设置

*在此示例中，LLM 会看到稳定的 `tool_search`、`tool_describe` 和 `tool_call` 桥接工具。它会在用户请求时动态发现 GitHub 或 Postgres 工具及其参数模式，需要时用 `tool_describe` 重新加载模式，然后通过 `tool_call` 调用它们。*

```json
{
  "tools": {
    "mcp": {
      "enabled": true,
      "discovery": {
        "enabled": true,
        "ttl": 5,
        "max_search_results": 5
      },
      "servers": {
        "github": {
          "enabled": true,
          "command": "npx",
          "args": [
            "-y",
            "@modelcontextprotocol/server-github"
          ],
          "env": {
            "GITHUB_PERSONAL_ACCESS_TOKEN": "YOUR_GITHUB_TOKEN"
          }
        },
        "postgres": {
          "enabled": true,
          "command": "npx",
          "args": [
            "-y",
            "@modelcontextprotocol/server-postgres",
            "postgresql://user:password@localhost/dbname"
          ]
        },
        "slack": {
          "enabled": true,
          "command": "npx",
          "args": [
            "-y",
            "@modelcontextprotocol/server-slack"
          ],
          "env": {
            "SLACK_BOT_TOKEN": "YOUR_SLACK_BOT_TOKEN",
            "SLACK_TEAM_ID": "YOUR_SLACK_TEAM_ID"
          }
        }
      }
    }
  }
}
```

<a id="skills-tool"></a>
## Skills 工具

Skills 工具配置通过 ClawHub 等注册表进行技能发现和安装。

### 注册表

| 配置项                             | 类型   | 默认值               | 描述                                 |
|------------------------------------|--------|----------------------|--------------------------------------|
| `registries.clawhub.enabled`       | bool   | true                 | 启用 ClawHub 注册表                  |
| `registries.clawhub.base_url`      | string | `https://clawhub.ai` | ClawHub 基础 URL                     |
| `registries.clawhub.auth_token`    | string | `""`                 | 可选的 Bearer 令牌，用于更高速率限制 |
| `registries.clawhub.search_path`   | string | `""`                 | 搜索 API 路径                        |
| `registries.clawhub.skills_path`   | string | `""`                 | Skills API 路径                      |
| `registries.clawhub.download_path` | string | `""`                 | 下载 API 路径                        |
| `registries.clawhub.timeout`       | int    | 0                    | 请求超时时间（秒），0 = 默认         |
| `registries.clawhub.max_zip_size`  | int    | 0                    | 技能 zip 最大大小（字节），0 = 默认  |
| `registries.clawhub.max_response_size` | int | 0                   | API 响应最大大小（字节），0 = 默认   |

### GitHub 集成

| 配置项           | 类型   | 默认值 | 描述                          |
|------------------|--------|--------|-------------------------------|
| `github.proxy`   | string | `""`   | GitHub API 请求的 HTTP 代理   |
| `github.token`   | string | `""`   | GitHub 个人访问令牌           |

### 搜索设置

| 配置项                     | 类型 | 默认值 | 描述                     |
|----------------------------|------|--------|--------------------------|
| `max_concurrent_searches`  | int  | 2      | 最大并发技能搜索请求数   |

### 配置示例

```json
{
  "tools": {
    "skills": {
      "registries": {
        "clawhub": {
          "enabled": true,
          "base_url": "https://clawhub.ai",
          "auth_token": ""
        }
      },
      "github": {
        "proxy": "",
        "token": ""
      },
      "max_concurrent_searches": 2
    }
  }
}
```

## 环境变量

所有配置选项都可以通过格式为 `PICOCLAW_TOOLS_<SECTION>_<KEY>` 的环境变量覆盖：

例如：

- `PICOCLAW_TOOLS_WEB_BRAVE_ENABLED=true`
- `PICOCLAW_TOOLS_EXEC_ENABLED=false`
- `PICOCLAW_TOOLS_EXEC_ENABLE_DENY_PATTERNS=false`
- `PICOCLAW_TOOLS_CRON_EXEC_TIMEOUT_MINUTES=10`
- `PICOCLAW_TOOLS_MCP_ENABLED=true`
- `PICOCLAW_TOOLS_ARTIFACT_MAX_FILES=128`
- `PICOCLAW_TOOLS_ARTIFACT_MAX_AGE_HOURS=24`

注意：嵌套的映射式配置（例如 `tools.mcp.servers.<name>.*`）在 `config.json` 中配置，而非通过环境变量。

## Skills Tool

Skills 工具用于通过仓库源发现和安装 Skill，支持 ClawHub 与 GitHub。

### Registries

| 配置项 | 类型 | 默认值 | 说明 |
|--------|------|--------|------|
| `registries.clawhub.enabled` | bool | true | 是否启用 ClawHub |
| `registries.clawhub.base_url` | string | `https://clawhub.ai` | ClawHub 基础地址 |
| `registries.clawhub.auth_token` | string | `""` | ClawHub 认证令牌 |
| `registries.github.enabled` | bool | true | 是否启用 GitHub |
| `registries.github.base_url` | string | `https://github.com` | GitHub 或 GitHub Enterprise 基础地址 |
| `registries.github.auth_token` | string | `""` | GitHub 访问令牌 |
| `registries.github.proxy` | string | `""` | GitHub 请求代理 |

### 旧版 GitHub 配置

`github.*` 已废弃，建议迁移到 `registries.github.*`。当前仍保留兼容，后续可移除。

| 配置项 | 类型 | 默认值 | 说明 |
|--------|------|--------|------|
| `github.base_url` | string | `https://github.com` | 已废弃 |
| `github.proxy` | string | `""` | 已废弃 |
| `github.token` | string | `""` | 已废弃 |
