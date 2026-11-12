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
  #tabs { display:flex; gap:4px; padding:4px 14px 0; border-bottom:1px solid #26262b; overflow-x:auto; }
  .tab { background:#1e1e22; color:var(--dim); border:1px solid #33333a; border-bottom:none; font:12px ui-monospace,Consolas,monospace; padding:3px 10px; cursor:pointer; white-space:nowrap; }
  .tab.active { color:var(--fg); background:#26262b; }
  #log { flex:1; overflow-y:auto; padding:10px 14px; }
  .logview { display:none; }
  .logview.active { display:block; }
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
  <button id="newBtn" title="start a new session">+ new</button>
</header>
<div id="tabs"></div>
<div id="log"></div>
<div class="banner" id="approval">
  <span id="approvalText"></span>
  <button onclick="respond('allow_once', banner.dataset.sid)">once</button>
  <button onclick="respond('allow_session', banner.dataset.sid)">session</button>
  <button onclick="respond('deny', banner.dataset.sid)">deny</button>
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
      tabsEl = document.getElementById('tabs'), newBtn = document.getElementById('newBtn');
let nextId = 1, pending = {};

// ── per-session views (multi-session GUI, v1.1) ─────────────────────────
// Each open session owns a hidden log div and its own input history; tabs
// switch between them. Notifications carry sessionId and route themselves.
const views = {};            // sid → {el, streamEl, inputHistory, historyPos}
let activeSid = null;

function viewOf(sid) {
  if (!views[sid]) {
    const el = document.createElement('div');
    el.className = 'logview';
    log.appendChild(el);
    views[sid] = {el, streamEl: null, inputHistory: [], historyPos: -1};
  }
  return views[sid];
}
function renderTabs() {
  tabsEl.innerHTML = '';
  for (const sid of Object.keys(views)) {
    const b = document.createElement('button');
    b.className = 'tab' + (sid === activeSid ? ' active' : '');
    b.textContent = sid.slice(0, 13);
    b.onclick = () => switchSession(sid);
    tabsEl.appendChild(b);
  }
  const plus = document.createElement('button');
  plus.className = 'tab'; plus.textContent = '+'; plus.title = 'open another session';
  plus.onclick = () => newSession();
  tabsEl.appendChild(plus);
}

function row(prefix, text, cls, sid) {
  if (sid === undefined) sid = activeSid;
  const v = viewOf(sid);
  const d = document.createElement('div'); d.className = 'row';
  const p = document.createElement('span'); p.className = 'pref'; p.textContent = prefix.padStart(9) + ' ';
  const t = document.createElement('span'); if (cls) t.className = cls;
  // assistant text renders as markdown; everything else stays plain
  if (prefix.trim() === 'omni' && !cls) t.innerHTML = mdToHtml(text);
  else t.textContent = text;
  d.appendChild(p); d.appendChild(t); v.el.appendChild(d);
  if (sid === activeSid) v.el.parentElement.scrollTop = v.el.parentElement.scrollHeight;
}
function stream(text, sid) {
  if (sid === undefined) sid = activeSid;
  const v = viewOf(sid);
  if (!v.streamEl) {
    const d = document.createElement('div'); d.className = 'row';
    const p = document.createElement('span'); p.className = 'pref'; p.textContent = '     omni ';
    const t = document.createElement('span'); t.textContent = text;
    d.appendChild(p); d.appendChild(t); v.el.appendChild(d);
    v.streamEl = t;
  } else { v.streamEl.textContent += text; }
  if (sid === activeSid) v.el.parentElement.scrollTop = v.el.parentElement.scrollHeight;
}
function closeStream(sid) {
  if (sid === undefined) sid = activeSid;
  const v = viewOf(sid);
  v.streamEl = null;
  v.el.appendChild(document.createElement('div'));
  if (sid === activeSid) v.el.parentElement.scrollTop = v.el.parentElement.scrollHeight;
}

async function rpc(method, params) {
  const id = nextId++;
  const res = await fetch('/rpc', {method:'POST', headers:{'Content-Type':'application/json'},
    body: JSON.stringify({jsonrpc:'2.0', id, method, params})});
  const v = await res.json();
  if (v.error) throw new Error(v.error.message);
  return v.result;
}

function respond(decision, sid) {
  banner.style.display = 'none';
  const params = {decision};
  if (sid) params.sessionId = sid;
  rpc('approval.respond', params).catch(e => row('▸', 'approval failed: ' + e.message, 'err'));
}

function handleNotif(n) {
  const p = n.params || {};
  const sid = p.sessionId || activeSid; // session-tagged routing
  switch (n.method) {
    case 'stream.delta': stream(p.text, sid); break;
    case 'stream.reasoning': break;
    case 'tool.event':
      closeStream(sid);
      if (p.phase === 'start') row('▸', p.name + ' ' + (p.argsPreview || ''), '', sid);
      else if (p.phase === 'preview') {
        row('◇', 'diff ' + (p.path || '') + ' — review before deciding', 'dim', sid);
        (p.diff || '').split('\n').forEach(ln => row('', ln, 'dim', sid));
      }
      else row('✓', p.name + ' ' + (p.durationMs || 0) + 'ms ' + firstLine(p.resultPreview || ''), 'dim', sid);
      break;
    case 'compacted':
      closeStream(sid);
      row('▸', 'compacted: ' + p.evicted + ' folded into summary, ' + p.kept + ' kept', 'dim', sid);
      break;
    case 'approval.request':
      closeStream(sid);
      if (p.status === 'pending') row('▸', 'an approval is pending on the server', 'warn', sid);
      else {
        if (p.diff) {
          row('◇', 'diff ' + (p.path || '') + ' — review before deciding', 'warn', sid);
          (p.diff || '').split('\n').forEach(ln => row('', ln, 'dim', sid));
        }
        bannerText.textContent = ' ⚠ ' + p.tool + ' ' + (p.summary || '') + (sid ? '  (session ' + sid.slice(0, 8) + ')' : '');
        banner.style.display = 'block';
        banner.dataset.sid = sid || '';
      }
      break;
    case 'job.output':
      row('[' + (p.jobId || 'job') + ']', p.chunk || '', 'dim', sid);
      break;
    case 'turn.complete':
      closeStream(sid);
      const cls = p.reason === 'done' ? 'ok' : (p.reason === 'interrupted' ? 'warn' : (p.error ? 'err' : 'warn'));
      row('▸', 'turn ' + p.reason + (p.error ? ': ' + p.error : '') + ' · ' + (p.durationMs || 0) + 'ms · tokens ' + (p.tokensIn || 0) + '/' + (p.tokensOut || 0), cls, sid);
      break;
    case 'usage':
      if (sid && sid !== activeSid) break; // telemetry belongs to the visible tab
      const ctxS = p.windowTokens > 0 ? (p.contextTokens/1000).toFixed(1) + 'k / ' + (p.windowTokens/1000).toFixed(0) + 'k' : (p.contextTokens/1000).toFixed(1) + 'k';
      hdr.textContent = hdrBase + ' · session ' + (activeSid || '').slice(0, 8) + ' · ' + (p.tokPerSec || 0).toFixed(1) + ' tok/s · ctx ' + ctxS;
      break;
  }
}
let hdrBase = 'omni';
function firstLine(s) { return s.split('\n')[0].slice(0, 100); }

const es = new EventSource('/events');
es.onmessage = e => { try { handleNotif(JSON.parse(e.data)); } catch {} };
es.onerror = () => { hdr.textContent = 'omni — event stream lost (reconnecting…)'; };

// boot: the GUI NEVER has a null session — reload auto-resumes the most
// recent one (reload-and-continue is the default), or creates one. More
// sessions open as tabs on demand.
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

function renderSnapshot(snap, sid) {
  // replay a resumed session's history into its view
  const msgs = (snap && snap.messages) || [];
  for (const m of msgs) {
    if (!m.content) continue;
    const prefix = m.summary ? ' summary' : (m.role === 'user' ? '    you' : (m.role === 'assistant' ? '     omni' : '    tool'));
    row(prefix, m.content.length > 2000 ? m.content.slice(0, 2000) + ' …' : m.content, m.summary ? 'dim' : '', sid);
    closeStream(sid);
  }
}

async function switchSession(id) {
  if (!id) return;
  if (!views[id]) {
    try {
      const res = await rpc('session.resume', {sessionId: id});
      viewOf(id);
      activeSid = id;
      renderSnapshot(res.snapshot, id);
      row('▸', 'resumed session ' + id, 'dim', id);
    } catch (e) {
      row('▸', 'resume failed: ' + e.message, 'err');
      return;
    }
  }
  activeSid = id;
  for (const [sid, v] of Object.entries(views)) v.el.className = 'logview' + (sid === id ? ' active' : '');
  renderTabs();
  hdr.textContent = hdrBase + ' · session ' + id.slice(0, 8);
  banner.style.display = 'none';
}

newBtn.onclick = () => newSession();

async function newSession() {
  try {
    const res = await rpc('session.new', {});
    viewOf(res.sessionId);
    await switchSession(res.sessionId);
    row('▸', 'new session ' + res.sessionId, 'dim', res.sessionId);
  } catch (e) { row('▸', e.message, 'err'); }
}
boot();

form.onsubmit = async ev => {
  ev.preventDefault();
  const text = input.value.trim();
  if (!text) return;
  input.value = '';
  const v = viewOf(activeSid);
  v.inputHistory.push(text);
  if (v.inputHistory.length > 100) v.inputHistory.shift();
  v.historyPos = -1;
  row('    you', text, '', activeSid);
  try {
    await rpc('turn.submit', {sessionId: activeSid, text, idempotencyKey: 'gui-' + Date.now() + '-' + Math.random().toString(36).slice(2)});
  } catch (e) { row('▸', e.message, 'err'); }
};

input.addEventListener('keydown', ev => {
  const v = viewOf(activeSid);
  if (ev.key === 'ArrowUp' && v.inputHistory.length) {
    ev.preventDefault();
    v.historyPos = Math.min(v.historyPos + 1, v.inputHistory.length - 1);
    input.value = v.inputHistory[v.inputHistory.length - 1 - v.historyPos];
  } else if (ev.key === 'ArrowDown' && v.historyPos >= 0) {
    ev.preventDefault();
    v.historyPos--;
    input.value = v.historyPos < 0 ? '' : v.inputHistory[v.inputHistory.length - 1 - v.historyPos];
  }
});
</script>
</body>
</html>
`
