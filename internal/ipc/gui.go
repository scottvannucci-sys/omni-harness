package ipc

// Embedded web GUI (served by `omni serve --http`): a modern app shell —
// left sidebar (sessions, recent, tools, MCP servers), centered chat
// column with a slim topbar and rounded composer. Everything is a single
// hand-rolled HTML/CSS/JS page embedded in the binary: no assets on disk,
// no dependencies, no build step (DECISIONS #29). The __OMNI_TOOLS_JSON__
// placeholder is replaced at serve time with the tool/MCP catalog.

const indexHTML = `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<title>omni</title>
<style>
  :root {
    --bg:#131316; --side:#191920; --panel:#202028; --line:#2a2a33;
    --text:#e9e9ec; --dim:#9b9ba6; --accent:#7c8cff; --accent2:#5a6bd8;
    --ok:#58d38c; --warn:#e8b45a; --err:#e86a6a; --radius:10px;
  }
  * { box-sizing:border-box; }
  html, body { margin:0; height:100%; background:var(--bg); color:var(--text);
    font:14px/1.5 system-ui,-apple-system,'Segoe UI',Roboto,sans-serif; }
  #app { display:flex; height:100vh; }

  /* ── sidebar ── */
  #side { width:252px; min-width:252px; background:var(--side); border-right:1px solid var(--line);
    display:flex; flex-direction:column; overflow:hidden; }
  #sideScroll { flex:1; overflow-y:auto; min-height:0; }
  #gearTop { color:var(--accent); margin-top:2px; }
  .brand { display:flex; align-items:center; gap:8px; padding:14px 14px 10px; font-weight:600; font-size:15px; }
  .brand .dot { width:10px; height:10px; border-radius:50%; background:var(--accent);
    box-shadow:0 0 8px var(--accent); }
  .chip { margin-left:auto; font-size:11px; color:var(--dim); background:var(--panel);
    border:1px solid var(--line); border-radius:20px; padding:1px 8px; max-width:120px;
    overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
  .sect { padding:12px 14px 4px; font-size:10px; letter-spacing:.12em; text-transform:uppercase;
    color:var(--dim); }
  .sideitem { display:block; width:calc(100% - 16px); margin:1px 8px; padding:5px 10px; text-align:left;
    background:none; border:none; border-radius:8px; color:var(--text); font:inherit; font-size:13px;
    cursor:pointer; white-space:nowrap; overflow:hidden; text-overflow:ellipsis; }
  .sideitem:hover { background:var(--panel); }
  .sideitem.active { background:var(--panel); color:var(--accent); }
  .sideitem .sub { color:var(--dim); font-size:11px; margin-left:6px; }
  .sidebtn { display:block; width:calc(100% - 16px); margin:4px 8px; padding:6px 10px; text-align:left;
    background:none; border:1px dashed var(--line); border-radius:8px; color:var(--dim);
    font:inherit; font-size:13px; cursor:pointer; }
  .sidebtn:hover { color:var(--accent); border-color:var(--accent); }
  .toolrow { display:flex; align-items:center; gap:6px; padding:2px 14px; font-size:12px; color:var(--text); }
  .toolrow .tname { overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
  .badge { margin-left:auto; flex:none; font-size:10px; border-radius:8px; padding:0 6px;
    border:1px solid var(--line); color:var(--dim); }
  .badge.r { color:var(--ok); border-color:#2e5c42; }
  .badge.m { color:var(--accent); border-color:#3d4a8c; }
  .toolscroll { max-height:180px; overflow-y:auto; }
  .foot { margin-top:auto; padding:10px 14px; font-size:11px; color:var(--dim);
    border-top:1px solid var(--line); overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }

  /* ── main column ── */
  #main { flex:1; display:flex; flex-direction:column; min-width:0; }
  #topbar { display:flex; align-items:center; gap:12px; padding:10px 18px;
    border-bottom:1px solid var(--line); color:var(--dim); font-size:12px; }
  #hdr { overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
  #modelSel { background:var(--panel); border:1px solid var(--line); border-radius:8px;
    color:var(--text); font:12px ui-monospace,Consolas,monospace; padding:2px 6px; cursor:pointer;
    max-width:220px; flex:none; }
  .viewbtn { background:none; border:1px solid var(--line); border-radius:8px; color:var(--dim);
    font:inherit; font-size:12px; padding:2px 10px; cursor:pointer; flex:none; }
  .viewbtn.active { color:var(--accent); border-color:var(--accent); }

  /* ── board pane (kanban, v1.1 multi-agent) ── */
  #boardPane { display:none; flex:1; overflow-x:auto; padding:14px; gap:10px; }
  #boardPane.active { display:flex; }
  #boardPane.hidden ~ #log, body.board-mode #log { display:none; }
  .bcol { flex:1; min-width:210px; background:var(--panel); border:1px solid var(--line);
    border-radius:10px; padding:8px; display:flex; flex-direction:column; gap:6px; max-height:100%; }
  .bcol h4 { margin:0 0 2px; font-size:11px; letter-spacing:.1em; text-transform:uppercase;
    color:var(--dim); text-align:center; }
  .bcard { background:var(--side); border:1px solid var(--line); border-radius:8px; padding:7px 9px;
    font-size:12px; cursor:default; }
  .bcard .t { word-break:break-word; }
  .bcard .m { color:var(--dim); font-size:10px; margin-top:3px; display:flex; gap:6px; align-items:center; flex-wrap:wrap; }
  .bcard .m a { color:var(--accent); cursor:pointer; text-decoration:none; }
  .bcard .m select { background:var(--side); border:1px solid var(--line); border-radius:6px;
    color:var(--dim); font:10px ui-monospace,Consolas,monospace; }
  .bcard .m button { background:none; border:1px solid var(--line); border-radius:6px; color:var(--accent);
    font:10px inherit; padding:0 6px; cursor:pointer; }
  .bcard .m button:hover { border-color:var(--accent); }
  .badd { display:flex; gap:4px; margin-bottom:4px; }
  .badd input { flex:1; background:var(--side); border:1px solid var(--line); border-radius:6px;
    color:var(--text); font:12px inherit; padding:4px 7px; outline:none; min-width:0; }
  .meterwrap { margin-left:auto; width:140px; height:6px; background:var(--panel);
    border-radius:4px; overflow:hidden; flex:none; }
  #meter { display:block; height:100%; width:0; background:var(--accent); border-radius:4px;
    transition:width .4s ease; }
  #tokrate { flex:none; }

  #log { flex:1; overflow-y:auto; padding:18px 0; }
  .logview { display:none; max-width:860px; margin:0 auto; padding:0 24px; }
  .logview.active { display:block; }
  .row { margin:4px 0; white-space:pre-wrap; word-break:break-word; }
  .row.you { color:#c9d4ff; background:rgba(124,140,255,.08); border-left:3px solid var(--accent);
    padding:7px 12px; border-radius:8px; margin:8px 0; }
  .row.ai { border-left:3px solid #33333e; padding:7px 12px; border-radius:8px; margin:8px 0; }
  .pref { font-family:ui-monospace,Consolas,monospace; font-size:12px; color:var(--dim); }
  .row.ok { color:var(--ok); } .row.warn { color:var(--warn); } .row.err { color:var(--err); }
  .row.dim { color:var(--dim); font-size:13px; }
  .mdcode { background:#17171c; border:1px solid var(--line); border-radius:8px; padding:10px 12px;
    margin:6px 0; overflow-x:auto; white-space:pre; font:13px ui-monospace,Consolas,monospace; }
  .mdh { font-weight:600; margin:10px 0 2px; }
  .row ul, .row ol { margin:2px 0; padding-left:22px; }
  .row code { background:#17171c; border:1px solid var(--line); padding:0 4px; border-radius:4px;
    font:12px ui-monospace,Consolas,monospace; }

  .banner { display:none; max-width:860px; margin:0 auto 8px; padding:10px 14px;
    background:#2a2417; border:1px solid #5c4d22; border-radius:var(--radius); }
  #approvalText { color:var(--warn); }
  .banner button { background:var(--panel); color:var(--text); border:1px solid var(--line);
    border-radius:8px; font:inherit; font-size:12px; padding:3px 12px; cursor:pointer; margin-left:6px; }
  .banner button:hover { border-color:var(--accent); }

  #f { display:flex; gap:8px; max-width:860px; margin:0 auto; width:calc(100% - 48px); padding-bottom:4px; }
  #in { flex:1; background:var(--panel); border:1px solid var(--line); border-radius:12px;
    color:var(--text); font:inherit; padding:11px 14px; outline:none; }
  #in:focus { border-color:var(--accent); }
  #send { background:var(--accent2); color:#fff; border:none; border-radius:12px; font:inherit;
    padding:0 20px; cursor:pointer; }
  #send:hover { background:var(--accent); }
  .hint { max-width:860px; margin:0 auto; width:calc(100% - 48px); padding:4px 4px 12px;
    color:var(--dim); font-size:11px; text-align:center; }
  .foot { padding:8px 10px 10px 14px; font-size:11px; color:var(--dim);
    border-top:1px solid var(--line); display:flex; align-items:center; gap:8px; flex:none; }
  .foot #footText { overflow:hidden; text-overflow:ellipsis; white-space:nowrap; flex:1; }
  #gearBtn { background:none; border:none; color:var(--dim); font-size:15px; cursor:pointer; flex:none; }
  #gearBtn:hover { color:var(--accent); }

  /* ── settings modal ── */
  #modalWrap { display:none; position:fixed; inset:0; background:rgba(0,0,0,.55); z-index:50;
    align-items:center; justify-content:center; }
  #modalWrap.open { display:flex; }
  #modal { width:680px; max-width:calc(100vw - 40px); max-height:calc(100vh - 60px); overflow-y:auto;
    background:var(--side); border:1px solid var(--line); border-radius:14px; padding:18px 20px; }
  .mhead { display:flex; align-items:center; margin-bottom:10px; }
  .mhead b { font-size:15px; }
  .mhead button { margin-left:auto; background:none; border:none; color:var(--dim); font-size:16px; cursor:pointer; }
  .mtabs { display:flex; gap:4px; margin-bottom:12px; }
  .mtab { background:none; border:1px solid var(--line); border-radius:8px; color:var(--dim);
    font:inherit; font-size:12px; padding:4px 12px; cursor:pointer; }
  .mtab.active { color:var(--accent); border-color:var(--accent); }
  .mpane { display:none; } .mpane.active { display:block; }
  .mrow { display:flex; align-items:center; gap:10px; padding:7px 0; border-bottom:1px solid var(--line); font-size:13px; }
  .mrow:last-child { border-bottom:none; }
  .mrow .grow { flex:1; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
  .mrow .sub { color:var(--dim); font-size:11px; }
  .mbtn { background:var(--panel); color:var(--text); border:1px solid var(--line); border-radius:8px;
    font:inherit; font-size:12px; padding:4px 12px; cursor:pointer; }
  .mbtn:hover { border-color:var(--accent); }
  .mbtn.danger:hover { border-color:var(--err); color:var(--err); }
  .mbtn.primary { background:var(--accent2); color:#fff; border:none; padding:6px 16px; }
  .minput { background:var(--panel); border:1px solid var(--line); border-radius:8px; color:var(--text);
    font:inherit; font-size:13px; padding:6px 10px; outline:none; }
  .minput:focus { border-color:var(--accent); }
  select.minput { padding:5px 8px; }
  .mnote { color:var(--dim); font-size:11px; margin-top:8px; min-height:14px; }
  .toggle { appearance:none; width:34px; height:18px; border-radius:10px; background:var(--panel);
    border:1px solid var(--line); position:relative; cursor:pointer; flex:none; }
  .toggle:checked { background:var(--accent2); border-color:var(--accent2); }
  .toggle::after { content:''; position:absolute; top:2px; left:2px; width:12px; height:12px;
    border-radius:50%; background:var(--dim); transition:left .15s; }
  .toggle:checked::after { left:18px; background:#fff; }
</style>
</head>
<body>
<div id="app">
  <aside id="side">
    <div class="brand"><span class="dot"></span>omni<span class="chip" id="modelChip">…</span></div>
    <button id="gearTop" class="sideitem">⚙ settings</button>
    <div id="sideScroll">
    <div class="sect">projects</div>
    <div id="projList"></div>
    <div class="sect">sessions</div>
    <div id="openList"></div>
    <button id="newBtn" class="sidebtn">+ new session</button>
    <div class="sect">recent</div>
    <div id="recentList"></div>
    <div class="sect">tools</div>
    <div id="toolsList" class="toolscroll"></div>
    <div class="sect">mcp servers</div>
    <div id="mcpList"></div>
    </div>
    <div class="foot" id="sideFoot"><span id="footText">omni</span><button id="gearBtn" title="settings">⚙</button></div>
  </aside>
  <main id="main">
    <div id="topbar">
      <span id="hdr">omni — connecting…</span>
      <select id="modelSel" title="switch model (saved presets)"></select>
      <button id="viewBoard" class="viewbtn" title="kanban board">board</button>
      <button id="viewChat" class="viewbtn active" title="chat">chat</button>
      <span class="meterwrap"><span id="meter"></span></span>
      <span id="tokrate"></span>
    </div>
    <div id="boardPane"></div>
    <div id="log"></div>
    <div class="banner" id="approval">
      <span id="approvalText"></span>
      <button onclick="respond('allow_once', banner.dataset.sid)">once</button>
      <button onclick="respond('allow_session', banner.dataset.sid)">session</button>
      <button onclick="respond('deny', banner.dataset.sid)">deny</button>
    </div>
    <form id="f"><input id="in" autocomplete="off" placeholder="Type a task, Enter to run"><button id="send">run</button></form>
    <div class="hint">enter to run · ↑/↓ input history · approvals appear above the composer</div>
  </main>
</div>
<div id="modalWrap"><div id="modal">
  <div class="mhead"><b>Settings</b><button onclick="closeSettings()">✕</button></div>
  <div class="mtabs">
    <button class="mtab active" data-t="general">Model</button>
    <button class="mtab" data-t="projects">Projects</button>
    <button class="mtab" data-t="mcp">MCP</button>
    <button class="mtab" data-t="safety">Safety</button>
  </div>
  <div class="mpane active" data-p="general" id="paneGeneral"></div>
  <div class="mpane" data-p="projects" id="paneProjects"></div>
  <div class="mpane" data-p="mcp" id="paneMCP"></div>
  <div class="mpane" data-p="safety" id="paneSafety"></div>
  <div class="mnote" id="mnote"></div>
</div></div>
<script>window.__OMNI_TOOLS__ = __OMNI_TOOLS_JSON__;</script>
<script>
// server-injected catalog for the sidebar (see ipc/http.go renderIndex)
const CATALOG = window.__OMNI_TOOLS__ || {tools: [], mcp: []};
const hdr = document.getElementById('hdr'), modelChip = document.getElementById('modelChip'),
      meter = document.getElementById('meter'), tokrate = document.getElementById('tokrate'),
      banner = document.getElementById('approval'), bannerText = document.getElementById('approvalText'),
      form = document.getElementById('f'), input = document.getElementById('in'),
      modelSel = document.getElementById('modelSel'),
      openList = document.getElementById('openList'), recentList = document.getElementById('recentList'),
      toolsList = document.getElementById('toolsList'), mcpList = document.getElementById('mcpList'),
      projList = document.getElementById('projList'),
      sideFoot = document.getElementById('sideFoot'), footText = document.getElementById('footText'),
      gearTop = document.getElementById('gearTop');
let nextId = 1, hdrBase = 'omni';

// ── per-session views (multi-session GUI, v1.1) ─────────────────────────
// Each open session owns a hidden log div and its own input history; the
// sidebar lists them. Notifications carry sessionId and route themselves.
const views = {};            // sid → {el, streamEl, inputHistory, historyPos}
let activeSid = null;

function viewOf(sid) {
  if (!views[sid]) {
    const el = document.createElement('div');
    el.className = 'logview';
    document.getElementById('log').appendChild(el);
    views[sid] = {el, streamEl: null, inputHistory: [], historyPos: -1};
  }
  return views[sid];
}

function renderSidebar() {
  // open sessions
  openList.innerHTML = '';
  for (const sid of Object.keys(views)) {
    const b = document.createElement('button');
    b.className = 'sideitem' + (sid === activeSid ? ' active' : '');
    b.textContent = sid.slice(0, 13);
    b.onclick = () => switchSession(sid);
    openList.appendChild(b);
  }
  // projects/workspaces
  projList.innerHTML = '';
  for (const pr of (CATALOG.projects || [])) {
    const b = document.createElement('button');
    b.className = 'sideitem' + (pr.active ? ' active' : '');
    b.textContent = pr.name;
    if (pr.active) {
      const badge = document.createElement('span');
      badge.id = 'reviewBadge';
      badge.className = 'badge m';
      badge.style.marginLeft = '6px';
      b.appendChild(badge);
    }
    b.title = pr.path;
    b.onclick = async () => {
      if (pr.active) return;
      b.textContent = pr.name + ' …';
      try {
        await rpc('workspace.switch', {name: pr.name});
        row('▸', 'switched to workspace ' + pr.name + ' (' + pr.path + ')', 'dim');
        await renderRecent(); // session lists are per-workspace
        renderSidebar();      // active highlight
      } catch (e) {
        b.textContent = pr.name;
        row('▸', 'workspace switch failed: ' + e.message, 'err');
      }
    };
    projList.appendChild(b);
  }
  // tools
  toolsList.innerHTML = '';
  for (const t of CATALOG.tools) {
    const d = document.createElement('div');
    d.className = 'toolrow';
    const n = document.createElement('span'); n.className = 'tname'; n.textContent = t.name; n.title = t.description || t.name;
    const b = document.createElement('span');
    b.className = 'badge' + (t.perm === 'readonly' ? ' r' : (t.perm === 'mcp' ? ' m' : ''));
    b.textContent = t.perm === 'readonly' ? 'ro' : (t.perm === 'mcp' ? 'mcp' : 'ask');
    d.appendChild(n); d.appendChild(b); toolsList.appendChild(d);
  }
  // mcp servers
  mcpList.innerHTML = '';
  for (const s of CATALOG.mcp) {
    const d = document.createElement('div');
    d.className = 'toolrow';
    const n = document.createElement('span'); n.className = 'tname'; n.textContent = s.name;
    const b = document.createElement('span'); b.className = 'badge';
    b.textContent = s.tools + ' tools' + (s.sampling ? ' · sampling' : '');
    d.appendChild(n); d.appendChild(b); mcpList.appendChild(d);
  }
  if (!CATALOG.mcp.length) {
    const d = document.createElement('div'); d.className = 'toolrow';
    d.innerHTML = '<span class="tname" style="color:var(--dim)">none configured</span>';
    mcpList.appendChild(d);
  }
}

async function renderRecent() {
  try {
    const sessions = (await rpc('session.list', {})).sessions || [];
    recentList.innerHTML = '';
    for (const s of sessions.slice(0, 12)) {
      const b = document.createElement('button');
      b.className = 'sideitem';
      b.textContent = s.id.slice(0, 10);
      const sub = document.createElement('span'); sub.className = 'sub';
      sub.textContent = (s.firstTask || '').slice(0, 16);
      b.appendChild(sub);
      b.onclick = () => switchSession(s.id);
      recentList.appendChild(b);
    }
  } catch {}
}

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

function row(prefix, text, cls, sid) {
  if (sid === undefined) sid = activeSid;
  const v = viewOf(sid);
  const d = document.createElement('div'); d.className = 'row';
  // turn speaker into visual identity: your words are accent-tinted,
  // omni's are neutral with a border (readability, v1.1)
  const who = prefix.trim();
  if (who === 'you') d.className += ' you';
  else if (who === 'omni') d.className += ' ai';
  const p = document.createElement('span'); p.className = 'pref'; p.textContent = prefix.padStart(9) + ' ';
  const t = document.createElement('span'); if (cls) t.className = cls;
  // assistant text renders as markdown; everything else stays plain
  if (who === 'omni' && !cls) t.innerHTML = mdToHtml(text);
  else t.textContent = text;
  d.appendChild(p); d.appendChild(t); v.el.appendChild(d);
  if (sid === activeSid) scrollBottom(v);
}
function stream(text, sid) {
  if (sid === undefined) sid = activeSid;
  const v = viewOf(sid);
  if (!v.streamEl) {
    const d = document.createElement('div'); d.className = 'row ai';
    const p = document.createElement('span'); p.className = 'pref'; p.textContent = '     omni ';
    const t = document.createElement('span'); t.textContent = text;
    d.appendChild(p); d.appendChild(t); v.el.appendChild(d);
    v.streamEl = t;
  } else { v.streamEl.textContent += text; }
  if (sid === activeSid) scrollBottom(v);
}
function closeStream(sid) {
  if (sid === undefined) sid = activeSid;
  const v = viewOf(sid);
  v.streamEl = null;
  v.el.appendChild(document.createElement('div'));
  if (sid === activeSid) scrollBottom(v);
}
function scrollBottom(v) {
  const logEl = document.getElementById('log');
  logEl.scrollTop = logEl.scrollHeight;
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
    case 'board.updated':
      if (boardPane.className === 'active') renderBoard();
      refreshBoardBadges(); // review badge + toast on transitions
      break;
    case 'turn.complete':
      closeStream(sid);
      const cls = p.reason === 'done' ? 'ok' : (p.reason === 'interrupted' ? 'warn' : (p.error ? 'err' : 'warn'));
      row('▸', 'turn ' + p.reason + (p.error ? ': ' + p.error : '') + ' · ' + (p.durationMs || 0) + 'ms · tokens ' + (p.tokensIn || 0) + '/' + (p.tokensOut || 0), cls, sid);
      renderRecent();
      if (boardPane.className === 'active') renderBoard(); // workers move cards
      if (p.reason === 'error' && sid !== activeSid) toast('omni: worker error', 'session ' + (sid || '').slice(0, 8) + ': ' + (p.error || '').slice(0, 120));
      break;
    case 'usage':
      if (sid && sid !== activeSid) break; // telemetry belongs to the visible tab
      meter.style.width = p.windowTokens > 0 ? Math.min(100, p.contextTokens / p.windowTokens * 100) + '%' : '0';
      tokrate.textContent = (p.tokPerSec || 0).toFixed(1) + ' tok/s';
      break;
  }
}
function firstLine(s) { return s.split('\n')[0].slice(0, 100); }

const es = new EventSource('/events');
es.onmessage = e => { try { handleNotif(JSON.parse(e.data)); } catch {} };
es.onerror = () => { hdr.textContent = 'omni — event stream lost (reconnecting…)'; };

// boot: the GUI NEVER has a null session — reload auto-resumes the most
// recent one (reload-and-continue is the default), or creates one. More
// sessions open as sidebar entries on demand.
async function boot() {
  try {
    const init = await rpc('initialize', {protocol: 1, client: 'web-gui'});
    hdrBase = init.model || 'omni';
    modelChip.textContent = hdrBase;
    // write into the inner span — writing textContent to the outer footer
    // element would wipe the gear button inside it (the bug that hid
    // settings for a day; see TestGUIShellMarkup)
    footText.textContent = 'omni v' + (init.version || '?') + ' @ ' + (init.baseUrl || '').replace(/^https?:\/\//, '');
    renderSidebar();
    renderRecent();
    refreshModelSel();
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
  renderSidebar();
  hdr.textContent = 'session ' + id.slice(0, 8);
  banner.style.display = 'none';
}

document.getElementById('newBtn').onclick = () => newSession();

async function newSession() {
  try {
    const res = await rpc('session.new', {});
    viewOf(res.sessionId);
    await switchSession(res.sessionId);
    row('▸', 'new session ' + res.sessionId, 'dim', res.sessionId);
    renderRecent();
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

// ── settings modal (v1.1) ───────────────────────────────────────────────
let S = null; // current snapshot
document.getElementById('gearBtn').onclick = openSettings;
gearTop.onclick = openSettings;

async function openSettings() {
  try {
    S = await rpc('settings.get', {});
    renderSettings();
    document.getElementById('modalWrap').classList.add('open');
  } catch (e) { row('▸', 'settings failed: ' + e.message, 'err'); }
}
function closeSettings() { document.getElementById('modalWrap').classList.remove('open'); }

document.querySelectorAll('.mtab').forEach(b => b.onclick = () => {
  document.querySelectorAll('.mtab').forEach(x => x.classList.remove('active'));
  document.querySelectorAll('.mpane').forEach(x => x.classList.remove('active'));
  b.classList.add('active');
  document.querySelector('.mpane[data-p="' + b.dataset.t + '"]').classList.add('active');
});
function note(msg) { document.getElementById('mnote').textContent = msg || ''; }
function el(tag, cls, text) {
  const d = document.createElement(tag); if (cls) d.className = cls; if (text !== undefined) d.textContent = text; return d;
}

function renderSettings() {
  renderGeneral(); renderProjects(); renderMCP(); renderSafety();
}

function renderGeneral() {
  const p = document.getElementById('paneGeneral'); p.innerHTML = '';
  // ── saved model presets (switch between endpoints/models) ──
  p.appendChild(el('div', 'mdh', 'Saved models'));
  for (const pr of (S.profiles || [])) {
    const r = el('div', 'mrow');
    const nm = el('span', 'grow'); nm.textContent = pr.name + (pr.active ? '  ✓' : '');
    const sub = el('span', 'sub'); sub.textContent = pr.model + ' @ ' + pr.baseUrl + (pr.apiKeySet ? ' · key set' : '');
    nm.appendChild(document.createElement('br')); nm.appendChild(sub);
    r.appendChild(nm);
    if (!pr.active) {
      const use = el('button', 'mbtn', 'use');
      use.onclick = async () => {
        note('switching to ' + pr.name + '…');
        try {
          const res = await rpc('settings.useModelProfile', {name: pr.name});
          note(res.note || 'switched'); S = await rpc('settings.get', {});
          renderSettings(); refreshModelSel();
          modelChip.textContent = S.model;
          row('▸', 'model switched to ' + pr.name + ' (' + S.model + ' @ ' + S.baseUrl + ')', 'dim');
        } catch (e) { note('failed: ' + e.message); }
      };
      r.appendChild(use);
    } else {
      r.appendChild(el('span', 'badge m', 'active'));
    }
    const rm = el('button', 'mbtn danger', 'remove');
    rm.onclick = async () => {
      try { await rpc('settings.removeModelProfile', {name: pr.name}); await openSettingsRefresh(); refreshModelSel(); }
      catch (e) { note('failed: ' + e.message); }
    };
    r.appendChild(rm);
    p.appendChild(r);
  }
  const addp = el('div', 'mrow');
  const pn = el('input', 'minput'); pn.placeholder = 'name'; pn.style.width = '110px';
  const pb = el('select', 'minput');
  for (const [val, label] of [['openai', 'openai-dialect'], ['ollama', 'ollama']]) {
    const o = el('option', null, label); o.value = val; pb.appendChild(o);
  }
  const pu = el('input', 'minput'); pu.placeholder = 'base url'; pu.style.width = '190px';
  const pm = el('input', 'minput'); pm.placeholder = 'model id'; pm.style.width = '150px';
  const pk = el('input', 'minput'); pk.placeholder = 'api key (optional)'; pk.type = 'password'; pk.style.width = '120px';
  const pbtn = el('button', 'mbtn primary', 'save');
  pbtn.onclick = async () => {
    note('saving…');
    try {
      const res = await rpc('settings.addModelProfile', {name: pn.value, backend: pb.value, baseUrl: pu.value, model: pm.value, apiKey: pk.value});
      note(res.note || 'saved'); pk.value = ''; await openSettingsRefresh(); refreshModelSel();
    } catch (e) { note('failed: ' + e.message); }
  };
  addp.appendChild(pn); addp.appendChild(pb); addp.appendChild(pu); addp.appendChild(pm); addp.appendChild(pk); addp.appendChild(pbtn);
  p.appendChild(addp);
  p.appendChild(el('div', 'mdh', 'Quick switch on ' + S.baseUrl));
  const r1 = el('div', 'mrow');
  r1.appendChild(el('span', null, 'Model'));
  const sel = el('select', 'minput'); sel.style.flex = '1';
  const models = S.models && S.models.length ? S.models : [S.model];
  for (const m of models) {
    const o = el('option', null, m); o.value = m; if (m === S.model) o.selected = true; sel.appendChild(o);
  }
  r1.appendChild(sel); p.appendChild(r1);
  const r2 = el('div', 'mrow');
  r2.appendChild(el('span', null, 'Base URL'));
  const url = el('input', 'minput'); url.style.flex = '1'; url.value = S.baseUrl;
  r2.appendChild(url); p.appendChild(r2);
  const r3 = el('div', 'mrow');
  r3.appendChild(el('span', 'sub', (S.models ? S.models.length : 0) + ' models discovered from the endpoint' + (S.apiKeySet ? ' · API key set' : ' · no API key')));
  const apply = el('button', 'mbtn primary', 'apply');
  apply.onclick = async () => {
    note('applying…');
    try {
      const res = await rpc('settings.setModels', {baseUrl: url.value.trim(), model: sel.value});
      S.baseUrl = url.value.trim(); S.model = sel.value;
      modelChip.textContent = S.model;
      note(res.note || 'applied');
      row('▸', 'model switched to ' + S.model + ' @ ' + S.baseUrl, 'dim');
    } catch (e) { note('failed: ' + e.message); }
  };
  r3.appendChild(apply); p.appendChild(r3);
  if (!S.models || !S.models.length) {
    p.appendChild(el('div', 'mnote', 'model discovery returned nothing — saved profiles and typed switches still work'));
  }
}

// refreshModelSel fills the topbar dropdown with saved presets (current
// endpoint+model appears as the active entry even with no profile saved).
async function refreshModelSel() {
  try {
    S = await rpc('settings.get', {});
    modelSel.innerHTML = '';
    const cur = el('option', null, S.model + ' (current)'); cur.value = '__current__'; modelSel.appendChild(cur);
    for (const pr of (S.profiles || [])) {
      if (pr.active) continue;
      const o = el('option', null, pr.name); o.value = pr.name; modelSel.appendChild(o);
    }
    modelSel.style.display = (S.profiles && S.profiles.some(pr => !pr.active)) ? '' : 'none';
  } catch {}
}
modelSel.onchange = async () => {
  const name = modelSel.value;
  if (name === '__current__') return;
  row('▸', 'switching model to ' + name + '…', 'dim');
  try {
    const res = await rpc('settings.useModelProfile', {name});
    row('▸', res.note || 'switched', 'dim');
    S = await rpc('settings.get', {});
    modelChip.textContent = S.model;
    await refreshModelSel();
  } catch (e) {
    row('▸', 'model switch failed: ' + e.message, 'err');
    await refreshModelSel(); // revert the dropdown
  }
};

function renderProjects() {
  const p = document.getElementById('paneProjects'); p.innerHTML = '';
  for (const pr of S.projects) {
    const r = el('div', 'mrow');
    const name = el('span', 'grow'); name.textContent = pr.name;
    const sub = el('span', 'sub'); sub.textContent = pr.path; name.appendChild(document.createElement('br')); name.appendChild(sub);
    r.appendChild(name);
    if (pr.name !== 'default') {
      if (pr.active) r.appendChild(el('span', 'badge m', 'active'));
      const rm = el('button', 'mbtn danger', 'remove');
      rm.onclick = async () => {
        try {
          const res = await rpc('settings.removeProject', {name: pr.name});
          note(res.note || 'removed'); await openSettingsRefresh(); renderSidebar();
        } catch (e) { note('failed: ' + e.message); }
      };
      r.appendChild(rm);
    } else {
      r.appendChild(el('span', 'badge', 'default'));
    }
    p.appendChild(r);
  }
  const add = el('div', 'mrow');
  const n = el('input', 'minput'); n.placeholder = 'name'; n.style.width = '130px';
  const pa = el('input', 'minput'); pa.placeholder = 'absolute path to an existing directory'; pa.style.flex = '1';
  const btn = el('button', 'mbtn primary', 'add project');
  btn.onclick = async () => {
    note('adding…');
    try {
      const res = await rpc('settings.addProject', {name: n.value, path: pa.value});
      note(res.note || 'added'); await openSettingsRefresh(); renderSidebar();
    } catch (e) { note('failed: ' + e.message); }
  };
  add.appendChild(n); add.appendChild(pa); add.appendChild(btn); p.appendChild(add);
}

function renderMCP() {
  const p = document.getElementById('paneMCP'); p.innerHTML = '';
  if (!S.mcp.length) { p.appendChild(el('div', 'mrow', 'no MCP servers configured (add them in config.json)')); return; }
  for (const s of S.mcp) {
    const r = el('div', 'mrow');
    const nm = el('span', 'grow'); nm.textContent = s.name;
    const sub = el('span', 'sub'); sub.textContent = s.command + ' · ' + s.tools + ' tool(s)';
    nm.appendChild(document.createElement('br')); nm.appendChild(sub);
    r.appendChild(nm);
    r.appendChild(el('span', 'sub', 'sampling'));
    const t = el('input', 'toggle'); t.type = 'checkbox'; t.checked = s.sampling;
    t.onchange = async () => {
      try {
        const res = await rpc('settings.setMcpSampling', {name: s.name, on: t.checked});
        note(res.note || 'saved'); s.sampling = t.checked;
      } catch (e) { note('failed: ' + e.message); t.checked = !t.checked; }
    };
    r.appendChild(t); p.appendChild(r);
  }
}

function renderSafety() {
  const p = document.getElementById('paneSafety'); p.innerHTML = '';
  const rows = [
    ['process sandbox (command trees die with their command)', S.sandbox],
    ['pre-approved read-only commands', S.allowReadonly],
    ['review file edits via approval flow', S.reviewEdits],
  ];
  for (const [label, on] of rows) {
    const r = el('div', 'mrow');
    r.appendChild(el('span', 'grow', label));
    const t = el('input', 'toggle'); t.type = 'checkbox'; t.checked = on;
    t.disabled = true; t.title = 'edit in config.json (safety section)';
    r.appendChild(t); p.appendChild(r);
  }
  p.appendChild(el('div', 'mnote', 'safety toggles are read-only here by design — they belong in the reviewed config file'));
}

async function openSettingsRefresh() {
  S = await rpc('settings.get', {});
  renderSettings(); note('');
}

// ── kanban board pane (v1.1 multi-agent) ────────────────────────────────
const boardPane = document.getElementById('boardPane'),
      viewBoard = document.getElementById('viewBoard'), viewChat = document.getElementById('viewChat');
const COLS = ['backlog', 'todo', 'in-progress', 'review', 'done'];

viewBoard.onclick = () => setPane('board');
viewChat.onclick = () => setPane('chat');
function setPane(p) {
  const boardMode = p === 'board';
  boardPane.className = boardMode ? 'active' : '';
  document.getElementById('log').style.display = boardMode ? 'none' : '';
  document.getElementById('f').style.display = boardMode ? 'none' : '';
  document.querySelector('.hint').style.display = boardMode ? 'none' : '';
  viewBoard.className = 'viewbtn' + (boardMode ? ' active' : '');
  viewChat.className = 'viewbtn' + (!boardMode ? ' active' : '');
  if (boardMode) renderBoard();
}

async function renderBoard() {
  try {
    const snap = await rpc('board.get', {});
    refreshBoardBadges(snap);
    boardPane.innerHTML = '';
    for (const col of COLS) {
      const colEl = el('div', 'bcol');
      colEl.appendChild(el('h4', null, col));
      if (col === 'todo') {
        const add = el('div', 'badd');
        const inp = el('input'); inp.placeholder = 'new card…';
        inp.onkeydown = async ev => {
          if (ev.key !== 'Enter' || !inp.value.trim()) return;
          await rpc('board.add', {title: inp.value.trim(), column: 'todo'});
          renderBoard();
        };
        add.appendChild(inp); colEl.appendChild(add);
      }
      for (const c of snap.cards.filter(x => x.column === col)) {
        const card = el('div', 'bcard');
        card.appendChild(el('div', 't', c.title));
        const m = el('div', 'm');
        m.appendChild(el('span', null, c.id));
        if (c.agent) m.appendChild(el('span', null, '· ' + c.agent));
        if (c.session) {
          const open = el('a', null, 'open');
          open.onclick = () => { setPane('chat'); switchSession(c.session); };
          m.appendChild(open);
        }
        const mv = el('select');
        for (const cc of COLS) { const o = el('option', null, cc); o.value = cc; if (cc === col) o.selected = true; mv.appendChild(o); }
        mv.onchange = async () => { await rpc('board.move', {id: c.id, column: mv.value}); renderBoard(); };
        m.appendChild(mv);
        if ((col === 'backlog' || col === 'todo') && !c.agent) {
          const w = el('button', null, '▶ worker');
          w.title = 'spawn a worker agent on this card';
          w.onclick = async () => {
            w.textContent = 'starting…';
            try {
              const res = await rpc('agent.start', {cardId: c.id});
              row('▸', 'worker started on ' + c.id + ' — session ' + res.sessionId, 'dim');
              renderBoard();
            } catch (e) { w.textContent = '▶ worker'; row('▸', 'worker failed: ' + e.message, 'err'); }
          };
          m.appendChild(w);
        }
        card.appendChild(m);
        colEl.appendChild(card);
      }
      boardPane.appendChild(colEl);
    }
  } catch (e) { boardPane.innerHTML = ''; boardPane.appendChild(el('div', 'mnote', 'board unavailable: ' + e.message)); }
}

// ── board notifications + review badge (v1.1 Tier-A) ────────────────────
// Unattended workers are only useful if you hear about it: a desktop toast
// (Notification API, graceful when denied) fires when a card REACHES
// review, and the projects section shows a badge with the review count.
let lastReviewIds = {}; // cards seen in review last refresh
let toastAsked = false;

function toast(title, body) {
  if (!('Notification' in window)) return;
  if (Notification.permission === 'granted') {
    try { new Notification(title, {body}); } catch {}
  } else if (!toastAsked && Notification.permission !== 'denied') {
    toastAsked = true;
    Notification.requestPermission(); // best-effort; a later event will toast
  }
}

async function refreshBoardBadges(pre) {
  try {
    const snap = pre || await rpc('board.get', {});
    const inReview = snap.cards.filter(c => c.column === 'review');
    const badgeEl = document.getElementById('reviewBadge');
    if (badgeEl) badgeEl.textContent = inReview.length || '';
    // toast only on NEW arrivals (not on first paint of a reload)
    if (Object.keys(lastReviewIds).length) {
      for (const c of inReview) {
        if (!lastReviewIds[c.id]) toast('omni: card ready for review', c.id + ' — ' + c.title);
      }
    }
    lastReviewIds = {};
    for (const c of inReview) lastReviewIds[c.id] = true;
    // worker errors arrive as turn.complete reason=error (handled there)
  } catch {}
}
</script>
</body>
</html>
`
