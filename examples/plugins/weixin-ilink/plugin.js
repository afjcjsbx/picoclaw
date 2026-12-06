"use strict"

const defaultBaseURL = "https://ilinkai.weixin.qq.com/"
const protocolHeaders = {
  "iLink-App-Id": "bot",
  "iLink-App-ClientVersion": "131329",
}
const baseInfo = { channel_version: "2.1.1" }
const operations = new Set(["login.start", "login.poll", "poll", "send.text"])

const result = (kind, data) => ({ kind, data })
const failure = (code, message, details = {}) =>
  result("error", { code, message, ...details })

function isObject(value) {
  return value !== null && typeof value === "object" && !Array.isArray(value)
}

function nonblank(value) {
  return typeof value === "string" && value.trim() !== ""
}

function validIlinkHost(value) {
  return typeof value === "string" && value.length <= 253 &&
    /^(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+weixin\.qq\.com$/i.test(value)
}

function accountURL(value = defaultBaseURL) {
  if (!nonblank(value)) return undefined
  try {
    const url = new URL(value)
    if (url.protocol === "https:" && validIlinkHost(url.hostname) &&
        !url.port && !url.username && !url.password && !url.search && !url.hash) {
      return url
    }
  } catch {
    // Invalid URLs must never enter the host request plan.
  }
  return undefined
}

function qrRequest(action, parameters, host = new URL(defaultBaseURL).hostname) {
  const url = new URL(`https://${host}/ilink/bot/${action}`)
  for (const [key, value] of Object.entries(parameters)) {
    url.searchParams.set(key, value)
  }
  return result("http", { method: "GET", url: url.href, headers: protocolHeaders })
}

function accountRequest(action, baseURL, body) {
  const url = accountURL(baseURL)
  if (!url) return failure("invalid_base_url", "Invalid iLink account endpoint")
  const prefix = url.pathname.replace(/\/+$/, "")
  url.pathname = `${prefix}/ilink/bot/${action}`
  return result("http", {
    method: "POST",
    url: url.href,
    headers: { ...protocolHeaders, "Content-Type": "application/json" },
    body_text: JSON.stringify({ ...body, base_info: baseInfo }),
  })
}

function prepareLoginPoll(data) {
  if (!nonblank(data.qr_handle)) {
    return failure("missing_qr_handle", "A private QR handle is required")
  }
  if (data.poll_host !== undefined && !validIlinkHost(data.poll_host)) {
    return failure("invalid_poll_host", "The iLink QR polling host is invalid")
  }
  return qrRequest("get_qrcode_status", { qrcode: data.qr_handle }, data.poll_host)
}

function preparePoll(data) {
  if (typeof data.cursor !== "string") {
    return failure("invalid_cursor", "The poll cursor must be a string")
  }
  const body = data.cursor ? { get_updates_buf: data.cursor } : {}
  return accountRequest("getupdates", data.base_url, body)
}

function prepareSend(data) {
  if (!nonblank(data.chat_id) || !nonblank(data.text) || !nonblank(data.client_message_id)) {
    return failure("invalid_text_send", "A destination, text and host message ID are required")
  }
  if (!nonblank(data.context_token)) {
    return failure("missing_reply_context", "The destination lacks a private reply context")
  }
  return accountRequest("sendmessage", data.base_url, {
    msg: {
      to_user_id: data.chat_id,
      client_id: data.client_message_id,
      message_type: 2,
      message_state: 2,
      item_list: [{ type: 1, text_item: { text: data.text } }],
      context_token: data.context_token,
    },
  })
}

function parseWire(body) {
  // Consume complete JSON strings so field-shaped text inside a string is
  // skipped. Quote actual decimal message_id tokens before JS rounds int64 IDs.
  const stringsAndIntegers = /("(?:[^"\\]|\\[\s\S])*")(?:(\s*:\s*)(-?(?:0|[1-9]\d*))(?=\s*[,}]))?/g
  return JSON.parse(body.replace(stringsAndIntegers, (match, key, separator, integer) => {
    if (integer !== undefined && JSON.parse(key) === "message_id") {
      return `${key}${separator}"${integer}"`
    }
    return match
  }))
}

function responseBody(op, data) {
  const isSend = op === "send.text"
  const isLogin = op === "login.start" || op === "login.poll"
  const status = data.http_status
  if (!Number.isInteger(status) || status < 200 || status >= 300 || (isLogin && status !== 200)) {
    if ((op === "poll" || isSend) && (status === 401 || status === 403)) {
      return failure("reauthentication_required", "The iLink account needs authentication", { reauthenticate: true })
    }
    return isSend
      ? failure("delivery_unknown", "The send has no confirmed iLink receipt", { delivery_unknown: true })
      : failure("http_failure", "The iLink HTTP request failed", { retryable: true })
  }

  let body
  try {
    body = parseWire(data.body_text)
  } catch {
    return invalidBody(isSend)
  }
  if (!isObject(body) || [body.ret, body.errcode].some(
    (code) => code !== undefined && !Number.isInteger(code),
  )) {
    return invalidBody(isSend)
  }
  if (body.ret === -14 || body.errcode === -14) {
    return failure("reauthentication_required", "The iLink session has expired", { reauthenticate: true })
  }
  if (isSend && body.ret === -2) {
    return failure("reply_limit", "iLink rejected the reply because the allowance was exhausted")
  }
  if ((body.ret ?? 0) !== 0 || (body.errcode ?? 0) !== 0) {
    return failure("ilink_rejected", "iLink rejected the request", { retryable: true })
  }
  return { body }
}

function invalidBody(isSend) {
  return isSend
    ? failure("delivery_unknown", "The iLink send receipt is invalid", { delivery_unknown: true })
    : failure("invalid_response", "iLink returned an invalid response", { retryable: true })
}

function finishLoginStart(body) {
  if (!nonblank(body.qrcode) || !nonblank(body.qrcode_img_content)) {
    return failure("invalid_qr_code", "iLink did not return a complete QR code", { retryable: true })
  }
  return result("login", { state: "waiting", qr_handle: body.qrcode, qr_content: body.qrcode_img_content })
}

function finishLoginPoll(body) {
  switch (body.status) {
    case "wait":
      return result("login", { state: "waiting" })
    case "scaned":
      return result("login", { state: "scanned" })
    case "scaned_but_redirect":
      if (!validIlinkHost(body.redirect_host)) {
        return failure("invalid_poll_host", "iLink returned an invalid QR polling host")
      }
      return result("login", { state: "scanned", poll_host: body.redirect_host })
    case "expired":
      return result("login", { state: "expired" })
    case "confirmed": {
      if (!nonblank(body.bot_token)) {
        return failure("invalid_login_binding", "iLink confirmed login without a bot credential")
      }
      const binding = { state: "confirmed", bot_token: body.bot_token }
      if (nonblank(body.ilink_bot_id)) binding.account_id = body.ilink_bot_id
      if (nonblank(body.ilink_user_id)) binding.user_id = body.ilink_user_id
      if (body.baseurl) {
        const base = accountURL(body.baseurl)
        if (!base) return failure("invalid_base_url", "iLink returned an invalid account endpoint")
        binding.base_url = base.href
      }
      return result("login", binding)
    }
    default:
      return failure("invalid_login_state", "iLink returned an unrecognized QR status")
  }
}

function platformMessageID(value) {
  // parseWire has already kept numeric tokens as exact decimal strings.
  return nonblank(value) && value !== "0" ? value : ""
}

function finishPoll(body) {
  if ((body.msgs !== undefined && body.msgs !== null && !Array.isArray(body.msgs)) ||
      (body.get_updates_buf !== undefined && body.get_updates_buf !== null &&
        typeof body.get_updates_buf !== "string")) {
    return invalidBody(false)
  }
  const messages = []
  const replyState = []
  for (const message of body.msgs ?? []) {
    if (!isObject(message) || !nonblank(message.from_user_id) ||
        nonblank(message.group_id) || message.message_type === 2 ||
        message.delete_time_ms > 0 || !Array.isArray(message.item_list)) {
      continue
    }
    const text = message.item_list
      .filter((item) => item?.type === 1 && typeof item.text_item?.text === "string" && item.text_item.text !== "")
      .map((item) => item.text_item.text)
      .join("\n")
    if (text === "") continue

    const peer = message.from_user_id
    const id = nonblank(message.client_id) ? message.client_id : platformMessageID(message.message_id)
    messages.push({ id, chat_id: peer, sender_id: peer, text })
    if (nonblank(message.context_token)) {
      const state = { chat_id: peer, context_token: message.context_token }
      if (id) state.message_id = id
      replyState.push(state)
    }
  }
  return result("batch", {
    messages,
    next_cursor: body.get_updates_buf ?? "",
    reply_state: replyState,
  })
}

function response(op, data) {
  const parsed = responseBody(op, data)
  if (!parsed.body) return parsed
  const body = parsed.body
  switch (op) {
    case "login.start": return finishLoginStart(body)
    case "login.poll": return finishLoginPoll(body)
    case "poll": return finishPoll(body)
    case "send.text": {
      const id = platformMessageID(body.message_id)
      return result("sent", id ? { message_id: id } : {})
    }
    default: throw new Error("Unsupported channel operation")
  }
}

function channel_step() {
  let request
  try {
    request = JSON.parse(Host.inputString())
  } catch {
    throw new Error("Invalid channel input JSON")
  }
  if (!isObject(request) || request.v !== 1 || !nonblank(request.id) || !isObject(request.data)) {
    throw new Error("Invalid channel ABI v1 envelope")
  }
  const { id, op, phase, data } = request
  if (!operations.has(op)) throw new Error("Unsupported channel operation")
  let output
  if (phase === "response") {
    output = response(op, data)
  } else if (phase === "prepare") {
    switch (op) {
      case "login.start": output = qrRequest("get_bot_qrcode", { bot_type: "3" }); break
      case "login.poll": output = prepareLoginPoll(data); break
      case "poll": output = preparePoll(data); break
      case "send.text": output = prepareSend(data); break
      default: throw new Error("Unsupported channel operation")
    }
  } else {
    throw new Error("Unsupported channel phase")
  }
  Host.outputString(JSON.stringify({ v: 1, id, ...output }))
}

module.exports = { channel_step }
