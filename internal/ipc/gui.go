package ipc

// indexHTML is the omni web GUI: a single vanilla-JS page, no build step,
// no dependencies — a pure protocol client over /rpc + /events. Embedded so
// `omni serve --http` needs no assets on disk.

const indexHTML = `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<title>omni — agent harness</title>
<style>
  :root { --bg:#141416; --fg:#d7d7db; --dim:#6a6a72; --ok:#7ec699; --warn:#e5c07b; --err:#e06c75; --accent:#61afef; }
  * { box-sizing: border-box; }
  body { margin:0; background:var(--bg); color:var(--fg); font:14px/1.5 ui-monospace,Consolas,monospace; display:flex; flex-direction:column; height:100vh; }
  header { padding:8px 14px; border-bottom:1px solid #26262b; color:var(--dim); white-space:nowrap; overflow:hidden; text-overflow:ellipsis; display:flex; gap:10px; align-items:center; }
header #hdr { flex:1; overflow:hidden; text-overflow:ellipsis; }
header select, header button { background:#1e1e22; color:var(--fg); border:1px solid #33333a; font:12px ui-monospace,Consolas,monospace; padding:2px 6px; cursor:pointer; max-width:340px; }
  #log { flex:1; overflow-y:auto; padding:10px 14px; }
  .row { margin:2px 0; white-space:pre-wrap; word-break:break-word; }
  .mdcode { background:#1a1a1e; border:1px solid #2a2a30; padding:8px 10px; margin:6px 0; overflow-x:auto; white-space:pre; font-size:13px; }
  .mdh { font-weight:bold; margin:8px 0 2px; }
  .row ul, .row ol { margin:2px 0; padding-left:22px; }
  .row code { background:#1a1a1e; padding:1px 4px; border-radius:3px; }
  .pref { color:var(--dim); user-select:none; }
  .dim { color:var(--dim); }
  .ok { color:var(--ok); } .err { color:var(--err); } .warn { color:var(--warn); }
  form { display:flex; border-top:1px solid #26262b; }
  #in { flex:1; background:transparent; border:0; outline:0; color:var(--fg); font:inherit; padding:12px 14px; }
  #send { background:transparent; border:0; color:var(--accent); font:inherit; padding:0 18px; cursor:pointer; }
  .banner { background:#3a1d20; color:var(--err); padding:8px 14px; border-top:1px solid #26262b; display:none; }
  .banner button { float:right; margin-left:8px; background:#5c2a2f; color:var(--fg); border:0; padding:2px 10px; cursor:pointer; font:inherit; }
</style>
</head>
<body>
<header>
  <span id="hdr">omni — connecting…</span>
  <select id="sessionPick" title="pick a session"></select>
  <button id="newBtn" title="start a new session">+ new</button>
</header>
<div id="log"></div>
<div class="banner" id="approval">
  <span id="approvalText"></span>
  <button onclick="respond('allow_once')">once</button>
  <button onclick="respond('allow_session')">session</button>
  <button onclick="respond('deny')">deny</button>
</div>
<form id="f"><input id="in" autocomplete="off" placeholder="type a task, Enter to run"><button id="send">run</button></form>
<script>
// ── tiny markdown renderer (stdlib-free, v1.1 Tier-2) ───────────────────
// Handles: fenced code blocks, inline code spans, **bold**, *italic*,
// headings, bullet/numbered lists, paragraphs. Everything is HTML-escaped
// first — no injection path from model output.
// (No literal backticks below: this file is a Go raw string; BT is the
// backtick character, built via char code.)

function esc(s) {
  return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}
const BT = String.fromCharCode(96);
function inlineMd(s) {
  let h = esc(s);
  h = h.replace(new RegExp(BT + '([^' + BT + ']+)' + BT, 'g'), '<code>$1</code>');
  h = h.replace(/\*\*([^*]+)\*\*/g, '<b>$1</b>');
  h = h.replace(/\*([^*\n]+)\*/g, '<i>$1</i>');
  return h;
}
function mdToHtml(src) {
  const lines = src.split('\n');
  let html = '', inCode = false, inList = false, listTag = '';
  const closeList = () => { if (inList) { html += '</' + listTag + '>'; inList = false; } };
  const fence = new RegExp('^' + BT + BT + BT + '(\\w*)\\s*$');
  for (const raw of lines) {
    const m = raw.match(fence);
    if (m) {
      closeList();
      if (!inCode) { html += '<pre class="mdcode">'; inCode = true; }
      else { html += '</pre>'; inCode = false; }
      continue;
    }
    if (inCode) { html += esc(raw) + '\n'; continue; }
    const t = raw.trim();
    if (!t) { closeList(); continue; }
    const h = t.match(/^(#{1,3})\s+(.*)/);
    if (h) { closeList(); html += '<div class="mdh">' + inlineMd(h[2]) + '</div>'; continue; }
    const ul = t.match(/^[-*]\s+(.*)/);
    if (ul) {
      if (!inList || listTag !== 'ul') { closeList(); html += '<ul>'; inList = true; listTag = 'ul'; }
      html += '<li>' + inlineMd(ul[1]) + '</li>';
      continue;
    }
    const ol = t.match(/^\d+[.)]\s+(.*)/);
    if (ol) {
      if (!inList || listTag !== 'ol') { closeList(); html += '<ol>'; inList = true; listTag = 'ol'; }
      html += '<li>' + inlineMd(ol[1]) + '</li>';
      continue;
    }
    closeList();
    html += '<p>' + inlineMd(t) + '</p>';
  }
  closeList();
  if (inCode) html += '</pre>';
  return html;
}
// ── end markdown ────────────────────────────────────────────────────────

const log = document.getElementById('log'), hdr = document.getElementById('hdr'),
      banner = document.getElementById('approval'), bannerText = document.getElementById('approvalText'),
      form = document.getElementById('f'), input = document.getElementById('in'),
      sessionPick = document.getElementById('sessionPick'), newBtn = document.getElementById('newBtn');
let sessionId = null, nextId = 1, pending = {}, inputHistory = [], historyPos = -1;

function row(prefix, text, cls) {
  const d = document.createElement('div'); d.className = 'row';
  const p = document.createElement('span'); p.className = 'pref'; p.textContent = prefix.padStart(9) + ' ';
  const t = document.createElement('span'); if (cls) t.className = cls;
  // assistant text renders as markdown; everything else stays plain
  if (prefix.trim() === 'omni' && !cls) t.innerHTML = mdToHtml(text);
  else t.textContent = text;
  d.appendChild(p); d.appendChild(t); log.appendChild(d);
  log.scrollTop = log.scrollHeight;
}
let streamEl = null;
function stream(text) {
  if (!streamEl) {
    const d = document.createElement('div'); d.className = 'row';
    const p = document.createElement('span'); p.className = 'pref'; p.textContent = '     omni ';
    const t = document.createElement('span'); t.textContent = text;
    d.appendChild(p); d.appendChild(t); log.appendChild(d);
    streamEl = t;
  } else { streamEl.textContent += text; }
  log.scrollTop = log.scrollHeight;
}
function closeStream() { streamEl = null; log.appendChild(document.createElement('div')); log.scrollTop = log.scrollHeight; }

async function rpc(method, params) {
  const id = nextId++;
  const res = await fetch('/rpc', {method:'POST', headers:{'Content-Type':'application/json'},
    body: JSON.stringify({jsonrpc:'2.0', id, method, params})});
  const v = await res.json();
  if (v.error) throw new Error(v.error.message);
  return v.result;
}

function respond(decision) {
  banner.style.display = 'none';
  rpc('approval.respond', {decision}).catch(e => row('▸', 'approval failed: ' + e.message, 'err'));
}

function handleNotif(n) {
  const p = n.params || {};
  switch (n.method) {
    case 'stream.delta': stream(p.text); break;
    case 'stream.reasoning': break;
    case 'tool.event':
      closeStream();
      if (p.phase === 'start') row('▸', p.name + ' ' + (p.argsPreview || ''));
      else if (p.phase === 'preview') {
        row('◇', 'diff ' + (p.path || ''), 'dim');
        (p.diff || '').split('\n').forEach(ln => row('', ln, 'dim'));
      }
      else row('✓', p.name + ' ' + (p.durationMs || 0) + 'ms ' + firstLine(p.resultPreview || ''), 'dim');
      break;
    case 'compacted':
      closeStream();
      row('▸', 'compacted: ' + p.evicted + ' folded into summary, ' + p.kept + ' kept', 'dim');
      break;
    case 'approval.request':
      closeStream();
      if (p.status === 'pending') row('▸', 'an approval is pending on the server', 'warn');
      else {
        if (p.diff) {
          row('◇', 'diff ' + (p.path || '') + ' — review before deciding', 'warn');
          (p.diff || '').split('\n').forEach(ln => row('', ln, 'dim'));
        }
        bannerText.textContent = ' ⚠ ' + p.tool + ' ' + (p.summary || '');
        banner.style.display = 'block';
      }
      break;
    case 'job.output':
      row('[' + (p.jobId || 'job') + ']', p.chunk || '', 'dim');
      break;
    case 'turn.complete':
      closeStream();
      const cls = p.reason === 'done' ? 'ok' : (p.reason === 'interrupted' ? 'warn' : (p.error ? 'err' : 'warn'));
      row('▸', 'turn ' + p.reason + (p.error ? ': ' + p.error : '') + ' · ' + (p.durationMs || 0) + 'ms · tokens ' + (p.tokensIn || 0) + '/' + (p.tokensOut || 0), cls);
      break;
    case 'usage':
      const ctxS = p.windowTokens > 0 ? (p.contextTokens/1000).toFixed(1) + 'k / ' + (p.windowTokens/1000).toFixed(0) + 'k' : (p.contextTokens/1000).toFixed(1) + 'k';
      hdr.textContent = hdrBase + ' · ' + (p.tokPerSec || 0).toFixed(1) + ' tok/s · ctx ' + ctxS;
      break;
  }
}
let hdrBase = 'omni';
function firstLine(s) { return s.split('\n')[0].slice(0, 100); }

const es = new EventSource('/events');
es.onmessage = e => { try { handleNotif(JSON.parse(e.data)); } catch {} };
es.onerror = () => { hdr.textContent = 'omni — event stream lost (reconnecting…)'; };

// boot: the GUI NEVER has a null session — reload auto-resumes the most
// recent one (reload-and-continue is the default), or creates one.
async function boot() {
  try {
    const init = await rpc('initialize', {protocol: 1, client: 'web-gui'});
    hdrBase = 'omni — ' + (init.model || '?') + ' @ ' + (init.baseUrl || '');
    const sessions = (await rpc('session.list', {})).sessions || [];
    if (sessions.length) await switchSession(sessions[0].id);
    else await newSession();
  } catch (e) {
    hdr.textContent = 'omni — ' + e.message;
  }
}

function renderSnapshot(snap) {
  // replay a resumed session's history into the log
  const msgs = (snap && snap.messages) || [];
  for (const m of msgs) {
    if (!m.content) continue;
    const prefix = m.summary ? ' summary' : (m.role === 'user' ? '    you' : (m.role === 'assistant' ? '     omni' : '    tool'));
    row(prefix, m.content.length > 2000 ? m.content.slice(0, 2000) + ' …' : m.content, m.summary ? 'dim' : '');
    closeStream();
  }
}

async function refreshSessions(selectId) {
  try {
    const sessions = await rpc('session.list', {});
    sessionPick.innerHTML = '';
    const optNew = document.createElement('option');
    optNew.value = '__new__'; optNew.textContent = '— new session —';
    sessionPick.appendChild(optNew);
    for (const s of (sessions.sessions || []).slice(0, 50)) {
      const o = document.createElement('option');
      o.value = s.id;
      o.textContent = s.id.slice(0, 16) + '  ' + (s.firstTask || '').slice(0, 44);
      sessionPick.appendChild(o);
    }
    if (selectId) sessionPick.value = selectId;
  } catch {}
}

async function setCurrent(id) {
  sessionId = id;
  await refreshSessions(id); // keep the dropdown in sync with reality
  hdr.textContent = hdrBase + ' · session ' + id.slice(0, 13);
}

async function switchSession(id) {
  if (!id || id === sessionId) return;
  log.innerHTML = '';
  closeStream();
  try {
    const res = await rpc('session.resume', {sessionId: id});
    await setCurrent(res.sessionId);
    renderSnapshot(res.snapshot);
    row('▸', 'resumed session ' + sessionId, 'dim');
    banner.style.display = 'none';
  } catch (e) {
    row('▸', 'resume failed: ' + e.message, 'err');
  }
}

sessionPick.onchange = () => {
  const v = sessionPick.value;
  if (v === '__new__') { newSession(); }
  else { switchSession(v); }
};
newBtn.onclick = () => newSession();

async function newSession() {
  try {
    const res = await rpc('session.new', {});
    log.innerHTML = '';
    closeStream();
    await setCurrent(res.sessionId);
    row('▸', 'new session ' + sessionId, 'dim');
    banner.style.display = 'none';
  } catch (e) { row('▸', e.message, 'err'); }
}
boot();

form.onsubmit = async ev => {
  ev.preventDefault();
  const text = input.value.trim();
  if (!text) return;
  input.value = '';
  inputHistory.push(text);
  if (inputHistory.length > 100) inputHistory.shift();
  historyPos = -1;
  row('    you', text);
  try {
    if (!sessionId) await newSession(); // defensive: never submit without a session
    await rpc('turn.submit', {sessionId, text, idempotencyKey: 'gui-' + Date.now() + '-' + Math.random().toString(36).slice(2)});
  } catch (e) { row('▸', e.message, 'err'); }
};

input.addEventListener('keydown', ev => {
  if (ev.key === 'ArrowUp' && inputHistory.length) {
    ev.preventDefault();
    historyPos = Math.min(historyPos + 1, inputHistory.length - 1);
    input.value = inputHistory[inputHistory.length - 1 - historyPos];
  } else if (ev.key === 'ArrowDown' && historyPos >= 0) {
    ev.preventDefault();
    historyPos--;
    input.value = historyPos < 0 ? '' : inputHistory[inputHistory.length - 1 - historyPos];
  }
});
</script>
</body>
</html>
`
