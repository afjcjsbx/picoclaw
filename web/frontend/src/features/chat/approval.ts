const EXEC_APPROVAL_ACTION = /^\/?(?:approve|deny)$/i
const EXEC_APPROVAL_TOKEN = /^[0-9a-f]{32}$/i

// isExecApprovalReply mirrors the agent loop's approval-reply parser. It lets
// the composer send these messages immediately instead of queueing them behind
// the running turn that is waiting for the approval. MCP elicitation replies
// may carry field=value or JSON payload lines around the token line.
export function isExecApprovalReply(content: string): boolean {
  const trimmed = content.trim()
  if (!trimmed) {
    return false
  }
  const lines = trimmed.split(/\r?\n/)
  for (const line of lines) {
    const parts = line.split(/\s+/).filter(Boolean)
    for (let index = 0; index + 1 < parts.length; index += 1) {
      if (
        EXEC_APPROVAL_ACTION.test(parts[index]) &&
        EXEC_APPROVAL_TOKEN.test(parts[index + 1])
      ) {
        return true
      }
    }
  }

  const parts = trimmed.split(/\s+/).filter(Boolean)
  return parts.length === 1 && EXEC_APPROVAL_ACTION.test(parts[0])
}
