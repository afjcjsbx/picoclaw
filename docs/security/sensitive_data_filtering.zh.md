---
lang: zh
description: "PicoClaw 可以从工具结果中脱敏精确配置的敏感值，但这只是纵深防御，不是 DLP 边界。"
---
# 敏感数据过滤

PicoClaw 可以在将工具结果发送给 LLM 之前，从中脱敏精确匹配的敏感值（API 密钥、令牌、密码等）。这可以降低模型看到自身凭据的概率，但这只是纵深防御措施，不是数据防泄漏（DLP）边界。

> **纵深防御，而非 DLP 保证。** 过滤器只会替换工具结果中逐字出现的、从 `.security.yml` 加载的精确值。它不会解码或规范化变换后的内容。Base64、十六进制、字符间空格、反转、压缩、分块或由模型重建的形式都会绕过脱敏。它也不覆盖磁盘产物、日志、频道消息、模型最终回答或模型已经看到的内容。不要依赖它阻止凭据外泄；请使用文件系统限制、进程隔离和凭据最小化。

---

## 概述

当 LLM 使用的工具返回其自身的凭据时（例如，一个回显正在使用的 API 密钥的工具），这些值会自动替换为 `[FILTERED]` 再发送给 LLM。

敏感值从 `.security.yml` 中收集 —— 这是所有敏感配置的集中存储，包括：

- 模型 API 密钥
- 频道令牌（Telegram、Discord、Slack、Matrix 等）
- Web 工具 API 密钥（Brave、Tavily、Perplexity 等）
- 技能令牌（GitHub、ClawHub）

---

## 配置

敏感数据过滤在 `config.json` 的 `tools` 部分配置：

| 配置 | 类型 | 默认值 | 说明 |
|------|------|--------|------|
| `filter_sensitive_data` | bool | `true` | 启用/禁用过滤。为 `false` 时，不进行任何过滤。 |
| `filter_min_length` | int | `8` | 触发过滤的最小内容长度。短内容会被跳过以提高性能。 |

```json
{
  "tools": {
    "filter_sensitive_data": true,
    "filter_min_length": 8
  }
}
```

### 环境变量

| 变量 | 说明 |
|------|------|
| `PICOCLAW_TOOLS_FILTER_SENSITIVE_DATA` | 设置为 `true` 或 `false` 以覆盖配置值 |

---

## 工作原理

1. **启动时**：使用反射从 `.security.yml` 中收集所有敏感值，并编译成 `strings.Replacer`（O(n+m) 性能，仅计算一次）。

2. **每个工具结果**：在将任何工具结果发送给 LLM 之前：
   - 如果 `filter_sensitive_data` 为 `false`，内容原样传递
   - 如果内容长度 < `filter_min_length`，内容原样传递（快速路径）
   - 否则，所有敏感值都会被替换为 `[FILTERED]`

3. **替换**：使用 `strings.Replacer` 进行高效的 O(n+m) 字符串替换，其中 n = 内容长度，m = 敏感值总长度。匹配是字面量的：过滤器不会先解码 base64/十六进制、移除空格或对内容做其他规范化。

---

## 大型工具结果产物

超过有效工具结果预算（随模型上下文窗口缩放，并由 `tools.max_inline_result_chars` 限制，默认 `65536`）的大型工具结果会保存到 agent 工作区的 `<workspace>/.artifacts/tool/` 下，同时在模型上下文中保留有界的头尾预览与指针。`web_fetch` 将 `maxChars` 默认设为同一有效预算，且按调用只能调低；较小的预览**即使页面未超过该阈值**也会写入产物（上限为 `2,000,000` 个字符），因此完整页面仍可恢复。exec 流式转存位于 exec 工具工作目录的 `.artifacts/tool/` 下，并回退到 `<tmp>/picoclaw-artifacts/tool`，同样不经过过滤。完整行为参见[大型工具结果](../reference/tools_configuration.zh.md#大型工具结果)。

转存发生在工具结果规范化阶段，**早于** `filter_sensitive_data` 的应用。过滤器稍后才运行，且只作用于注入模型上下文的内容，因此两者并不一致：

- **模型上下文**：仍然经过过滤——结果中内嵌的预览与其他工具内容一样会经过 `filter_sensitive_data`。
- **磁盘上的产物**：**未经过滤**——包含完整工具输出（原样保存，或对可识别的 JSON 信封保存规范化后的可分页文本），包括本应被替换为 `[FILTERED]` 的敏感值。
- **模型访问**：产物路径会暴露给模型（结构化 `[file:...]` 标签加内联指针）。模型可用 `read_file` 读取，或用 `send_file` 转发；`send_file` 会发送未经过滤的原始文件。

这适用于所有工具。MCP 大文本产物一直如此，现在该行为已推广到所有工具（例如，一个很大的 `exec` 结果即使启用了过滤，也可能把明文凭据写入工作区或临时回退目录）。产物目录以 `0700`、文件以 `0600` 创建，但权限并不会对内容脱敏。

如果你的威胁模型要求机密绝不未过滤地落盘，请禁用转存（`max_inline_result_chars: 0`）、避免运行会回显凭据的命令，并将 `<workspace>/.artifacts/`（以及任何 exec 转存目录）视为敏感数据。后续改进方向是在写入产物之前先应用过滤器（或等价的脱敏）。

---

## 示例

给定以下 `.security.yml`：

```yaml
model_list:
  my-model:
    api_keys:
      - sk-secret-key-12345

channels:
  telegram:
    token: "123456:ABC-DEF"
```

以及包含以下内容的工具结果：

```
The model is using API key sk-secret-key-12345 and Telegram bot 123456:ABC-DEF
```

LLM 将收到：

```
The model is using API key [FILTERED] and Telegram bot [FILTERED]
```

---

## 性能

- **快速路径**：短于 `filter_min_length`（默认 8）的内容会直接返回，不进行任何字符串扫描
- **高效替换**：使用 `strings.Replacer`，复杂度为 O(n+m)，而非正则表达式
- **延迟初始化**：替换映射通过 `sync.Once` 在首次访问时构建一次

---

## 安全注意事项

- **不是 DLP 边界**：过滤是对凭据加密、工作区限制、进程隔离和凭据最小化的补充（而非替代）。不要把它当作“凭据绝不会离开模型上下文”的保证。
- **编码和变换会绕过**：过滤器只匹配精确配置值。base64、十六进制、字符间空格、反转、压缩、分块等形式不会被解码，因此会绕过脱敏。模型也可以从多次输出中重建敏感值。
- **覆盖范围有限**：过滤只作用于注入模型上下文之前的工具结果内容。它不覆盖磁盘产物、日志、频道消息、模型最终回答或模型已经看到的内容。
- **降低凭据暴露**：如果没有过滤，返回凭据的工具更容易让 LLM 看到自己的 API 密钥，可能导致日志泄露或混淆。
- **无误报**：只有明确存储在 `.security.yml` 中的值才会被过滤；LLM 的通用知识不受影响。
- **产物绕过磁盘过滤**：大型工具结果产物在过滤之前写入且未脱敏——请将 `<workspace>/.artifacts/` 视为敏感数据（见[大型工具结果产物](#大型工具结果产物)）。

---

## 相关文档

- [凭据加密](./credential_encryption.zh.md) — 配置中 API 密钥的加密
- [工具配置](../reference/tools_configuration.zh.md)
