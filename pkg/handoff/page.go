package handoff

const handoffPageTemplate = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, maximum-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; connect-src 'self' ws: wss:; img-src 'self' blob: data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'; form-action 'none'">
<title>Browser handoff</title>
<style>
:root{color-scheme:light dark}
*{box-sizing:border-box}
body{margin:0;font:14px/1.4 system-ui,-apple-system,Segoe UI,Roboto,sans-serif;background:#f4f6f8;color:#111}
main{max-width:1180px;margin:0 auto;padding:12px}
header{background:#fff;border:1px solid #d8dee6;border-radius:10px;padding:10px 12px;margin-bottom:10px}
.title{font-weight:700;font-size:15px}.service{font-weight:600;margin-top:2px}
.summary{overflow-wrap:anywhere}
.amount{font-weight:700;font-size:16px;margin-top:2px}
.pageurl{margin-top:4px;font:11px/1.3 ui-monospace,SFMono-Regular,Menlo,monospace;color:#555;overflow-wrap:anywhere}
.warn{margin-top:6px;font-size:11px;color:#8a4b00}
.view{position:relative;background:#111;border-radius:8px;overflow:hidden;min-height:160px;display:flex;align-items:center;justify-content:center}
#screen{display:none;width:100%;height:auto;touch-action:none;user-select:none;-webkit-user-select:none;-webkit-touch-callout:none}
#msg{color:#ddd;font-size:13px;padding:24px;text-align:center}
.bar{margin-top:10px;background:#fff;border:1px solid #d8dee6;border-radius:10px;padding:10px}
#text-input{width:100%;font-size:16px;padding:8px 10px;border:1px solid #aeb8c4;border-radius:8px}
.row{display:flex;flex-wrap:wrap;gap:6px;margin-top:8px}
button{font:13px/1.2 system-ui,sans-serif;padding:8px 10px;border:1px solid #aeb8c4;border-radius:8px;background:#fff;color:#111;cursor:pointer}
button:disabled{opacity:.45;cursor:default}
button.primary{background:#0b6bcb;border-color:#0b6bcb;color:#fff;font-weight:600}
button.danger{color:#a40000}
.status{margin-top:8px;font-size:12px;font-weight:600;min-height:16px}
.hint{font-size:11px;color:#555;margin-top:6px}
@media (prefers-color-scheme: dark){body{background:#15181d;color:#e8edf3}header,.bar{background:#1e232b;border-color:#38414d}.pageurl,.hint{color:#aab4c0}.warn{color:#f0b35a}#text-input,button{background:#1e232b;color:#e8edf3;border-color:#556170}button.primary{background:#2b7de9;border-color:#2b7de9;color:#fff}}
</style>
</head>
<body>
<main>
<header>
  <div class="title">{{.Title}}</div>
  <div class="service">{{.Service}}</div>
  <div class="summary">{{.Summary}}</div>
  {{if .Instructions}}<div class="summary"><strong>Instructions:</strong> {{.Instructions}}</div>{{end}}
  {{if .Amount}}<div class="amount">{{.Amount}} {{.Currency}}</div>{{end}}
  <div class="pageurl" id="page-url">Loading page…</div>
  <div class="warn">Verify service, details and address. Enter credentials, payment or verification data only on this isolated page, never in chat.</div>
</header>
<div class="view" id="view">
  <img id="screen" alt="Remote page" draggable="false">
  <div id="msg">Connecting to the isolated browser…</div>
</div>
<div class="bar">
  <input id="text-input" autocomplete="off" autocorrect="off" autocapitalize="off" spellcheck="false" placeholder="Tap here to type / paste text">
  <div class="row">
    <button type="button" data-key="Enter">Enter</button>
    <button type="button" data-key="Tab">Tab</button>
    <button type="button" data-key="Backspace">Backspace</button>
    <button type="button" data-key="Escape">Esc</button>
    <button type="button" data-scroll="-300">Scroll ↑</button>
    <button type="button" data-scroll="300">Scroll ↓</button>
  </div>
  <div class="row">
    <button type="button" class="primary" id="paid">{{.ConfirmLabel}}</button>
    <button type="button" class="danger" id="cancel">Cancel</button>
  </div>
  <div class="status" id="status"></div>
  <div class="hint">This is a one-time isolated browser view. Closing or canceling ends the handoff.</div>
</div>
</main>
<script>
(() => {
  const img = document.getElementById('screen');
  const msg = document.getElementById('msg');
  const pageUrl = document.getElementById('page-url');
  const statusEl = document.getElementById('status');
  const input = document.getElementById('text-input');
  const paidBtn = document.getElementById('paid');
  const cancelBtn = document.getElementById('cancel');
  const path = location.pathname.replace(/\/+$/, '');
  const wsUrl = (location.protocol === 'https:' ? 'wss://' : 'ws://') + location.host + path + '/ws';
  let ws = null;
  let frameUrl = null;
  let decided = false;

  function setDecided(text) {
    decided = true;
    paidBtn.disabled = true;
    cancelBtn.disabled = true;
    statusEl.textContent = text;
    input.disabled = true;
  }

  function send(obj) {
    if (!ws || ws.readyState !== WebSocket.OPEN) return;
    try { ws.send(JSON.stringify(obj)); } catch (_) {}
  }

  function frameDims() {
    return { w: img.naturalWidth || 1280, h: img.naturalHeight || 720 };
  }

  function coords(e) {
    const r = img.getBoundingClientRect();
    const dims = frameDims();
    const x = r.width > 0 ? (e.clientX - r.left) / r.width * dims.w : 0;
    const y = r.height > 0 ? (e.clientY - r.top) / r.height * dims.h : 0;
    return { x: Math.max(0, Math.min(dims.w, x)), y: Math.max(0, Math.min(dims.h, y)) };
  }

  function buttonName(b) {
    return b === 1 ? 'middle' : b === 2 ? 'right' : 'left';
  }

  img.addEventListener('pointerdown', (e) => {
    if (decided) return;
    if (img.setPointerCapture) { try { img.setPointerCapture(e.pointerId); } catch (_) {} }
    const c = coords(e);
    send({ t: 'm', a: 'down', x: c.x, y: c.y, b: buttonName(e.button), c: 1, buttons: e.buttons });
    e.preventDefault();
  });
  img.addEventListener('pointermove', (e) => {
    if (decided) return;
    const c = coords(e);
    send({ t: 'm', a: 'move', x: c.x, y: c.y, buttons: e.buttons });
  });
  img.addEventListener('pointerup', (e) => {
    if (decided) return;
    const c = coords(e);
    send({ t: 'm', a: 'up', x: c.x, y: c.y, b: buttonName(e.button), c: 1 });
    e.preventDefault();
  });
  img.addEventListener('contextmenu', (e) => e.preventDefault());
  img.addEventListener('wheel', (e) => {
    if (decided) return;
    const c = coords(e);
    send({ t: 'w', x: c.x, y: c.y, dx: e.deltaX, dy: e.deltaY });
    e.preventDefault();
  }, { passive: false });

  let composing = false;
  function flushInput() {
    const value = input.value;
    if (value) {
      send({ t: 'text', text: value });
      input.value = '';
    }
  }
  input.addEventListener('compositionstart', () => { composing = true; });
  input.addEventListener('compositionend', () => { composing = false; flushInput(); });
  input.addEventListener('input', () => { if (!composing) flushInput(); });
  input.addEventListener('keydown', (e) => {
    if (decided) return;
    if (e.isComposing) return;
    if (e.key === 'Enter' || e.key === 'Tab' || e.key === 'Backspace' || e.key === 'Escape' ||
        e.key === 'Delete' || e.key.indexOf('Arrow') === 0 || e.key === 'Home' || e.key === 'End' ||
        e.key === 'PageUp' || e.key === 'PageDown') {
      e.preventDefault();
      if (e.key === 'Backspace' && input.value) {
        input.value = input.value.slice(0, -1);
        return;
      }
      send({ t: 'key', key: e.key });
    }
  });
  document.querySelectorAll('[data-key]').forEach((btn) => {
    btn.addEventListener('click', () => {
      if (decided) return;
      send({ t: 'key', key: btn.getAttribute('data-key') });
      input.focus();
    });
  });
  document.querySelectorAll('[data-scroll]').forEach((btn) => {
    btn.addEventListener('click', () => {
      if (decided) return;
      const dims = frameDims();
      send({ t: 'w', x: Math.round(dims.w / 2), y: Math.round(dims.h / 2), dx: 0, dy: Number(btn.getAttribute('data-scroll')) });
    });
  });
  paidBtn.addEventListener('click', () => {
    if (decided) return;
    setDecided('Step marked as completed. Returning control…');
    send({ t: 'confirm' });
  });
  cancelBtn.addEventListener('click', () => {
    if (decided) return;
    setDecided('Browser handoff canceled.');
    send({ t: 'cancel' });
  });

  try {
    ws = new WebSocket(wsUrl);
  } catch (_) {
    msg.textContent = 'Could not open the handoff view.';
    return;
  }
  ws.binaryType = 'blob';
  ws.onopen = () => { msg.textContent = 'Waiting for the remote page…'; };
  ws.onmessage = (ev) => {
    if (typeof ev.data === 'string') {
      try {
        const m = JSON.parse(ev.data);
        if (m.t === 'url' && typeof m.url === 'string') {
          pageUrl.textContent = m.url || 'Loading page…';
        } else if (m.t === 'status' && typeof m.status === 'string') {
          statusEl.textContent = m.status;
        }
      } catch (_) {}
      return;
    }
    if (frameUrl) URL.revokeObjectURL(frameUrl);
    frameUrl = URL.createObjectURL(ev.data);
    img.src = frameUrl;
    img.style.display = 'block';
    msg.style.display = 'none';
  };
  ws.onclose = () => {
    if (!decided) statusEl.textContent = 'Handoff view closed.';
  };
  ws.onerror = () => { msg.textContent = 'Handoff connection error.'; };
})();
</script>
</body>
</html>`

type handoffPageData struct {
	Kind         string
	Title        string
	ConfirmLabel string
	Service      string
	Summary      string
	Instructions string
	Amount       string
	Currency     string
}
