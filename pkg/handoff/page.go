package handoff

const handoffPageTemplate = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1, maximum-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; connect-src 'self' ws: wss:; img-src 'self' blob: data:; style-src 'unsafe-inline'; script-src 'unsafe-inline'; base-uri 'none'; form-action 'none'">
<title>Browser handoff</title>
<style>
:root{
  color-scheme:light dark;
  --pc-bg:#fbfbf8;
  --pc-surface:#f5f4ef;
  --pc-surface-2:#ebe9e0;
  --pc-border:#e4e3de;
  --pc-border-strong:#c9c9c4;
  --pc-text:#1c1c1f;
  --pc-text-2:#34343a;
  --pc-muted:#6d6d78;
  --pc-link:#b83a00;
  --pc-action-bg:#101013;
  --pc-action-fg:#fafaf4;
  --pc-action-bg-hover:#26262c;
  --pc-view-bg:#101013;
  --pc-danger:#b42318;
  --pc-orange:#ff5229;
  --pc-tangerine:#ff8204;
  --pc-yellow:#ffaf01;
  --pc-red:#e51300;
  --pc-crimson:#c4001d;
  --pc-font-body:'Inter',ui-sans-serif,system-ui,-apple-system,'Segoe UI',sans-serif;
  --pc-font-display:'Inter Tight','Inter',ui-sans-serif,system-ui,sans-serif;
  --pc-font-label:'Space Mono','DM Mono',ui-monospace,SFMono-Regular,Menlo,monospace;
  --pc-font-mono:'DM Mono',ui-monospace,SFMono-Regular,Menlo,Consolas,monospace;
}
@media (prefers-color-scheme: dark){
  :root{
    --pc-bg:#101013;
    --pc-surface:#1a1a1e;
    --pc-surface-2:#27272b;
    --pc-border:#27272b;
    --pc-border-strong:#474754;
    --pc-text:#fafaf4;
    --pc-text-2:#e8e6dc;
    --pc-muted:#a1a1aa;
    --pc-link:#ff9b73;
    --pc-action-bg:#f1f1f3;
    --pc-action-fg:#1a1a1e;
    --pc-action-bg-hover:#ffffff;
    --pc-view-bg:#0a0a0c;
    --pc-danger:#ff9b73;
  }
}
*{box-sizing:border-box}
html{-webkit-font-smoothing:antialiased;-moz-osx-font-smoothing:grayscale}
body{margin:0;padding:clamp(1rem,3vw,2rem) 0;background:var(--pc-bg);color:var(--pc-text);font-family:var(--pc-font-body);font-size:15px;line-height:1.5;letter-spacing:-0.005em}
::selection{background:rgba(255,82,41,0.24)}
main.pc-frame{position:relative;width:min(1200px,calc(100% - 2rem));margin:0 auto;border:1px solid var(--pc-border);background:var(--pc-bg)}
.pc-head{position:relative;padding:clamp(1.5rem,4vw,3rem) clamp(1.25rem,3.5vw,3rem) clamp(1.5rem,3vw,2.25rem);border-bottom:1px solid var(--pc-border)}
.pc-head::before,.pc-head::after{content:'';position:absolute;width:5px;height:5px;background:var(--pc-orange)}
.pc-head::before{top:-3px;left:-3px}
.pc-head::after{bottom:-3px;right:-3px}
.pc-head__top{display:flex;flex-wrap:wrap;align-items:flex-start;justify-content:space-between;gap:1rem;margin-bottom:clamp(1.25rem,3vw,2rem)}
.pc-eyebrow{display:inline-flex;align-items:center;gap:0.55rem;padding:0.4rem 0.7rem;border:1px solid var(--pc-border);border-radius:6px;background:var(--pc-surface);font-family:var(--pc-font-label);font-size:0.65rem;letter-spacing:0.08em;text-transform:uppercase;color:var(--pc-muted)}
.pc-eyebrow__dot{width:6px;height:6px;flex:0 0 6px;background:var(--pc-orange)}
.pc-head__aside{display:flex;flex-wrap:wrap;align-items:center;justify-content:flex-end;gap:0.75rem}
.pc-ramp{display:inline-flex;gap:2px;flex:0 0 auto}
.pc-ramp span{width:6px;height:6px;display:block;background:var(--pc-yellow)}
.pc-ramp span:nth-child(2){background:var(--pc-tangerine)}
.pc-ramp span:nth-child(3){background:var(--pc-orange)}
.pc-ramp span:nth-child(4){background:var(--pc-red)}
.pc-ramp span:nth-child(5){background:var(--pc-crimson)}
.pc-amount{display:flex;flex-direction:column;gap:0.15rem;padding:0.45rem 0.7rem;border:1px solid var(--pc-border);border-radius:6px;background:var(--pc-surface);font-family:var(--pc-font-display);font-size:1.25rem;font-weight:500;line-height:1.1;color:var(--pc-text);white-space:nowrap}
.pc-amount .pc-label{line-height:1.1}
.pc-kicker{margin-bottom:0.85rem;font-family:var(--pc-font-label);font-size:0.65rem;letter-spacing:0.09em;text-transform:uppercase;color:var(--pc-muted)}
.pc-kicker .service{color:var(--pc-text-2)}
.pc-title{margin:0 0 1rem;max-width:24ch;font-family:var(--pc-font-display);font-size:clamp(2.3rem,5vw,3.9rem);font-weight:500;line-height:1.02;letter-spacing:-0.03em;color:var(--pc-text);overflow-wrap:anywhere}
.pc-summary{max-width:48rem;margin:0;font-size:clamp(1rem,1.3vw,1.12rem);line-height:1.6;letter-spacing:-0.01em;color:var(--pc-text-2);overflow-wrap:anywhere}
.pc-instructions{margin-top:1.5rem;padding:1rem 1.15rem;border:1px solid var(--pc-border);border-left:2px solid var(--pc-orange);border-radius:6px;background:var(--pc-surface)}
.pc-instructions p{margin:0.35rem 0 0;font-size:0.9rem;line-height:1.55;color:var(--pc-text-2);overflow-wrap:anywhere}
.pc-meta{margin-top:1.25rem}
.pc-field{display:flex;flex-direction:column;gap:0.35rem;padding:0.7rem 0.85rem;border:1px solid var(--pc-border);border-radius:6px;background:var(--pc-bg)}
.pc-label{font-family:var(--pc-font-label);font-size:0.65rem;line-height:1.3;letter-spacing:0.08em;text-transform:uppercase;color:var(--pc-muted)}
.pageurl{font-family:var(--pc-font-mono);font-size:0.78rem;line-height:1.45;color:var(--pc-text-2);overflow-wrap:anywhere;word-break:break-word}
.pc-notice{display:flex;align-items:flex-start;gap:0.65rem;margin-top:1rem;padding-top:1rem;border-top:1px solid var(--pc-border);font-size:0.78rem;line-height:1.45;color:var(--pc-muted)}
.pc-notice__mark{width:6px;height:6px;flex:0 0 6px;margin-top:0.3rem;background:var(--pc-yellow)}
.pc-stage-wrap{padding:clamp(1rem,2.5vw,1.5rem);border-bottom:1px solid var(--pc-border);background:var(--pc-surface)}
.view{position:relative;display:flex;align-items:center;justify-content:center;min-height:clamp(190px,34vw,420px);overflow:hidden;border:1px solid var(--pc-border-strong);border-radius:6px;background:var(--pc-view-bg)}
.view::before,.view::after{content:'';position:absolute;z-index:2;width:5px;height:5px;pointer-events:none}
.view::before{top:0;left:0;background:var(--pc-yellow)}
.view::after{right:0;bottom:0;background:var(--pc-red)}
#screen{display:none;position:relative;z-index:1;width:100%;height:auto;touch-action:none;user-select:none;-webkit-user-select:none;-webkit-touch-callout:none}
#msg{padding:2.5rem 1rem;text-align:center;font-family:var(--pc-font-label);font-size:0.68rem;letter-spacing:0.08em;text-transform:uppercase;color:#a1a1aa}
.pc-controls{padding:clamp(1.25rem,3vw,2rem) clamp(1.25rem,3.5vw,3rem) clamp(1.5rem,3vw,2.25rem)}
.pc-control-head{display:flex;flex-wrap:wrap;align-items:baseline;justify-content:space-between;gap:0.5rem;margin-bottom:0.65rem}
.pc-control-note{font-size:0.78rem;line-height:1.4;color:var(--pc-muted)}
#text-input{display:block;width:100%;min-height:2.9rem;padding:0.7rem 0.85rem;border:1px solid var(--pc-border-strong);border-radius:6px;background:var(--pc-surface);color:var(--pc-text);font-family:var(--pc-font-body);font-size:16px;line-height:1.35;outline:none;transition:border-color 0.15s ease,box-shadow 0.15s ease,background-color 0.15s ease}
#text-input::placeholder{color:var(--pc-muted);opacity:0.9}
#text-input:focus{border-color:var(--pc-orange);background:var(--pc-bg);box-shadow:0 0 0 2px rgba(255,82,41,0.18)}
#text-input:disabled{opacity:0.5;cursor:default}
.row{display:flex;flex-wrap:wrap;gap:0.5rem;margin-top:0.75rem}
.pc-keys{display:grid;grid-template-columns:repeat(6,minmax(0,1fr));gap:0.5rem;margin-top:0.75rem}
.pc-btn{display:inline-flex;align-items:center;justify-content:center;gap:0.55rem;min-height:2.55rem;padding:0 1rem;border:1px solid transparent;border-radius:6px;background:transparent;color:var(--pc-text);font-family:var(--pc-font-display);font-size:0.9rem;font-weight:500;letter-spacing:0.005em;line-height:1.2;text-decoration:none;cursor:pointer;transition:background-color 0.15s ease,border-color 0.15s ease,color 0.15s ease}
.pc-btn:focus-visible{outline:2px solid var(--pc-orange);outline-offset:2px}
.pc-btn:disabled{opacity:0.45;cursor:default}
.pc-btn--primary{background:var(--pc-action-bg);border-color:var(--pc-action-bg);color:var(--pc-action-fg)}
.pc-btn--primary:hover:not(:disabled){background:var(--pc-action-bg-hover);border-color:var(--pc-action-bg-hover);color:var(--pc-action-fg)}
.pc-btn--ghost{background:var(--pc-bg);border-color:var(--pc-border-strong);color:var(--pc-text)}
.pc-btn--ghost:hover:not(:disabled){background:var(--pc-surface-2);border-color:var(--pc-border-strong)}
.pc-btn--danger{background:transparent;border-color:var(--pc-border-strong);color:var(--pc-danger)}
.pc-btn--danger:hover:not(:disabled){background:var(--pc-surface-2);border-color:var(--pc-danger)}
.pc-btn--key{min-height:2.25rem;padding:0 0.5rem;font-family:var(--pc-font-label);font-size:0.66rem;letter-spacing:0.04em;text-transform:uppercase}
.pc-btn__arrow{width:0.85rem;height:0.62rem;flex:0 0 auto;transition:transform 0.15s ease}
.pc-btn:hover:not(:disabled) .pc-btn__arrow{transform:translateX(3px)}
.pc-actions{display:flex;flex-wrap:wrap;align-items:stretch;gap:0.65rem;margin-top:1rem}
#paid{flex:1 1 16rem;min-height:3rem;padding:0 1.25rem;font-size:1rem}
#cancel{min-height:3rem;padding:0 1.25rem}
.status{min-height:1rem;margin-top:0.85rem;font-family:var(--pc-font-label);font-size:0.67rem;letter-spacing:0.06em;text-transform:uppercase;color:var(--pc-text-2)}
.hint{margin-top:0.5rem;font-size:0.8rem;line-height:1.5;color:var(--pc-muted)}
@media (max-width:760px){
  .pc-keys{grid-template-columns:repeat(3,minmax(0,1fr))}
  .pc-title{font-size:clamp(2.1rem,10vw,3rem)}
  .pc-head__aside{justify-content:flex-start}
}
@media (max-width:560px){
  .pc-actions{flex-direction:column}
  .pc-actions .pc-btn{width:100%;flex-basis:auto}
}
@media (prefers-reduced-motion:reduce){
  .pc-btn,.pc-btn__arrow,#text-input{transition:none}
  .pc-btn:hover:not(:disabled) .pc-btn__arrow{transform:none}
}
</style>
</head>
<body>
<main class="pc-frame">
<header class="pc-head">
  <div class="pc-head__top">
    <div class="pc-eyebrow"><span class="pc-eyebrow__dot" aria-hidden="true"></span>PicoClaw · Isolated browser handoff</div>
    <div class="pc-head__aside">
      {{if .Amount}}<div class="pc-amount"><span class="pc-label">Amount</span><span>{{.Amount}} {{.Currency}}</span></div>{{end}}
      <div class="pc-ramp" aria-hidden="true"><span></span><span></span><span></span><span></span><span></span></div>
    </div>
  </div>
  <div class="pc-kicker">Action required · <span class="service">{{.Service}}</span></div>
  <h1 class="pc-title title">{{.Title}}</h1>
  <p class="pc-summary summary">{{.Summary}}</p>
  {{if .Instructions}}<div class="pc-instructions"><div class="pc-label">Instructions</div><p>{{.Instructions}}</p></div>{{end}}
  <div class="pc-meta">
    <div class="pc-field pc-field--url">
      <div class="pc-label">Remote page</div>
      <div class="pageurl" id="page-url">Loading page…</div>
    </div>
  </div>
  <div class="pc-notice"><span class="pc-notice__mark" aria-hidden="true"></span><span>The service, summary and amount above are written by the AI agent and are not verified. Check them against the remote page address, and enter credentials, payment or verification data only on this isolated page, never in chat.</span></div>
</header>
<section class="pc-stage-wrap" aria-label="Live isolated browser view">
  <div class="view" id="view">
    <img id="screen" alt="Remote page" draggable="false">
    <div id="msg">Connecting to the isolated browser…</div>
  </div>
</section>
<section class="pc-controls bar" aria-label="Browser controls">
  <div class="pc-control-head">
    <div class="pc-label">Keyboard input</div>
    <div class="pc-control-note">Tap the field to type or paste into the remote page</div>
  </div>
  <input id="text-input" autocomplete="off" autocorrect="off" autocapitalize="off" spellcheck="false" placeholder="Tap here to type / paste text">
  <div class="row pc-keys">
    <button type="button" class="pc-btn pc-btn--ghost pc-btn--key" data-key="Enter">Enter</button>
    <button type="button" class="pc-btn pc-btn--ghost pc-btn--key" data-key="Tab">Tab</button>
    <button type="button" class="pc-btn pc-btn--ghost pc-btn--key" data-key="Backspace">Backspace</button>
    <button type="button" class="pc-btn pc-btn--ghost pc-btn--key" data-key="Escape">Esc</button>
    <button type="button" class="pc-btn pc-btn--ghost pc-btn--key" data-scroll="-300">Scroll ↑</button>
    <button type="button" class="pc-btn pc-btn--ghost pc-btn--key" data-scroll="300">Scroll ↓</button>
  </div>
  <div class="pc-actions">
    <button type="button" class="pc-btn pc-btn--primary" id="paid">{{.ConfirmLabel}}<svg class="pc-btn__arrow" viewBox="0 0 7 5" aria-hidden="true" shape-rendering="crispEdges" fill="currentColor"><rect x="0" y="2" width="5" height="1"/><rect x="4" y="0" width="1" height="1"/><rect x="5" y="1" width="1" height="1"/><rect x="6" y="2" width="1" height="1"/><rect x="5" y="3" width="1" height="1"/><rect x="4" y="4" width="1" height="1"/></svg></button>
    <button type="button" class="pc-btn pc-btn--danger" id="cancel">Cancel</button>
  </div>
  <div class="status" id="status"></div>
  <div class="hint">This is a private isolated browser view for this handoff only. Pressing Cancel or the confirm button ends it; closing this page does not, so you can come back until it expires.</div>
</section>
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
  let decided = false;  // the server acknowledged the decision
  let pending = false;  // Done/Cancel sent, acknowledgement not received yet
  let attempts = 0;
  let retryTimer = null;

  function setControls(disabled, text) {
    paidBtn.disabled = disabled;
    cancelBtn.disabled = disabled;
    input.disabled = disabled;
    statusEl.textContent = text;
  }

  function setDecided(text) {
    decided = true;
    pending = false;
    setControls(true, text);
  }

  // send reports whether the message went out; a closed socket drops it.
  function send(obj) {
    if (!ws || ws.readyState !== WebSocket.OPEN) return false;
    try { ws.send(JSON.stringify(obj)); return true; } catch (_) { return false; }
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
    if (decided || pending) return;
    if (img.setPointerCapture) { try { img.setPointerCapture(e.pointerId); } catch (_) {} }
    const c = coords(e);
    send({ t: 'm', a: 'down', x: c.x, y: c.y, b: buttonName(e.button), c: 1, buttons: e.buttons });
    e.preventDefault();
  });
  img.addEventListener('pointermove', (e) => {
    if (decided || pending) return;
    const c = coords(e);
    send({ t: 'm', a: 'move', x: c.x, y: c.y, buttons: e.buttons });
  });
  img.addEventListener('pointerup', (e) => {
    if (decided || pending) return;
    const c = coords(e);
    send({ t: 'm', a: 'up', x: c.x, y: c.y, b: buttonName(e.button), c: 1 });
    e.preventDefault();
  });
  img.addEventListener('contextmenu', (e) => e.preventDefault());
  img.addEventListener('wheel', (e) => {
    if (decided || pending) return;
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
    if (decided || pending) return;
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
      if (decided || pending) return;
      send({ t: 'key', key: btn.getAttribute('data-key') });
      input.focus();
    });
  });
  document.querySelectorAll('[data-scroll]').forEach((btn) => {
    btn.addEventListener('click', () => {
      if (decided || pending) return;
      const dims = frameDims();
      send({ t: 'w', x: Math.round(dims.w / 2), y: Math.round(dims.h / 2), dx: 0, dy: Number(btn.getAttribute('data-scroll')) });
    });
  });
  // Nothing is claimed until the server confirms it received the decision.
  function decide(kind) {
    if (decided || pending) return;
    if (!send({ t: kind })) {
      statusEl.textContent = 'Not connected. Wait for the view to reconnect, then try again.';
      return;
    }
    pending = true;
    setControls(true, 'Sending…');
  }
  paidBtn.addEventListener('click', () => decide('confirm'));
  cancelBtn.addEventListener('click', () => decide('cancel'));

  function handleMessage(ev) {
    if (typeof ev.data === 'string') {
      try {
        const m = JSON.parse(ev.data);
        if (m.t === 'url' && typeof m.url === 'string') {
          pageUrl.textContent = m.url || 'Loading page…';
        } else if (m.t === 'status' && typeof m.status === 'string') {
          statusEl.textContent = m.status;
        } else if (m.t === 'received') {
          if (!m.accepted) setDecided('This handoff was already closed. You can close this page.');
          else if (m.d === 'confirm') setDecided('Step marked as completed. Returning control…');
          else setDecided('Browser handoff canceled.');
        }
      } catch (_) {}
      return;
    }
    if (frameUrl) URL.revokeObjectURL(frameUrl);
    frameUrl = URL.createObjectURL(ev.data);
    img.src = frameUrl;
    img.style.display = 'block';
    msg.style.display = 'none';
  }

  // The socket dies when the phone switches apps or a proxy drops an idle
  // connection. Reconnect instead of leaving a dead view; the server keeps the
  // handoff alive until it is decided or expires.
  function retry() {
    if (decided) return;
    if (attempts >= 8) {
      statusEl.textContent = 'Connection lost. Reload this page to retry.';
      return;
    }
    statusEl.textContent = 'Connection lost. Reconnecting…';
    retryTimer = setTimeout(connect, Math.min(8000, 500 * Math.pow(2, attempts++)));
  }

  function connect() {
    clearTimeout(retryTimer);
    let sock;
    try {
      sock = new WebSocket(wsUrl);
    } catch (_) {
      retry();
      return;
    }
    ws = sock;
    sock.binaryType = 'blob';
    sock.onopen = () => {
      attempts = 0;
      if (!decided && !pending) statusEl.textContent = '';
      if (!frameUrl) msg.textContent = 'Waiting for the remote page…';
    };
    sock.onmessage = handleMessage;
    sock.onclose = () => {
      if (sock !== ws || decided) return;
      if (pending) {
        // No acknowledgement arrived, so the decision may be lost: let the user retry.
        pending = false;
        setControls(false, '');
      }
      retry();
    };
    sock.onerror = () => { if (!frameUrl) msg.textContent = 'Handoff connection error.'; };
  }

  document.addEventListener('visibilitychange', () => {
    if (document.visibilityState !== 'visible' || decided) return;
    if (!ws || ws.readyState > WebSocket.OPEN) {
      attempts = 0;
      connect();
    }
  });
  connect();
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
