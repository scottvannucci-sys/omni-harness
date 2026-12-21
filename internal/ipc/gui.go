package ipc

// Embedded web GUI (served by `omni serve --http`): production-grade app
// shell. Sidebar is focused on navigation (projects, sessions, recent);
// tools and MCP servers live in the settings modal where they are
// actionable; chat is bubble-styled; the composer is multiline. Everything
// remains one hand-rolled HTML/CSS/JS page embedded in the binary: no
// assets on disk, no dependencies, no build step (DECISIONS #36). The
// __OMNI_TOOLS_JSON__ placeholder is replaced at serve time with the
// tool/MCP catalog.

const indexHTML = `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta name="theme-color" content="#111114">
<title>omni</title>
<style>
  :root {
    --bg:#111114; --side:#17171b; --panel:#1f1f25; --panel2:#26262d;
    --line:#2b2b33; --line2:#363640;
    --text:#eaeaee; --dim:#a6a6b0; --faint:#8b8b96;
    --accent:#7c8cff; --accent2:#5a6bd8; --accent-soft:rgba(124,140,255,.10);
    --ok:#58d38c; --warn:#e8b45a; --err:#e86a6a; --radius:10px;
  }
  * { box-sizing:border-box; }
  button, select, a, input, textarea { -webkit-tap-highlight-color:transparent; }
  button:focus-visible, select:focus-visible, a:focus-visible, input:focus-visible, textarea:focus-visible, [tabindex]:focus-visible {
    outline:2px solid var(--accent) !important; outline-offset:2px;
  }
  html, body { margin:0; height:100%; background:var(--bg); color:var(--text);
    font:14px/1.55 system-ui,-apple-system,'Segoe UI',Roboto,sans-serif; }
  ::-webkit-scrollbar { width:10px; height:10px; }
  ::-webkit-scrollbar-thumb { background:var(--panel2); border-radius:6px; border:2px solid var(--bg); }
  ::-webkit-scrollbar-thumb:hover { background:var(--line2); }
  #app { display:flex; height:100vh; }
  .sr-only { position:absolute; width:1px; height:1px; padding:0; margin:-1px; overflow:hidden; clip:rect(0,0,0,0); white-space:nowrap; border:0; }
  #sideBackdrop { display:none; }
  #menuBtn { display:none; }

  /* ── sidebar ── */
  #side { width:248px; min-width:248px; background:var(--side); border-right:1px solid var(--line);
    display:flex; flex-direction:column; overflow:hidden; }
  #sideScroll { flex:1; overflow-y:auto; min-height:0; }
  .brand { display:flex; align-items:center; gap:9px; padding:16px 16px 12px; font-weight:650; font-size:15px;
    letter-spacing:.01em; }
  .brand .dot { width:9px; height:9px; border-radius:50%; background:var(--accent);
    box-shadow:0 0 10px var(--accent); flex:none; }
  .chip { margin-left:auto; font-size:11px; color:var(--dim); background:var(--panel);
    border:1px solid var(--line); border-radius:20px; padding:2px 9px; max-width:118px;
    overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
  .sect { padding:14px 16px 4px; font-size:10px; letter-spacing:.14em; text-transform:uppercase;
    color:var(--faint); }
  .sideitem { display:flex; align-items:center; width:calc(100% - 16px); margin:1px 8px; padding:6px 11px;
    background:none; border:none; border-radius:8px; color:var(--text); font:inherit; font-size:13px;
    cursor:pointer; white-space:nowrap; overflow:hidden; text-overflow:ellipsis;
    transition:background .12s, color .12s; }
  .sideitem:hover { background:var(--panel); }
  .sideitem.active { background:var(--panel); color:var(--accent); box-shadow:inset 2px 0 0 var(--accent); }
  .sideitem .sub { color:var(--faint); font-size:11px; margin-left:7px; overflow:hidden;
    text-overflow:ellipsis; }
  .sideitem .mateState { margin-left:auto; flex:none; }
  .mateDot { width:7px; height:7px; border-radius:50%; background:var(--faint); margin-right:6px; flex:none; }
  .mateDot.running { background:var(--ok); animation:pulse 1.1s ease-in-out infinite; }
  #spawnRow { display:flex; gap:6px; margin:0 8px 4px; }
  #spawnRow input { flex:1; background:var(--panel); border:1px solid var(--line); border-radius:8px;
    color:var(--text); font:inherit; font-size:12px; padding:4px 8px; outline:none; min-width:0; }
  .sideitem #reviewBadge { margin-left:auto; }
  .sidebtn { display:block; width:calc(100% - 16px); margin:5px 8px; padding:6px 11px; text-align:left;
    background:none; border:1px dashed var(--line2); border-radius:8px; color:var(--dim);
    font:inherit; font-size:13px; cursor:pointer; transition:color .12s, border-color .12s; }
  .sidebtn:hover { color:var(--accent); border-color:var(--accent); }
  [hidden] { display:none !important; }
  .sidebtn.projbtn { border-style:solid; border-color:var(--line); margin-top:3px; }
  .project-add { display:flex; flex-direction:column; gap:6px; margin:4px 8px 5px; padding:8px;
    background:var(--panel); border:1px solid var(--line); border-radius:8px; }
  .side-input { width:100%; min-width:0; background:var(--side); border:1px solid var(--line); border-radius:7px;
    color:var(--text); font:inherit; font-size:12px; padding:6px 8px; outline:none; }
  .side-input::placeholder { color:var(--faint); }
  .side-input:focus { border-color:var(--accent); }
  .project-add-actions { display:flex; gap:6px; }
  .project-add-actions .mbtn { font-size:11.5px; padding:4px 10px; }
  .project-add-actions .mbtn.primary { margin-right:auto; }
  .project-err { color:var(--err); font-size:11px; line-height:1.4; }
  .project-err:empty { display:none; }
  .project-feedback { color:var(--dim); font-size:11px; line-height:1.4; padding:0 16px; }
  .project-feedback:empty { display:none; }
  .project-feedback.err { color:var(--err); }
  .badge[hidden] { display:none !important; }
  details.recentblock { margin-top:2px; }
  details.recentblock summary { list-style:none; cursor:pointer; }
  details.recentblock summary::-webkit-details-marker { display:none; }
  .foot { padding:10px 14px; font-size:11px; color:var(--faint); border-top:1px solid var(--line);
    line-height:1.6; flex:none; }
  .foot b { color:var(--dim); font-weight:600; }
  #gearTop { color:var(--text); margin:2px 8px 4px; width:calc(100% - 16px); }
  #gearTop:hover { color:var(--accent); }

  /* ── main column ── */
  #main { flex:1; display:flex; flex-direction:column; min-width:0; }
  #topbar { display:flex; align-items:center; gap:10px; padding:9px 16px;
    border-bottom:1px solid var(--line); font-size:12px; }
  #hdr { background:var(--panel); border:1px solid var(--line); border-radius:20px;
    padding:3px 12px; color:var(--dim); max-width:200px; overflow:hidden;
    text-overflow:ellipsis; white-space:nowrap; flex:none; }
  .tchip { color:var(--dim); background:var(--panel); border:1px solid var(--line);
    border-radius:20px; padding:3px 10px; white-space:nowrap; flex:none; }
  .tchip b { color:var(--text); font-weight:600; }
  .spacer { flex:1; }
  .viewbtn { background:none; border:1px solid var(--line); border-radius:8px; color:var(--dim);
    font:inherit; font-size:12px; padding:3px 11px; cursor:pointer; flex:none;
    transition:color .12s, border-color .12s; }
  .viewbtn.active { color:var(--accent); border-color:var(--accent); background:var(--accent-soft); }
  #modelSel { background:var(--panel); border:1px solid var(--line); border-radius:8px;
    color:var(--text); font:12px ui-monospace,Consolas,monospace; padding:3px 6px; cursor:pointer;
    max-width:200px; flex:none; }
  .meterwrap { width:120px; height:5px; background:var(--panel); border-radius:4px;
    overflow:hidden; flex:none; }
  #meter { display:block; height:100%; width:0; background:var(--accent); border-radius:4px;
    transition:width .4s ease; }
  #tokrate { color:var(--dim); flex:none; font-variant-numeric:tabular-nums; }

  #log { flex:1; overflow-y:auto; padding:20px 0 10px; }
  .logview { display:none; max-width:820px; margin:0 auto; padding:0 26px; }
  .logview.active { display:block; }

  /* ── chat bubbles ── */
  .row { margin:6px 0; white-space:pre-wrap; word-break:break-word; }
  .pref { font-family:ui-monospace,Consolas,monospace; font-size:12px; color:var(--faint); }
  .row.you { background:var(--accent-soft); border:1px solid rgba(124,140,255,.25);
    border-radius:14px 14px 4px 14px; padding:9px 14px; margin:10px 0 10px 25%;
    max-width:75%; margin-left:auto; }
  .row.you .pref { display:none; }
  .row.ai { border-left:2px solid var(--line2); padding:4px 0 4px 14px; margin:10px 0;
    max-width:92%; }
  .row.ai .pref { display:none; }
  .row.ok { color:var(--ok); } .row.warn { color:var(--warn); } .row.err { color:var(--err); }
  .row.dim { color:var(--dim); font-size:12.5px; }
  .row.dim .pref { color:var(--faint); }
  /* per-turn activity: one collapsible line instead of model-facing noise */
  details.act { margin:6px 0; }
  details.act summary { list-style:none; cursor:pointer; color:var(--faint); font-size:11.5px;
    font-family:ui-monospace,Consolas,monospace; padding:2px 0; user-select:none; }
  details.act summary::-webkit-details-marker { display:none; }
  details.act[open] summary { color:var(--dim); }
  details.act.working summary { color:var(--dim); }
  details.act.working summary::after { content:''; animation:dots 1.2s infinite steps(1); }
  @keyframes dots { 0% { content:''; } 25% { content:'.'; } 50% { content:'..'; } 75% { content:'...'; } }
  .actbody { color:var(--faint); font:11px ui-monospace,Consolas,monospace; padding:2px 0 4px 14px;
    white-space:pre-wrap; word-break:break-word; }
  .actbody .ok { color:var(--dim); }
  .actbody .bad { color:var(--err); }
  .sumline { color:var(--faint); font-size:11.5px; font-family:ui-monospace,Consolas,monospace; }
  #stateChip { flex:none; font-size:12px; color:var(--dim); background:var(--panel);
    border:1px solid var(--line); border-radius:20px; padding:3px 11px; display:none;
    align-items:center; gap:6px; }
  #stateChip.on { display:inline-flex; }
  #stateChip .pulse { width:7px; height:7px; border-radius:50%; background:var(--accent);
    animation:pulse 1.1s ease-in-out infinite; }
  @keyframes pulse { 0%,100% { opacity:.35; } 50% { opacity:1; } }
  .mdcodewrap { position:relative; margin:8px 0; }
  .mdlang { position:absolute; top:6px; right:8px; font:10px ui-monospace,Consolas,monospace;
    color:var(--faint); background:var(--panel); border:1px solid var(--line);
    border-radius:6px; padding:1px 7px; }
  .mdcopy { position:absolute; top:6px; right:56px; font:inherit; font-size:10px; color:var(--dim);
    background:var(--panel); border:1px solid var(--line); border-radius:6px;
    padding:2px 7px; cursor:pointer; }
  .mdcopy:hover { color:var(--accent); border-color:var(--accent); }
  .mdcode { background:#141419; border:1px solid var(--line); border-radius:10px; padding:12px 14px;
    margin:0; overflow-x:auto; white-space:pre; font:13px ui-monospace,Consolas,monospace; }
  .mdh { font-weight:650; margin:12px 0 3px; }
  .row ul, .row ol { margin:3px 0; padding-left:22px; }
  .row code { background:#141419; border:1px solid var(--line); padding:1px 5px; border-radius:5px;
    font:12px ui-monospace,Consolas,monospace; }

  .banner { display:none; max-width:820px; margin:0 auto 8px; padding:11px 14px;
    background:#2a2417; border:1px solid #5c4d22; border-radius:var(--radius); }
  #approvalText { color:var(--warn); }
  .approval-actions { display:inline-flex; gap:6px; margin-left:8px; flex-wrap:wrap; }
  .approval-hint { display:block; color:var(--dim); font-size:11px; margin-top:6px; }
  .banner button { background:var(--panel); color:var(--text); border:1px solid var(--line);
    border-radius:8px; font:inherit; font-size:12px; padding:4px 12px; cursor:pointer; margin-left:0;
    transition:border-color .12s; }
  .banner button:hover { border-color:var(--accent); }
  .banner button.deny { color:var(--err); }
  .banner button.deny:hover { border-color:var(--err); }

  /* ── composer ── */
  #f { display:flex; gap:8px; align-items:flex-end; max-width:820px; margin:0 auto;
    width:calc(100% - 52px); padding-bottom:4px; }
  #frow { display:flex; gap:8px; align-items:center; max-width:820px; margin:0 auto;
    width:calc(100% - 52px); padding-bottom:12px; }
  #frow select { background:var(--panel); border:1px solid var(--line); border-radius:8px;
    color:var(--text); font:12px ui-monospace,Consolas,monospace; padding:3px 6px; cursor:pointer; }
  #frow select:focus { border-color:var(--accent); }
  #spawnBtn { background:none; border:1px solid var(--line); border-radius:8px; color:var(--dim);
    font:inherit; font-size:12px; padding:3px 10px; cursor:pointer; transition:color .12s, border-color .12s; }
  #spawnBtn:hover { color:var(--accent); border-color:var(--accent); }
  #in { flex:1; background:var(--panel); border:1px solid var(--line); border-radius:14px;
    color:var(--text); font:inherit; font-size:14px; padding:11px 14px; outline:none;
    resize:none; min-height:44px; max-height:200px; line-height:1.45;
    transition:border-color .15s; }
  #in:focus { border-color:var(--accent); box-shadow:0 0 0 3px var(--accent-soft); }
  #send { background:var(--accent2); color:#fff; border:none; border-radius:12px; font:inherit;
    font-size:13px; padding:0 20px; height:44px; cursor:pointer; transition:background .12s; }
  #send:hover { background:var(--accent); }
  #send:disabled { opacity:.65; cursor:default; }
  #send.stop { background:#8c3f45; }
  #send.stop:hover { background:#a54850; }
  .hint { max-width:820px; margin:0 auto; width:calc(100% - 52px); padding:4px 4px 12px;
    color:var(--faint); font-size:11px; text-align:center; }
  .hint kbd { background:var(--panel); border:1px solid var(--line); border-radius:4px;
    padding:0 5px; font:10px ui-monospace,Consolas,monospace; }

  /* ── board pane ── */
  #boardPane { display:none; flex:1; overflow-x:auto; padding:16px; gap:12px; }
  #boardPane.active { display:flex; }
  .bcol { flex:1; min-width:216px; background:var(--panel); border:1px solid var(--line);
    border-radius:12px; padding:10px; display:flex; flex-direction:column; gap:7px; max-height:100%; }
  .bcol h4 { margin:0 0 2px; font-size:10px; letter-spacing:.14em; text-transform:uppercase;
    color:var(--faint); text-align:center; }
  .bcard { background:var(--side); border:1px solid var(--line); border-left-width:3px;
    border-radius:9px; padding:8px 10px; font-size:12.5px; transition:transform .12s, border-color .12s; }
  .bcard:hover { transform:translateY(-1px); border-color:var(--line2); }
  .bcard.b-backlog { border-left-color:var(--faint); }
  .bcard.b-todo { border-left-color:var(--warn); }
  .bcard.b-in-progress { border-left-color:var(--accent); }
  .bcard.b-review { border-left-color:var(--ok); }
  .bcard.b-done { border-left-color:var(--line2); opacity:.75; }
  .bcard .t { word-break:break-word; }
  .bnotes { margin-top:6px; color:var(--dim); font-size:11px; }
  .bnotes summary { cursor:pointer; color:var(--faint); font-size:10.5px; user-select:none; }
  .bnote-body { display:flex; flex-direction:column; gap:4px; margin-top:4px; }
  .bnote-item { background:var(--panel); border-left:2px solid var(--line2); border-radius:4px; padding:4px 7px;
    white-space:pre-wrap; word-break:break-word; max-height:220px; overflow:auto; }
  .board-status { display:none; max-width:820px; margin:8px auto 0; width:calc(100% - 32px); padding:8px 12px;
    border:1px solid var(--line); border-radius:8px; background:var(--panel); color:var(--dim); font-size:12px; }
  .board-status.err { color:var(--err); border-color:#6b3b3b; background:#2b1c1c; }
  .bcard .m { color:var(--dim); font-size:10.5px; margin-top:4px; display:flex; gap:6px;
    align-items:center; flex-wrap:wrap; }
  .bcard .m a { color:var(--accent); cursor:pointer; text-decoration:none; }
  .bcard .m select { background:var(--side); border:1px solid var(--line); border-radius:6px;
    color:var(--dim); font:10px ui-monospace,Consolas,monospace; }
  .bcard .m button { background:none; border:1px solid var(--line); border-radius:6px;
    color:var(--accent); font:inherit; font-size:10px; padding:2px 6px; cursor:pointer; }
  .bcard .m button:hover { border-color:var(--accent); }
  .badd { display:flex; gap:4px; margin-bottom:4px; }
  .badd input { flex:1; background:var(--side); border:1px solid var(--line); border-radius:7px;
    color:var(--text); font:inherit; font-size:12px; padding:5px 8px; outline:none; min-width:0; }
  .badd input:focus { border-color:var(--accent); }

  /* ── settings modal ── */
  #modalWrap { display:none; position:fixed; inset:0; background:rgba(0,0,0,.6); z-index:50;
    align-items:center; justify-content:center; backdrop-filter:blur(2px); }
  #modalWrap.open { display:flex; }
  #modal { width:700px; max-width:calc(100vw - 40px); max-height:calc(100vh - 60px); overflow-y:auto;
    background:var(--side); border:1px solid var(--line2); border-radius:16px; padding:20px 22px;
    box-shadow:0 20px 60px rgba(0,0,0,.5); }
  .mhead { display:flex; align-items:center; margin-bottom:12px; }
  .mhead b { font-size:15px; }
  .mhead button { margin-left:auto; background:none; border:none; color:var(--dim); font-size:16px;
    cursor:pointer; }
  .mhead button:hover { color:var(--text); }
  .mtabs { display:flex; gap:5px; margin-bottom:14px; flex-wrap:wrap; }
  .mtab { background:none; border:1px solid var(--line); border-radius:8px; color:var(--dim);
    font:inherit; font-size:12px; padding:4px 13px; cursor:pointer; transition:color .12s, border-color .12s; }
  .mtab.active { color:var(--accent); border-color:var(--accent); background:var(--accent-soft); }
  .mpane { display:none; } .mpane.active { display:block; }
  .mrow { display:flex; align-items:center; gap:10px; padding:8px 0; border-bottom:1px solid var(--line);
    font-size:13px; }
  .mrow:last-child { border-bottom:none; }
  .mrow .grow { flex:1; overflow:hidden; text-overflow:ellipsis; white-space:nowrap; }
  .mrow .grow.wrap { white-space:normal; }
  .mrow .sub { color:var(--dim); font-size:11px; }
  .mrow .desc { color:var(--dim); font-size:11.5px; white-space:normal; }
  .mbtn { background:var(--panel); color:var(--text); border:1px solid var(--line); border-radius:8px;
    font:inherit; font-size:12px; padding:4px 12px; cursor:pointer; flex:none;
    transition:border-color .12s, color .12s; }
  .mbtn:hover { border-color:var(--accent); }
  .mbtn.danger:hover { border-color:var(--err); color:var(--err); }
  .mbtn.primary { background:var(--accent2); color:#fff; border:none; padding:6px 16px; }
  .mbtn.primary:hover { background:var(--accent); }
  .minput { background:var(--panel); border:1px solid var(--line); border-radius:8px; color:var(--text);
    font:inherit; font-size:13px; padding:6px 10px; outline:none; }
  .minput:focus { border-color:var(--accent); }
  select.minput { padding:5px 8px; }
  .mnote { color:var(--dim); font-size:11px; margin-top:10px; min-height:14px; }
  .toggle { appearance:none; width:34px; height:18px; border-radius:10px; background:var(--panel);
    border:1px solid var(--line); position:relative; cursor:pointer; flex:none; }
  .toggle:checked { background:var(--accent2); border-color:var(--accent2); }
  .toggle::after { content:''; position:absolute; top:2px; left:2px; width:12px; height:12px;
    border-radius:50%; background:var(--dim); transition:left .15s; }
  .toggle:checked::after { left:18px; background:#fff; }
  .badge { font-size:10px; border-radius:8px; padding:1px 7px; border:1px solid var(--line);
    color:var(--dim); }
  .badge.m { color:var(--accent); border-color:#3d4a8c; }
  #toolSearch { width:100%; margin-bottom:8px; }
  .mrow select[aria-label], .mrow input[aria-label] { min-width:0; }

  /* ── empty / welcome state ── */
  .empty { max-width:560px; margin:11vh auto 0; padding:0 8px; text-align:center; }
  .empty-logo { width:42px; height:42px; margin:0 auto 14px; border-radius:13px; display:grid; place-items:center;
    background:var(--accent-soft); border:1px solid rgba(124,140,255,.35); color:var(--accent);
    font:650 16px ui-monospace,Consolas,monospace; }
  .empty-title { font-size:23px; font-weight:650; letter-spacing:-.01em; margin-bottom:6px; }
  .empty-sub { color:var(--dim); font-size:13.5px; max-width:470px; margin:0 auto; }
  .empty-chips { display:flex; flex-wrap:wrap; gap:8px; justify-content:center; margin-top:20px; }
  .prompt-chip { background:var(--panel); border:1px solid var(--line); border-radius:14px; color:var(--dim);
    font:inherit; font-size:12.5px; padding:8px 14px; cursor:pointer; transition:border-color .12s, color .12s; }
  .prompt-chip:hover { border-color:var(--accent); color:var(--text); }
  .empty-tip { color:var(--faint); font-size:11px; margin-top:18px; }

  /* ── responsive layout ── */
  @media (max-width:900px) {
    #side { position:fixed; inset:0 auto 0 0; z-index:40; transform:translateX(-105%);
      transition:transform .18s ease; box-shadow:12px 0 40px rgba(0,0,0,.45); }
    #side.open { transform:translateX(0); }
    #sideBackdrop.show { display:block; position:fixed; inset:0; z-index:39; background:rgba(0,0,0,.55); }
    #menuBtn { display:inline-block; padding:3px 9px; font-size:15px; line-height:1.3; }
    #main { width:100%; }
    .meterwrap { display:none; }
    #hdr { max-width:150px; }
    #frow { flex-wrap:wrap; }
    #frow select { flex:1 1 140px; max-width:none; }
    #frow .spacer { display:none; }
    #spawnBtn { margin-left:auto; }
    #modal { max-height:calc(100dvh - 32px); }
  }
  @media (max-width:640px) {
    #topbar { gap:6px; padding:8px 10px; font-size:11px; }
    #hdr { max-width:112px; padding:3px 9px; }
    #tokrate { display:none; }
    #spendChip { padding:3px 8px; }
    #viewBoard, #viewChat { padding:3px 8px; }
    .logview { padding:0 14px; }
    .row.you { max-width:90%; margin-left:10%; padding:8px 12px; }
    .row.ai { max-width:100%; padding-left:11px; }
    #f, #frow, .hint { width:calc(100% - 24px); }
    .hint { display:none; }
    #boardPane { padding:10px; gap:10px; scroll-snap-type:x proximity; }
    .bcol { min-width:82vw; scroll-snap-align:start; }
    .board-status { width:calc(100% - 20px); }
    #modal { width:calc(100vw - 20px); padding:16px; border-radius:12px; }
    .mrow { flex-wrap:wrap; }
    .mhead button { padding:6px 8px; }
    .banner { margin-left:12px; margin-right:12px; }
    .empty { margin-top:7vh; }
    .empty-title { font-size:20px; }
  }
  @media (max-width:400px) {
    #spendChip { display:none; }
    #hdr { max-width:95px; }
    #stateChip { padding:3px 8px; }
  }
  @media (prefers-reduced-motion: reduce) {
    *, *::before, *::after { animation-duration:.001ms !important; animation-iteration-count:1 !important;
      transition-duration:.001ms !important; scroll-behavior:auto !important; }
  }
</style>
</head>
<body>
<div id="app">
  <aside id="side" aria-label="Primary navigation">
    <div class="brand"><span class="dot"></span>omni<span class="chip" id="modelChip">…</span></div>
    <button id="gearTop" class="sideitem">⚙ settings</button>
    <div id="sideScroll">
      <div class="sect">projects</div>
      <div id="projList"></div>
      <button id="addProjectBtn" class="sidebtn projbtn" type="button" aria-expanded="false" aria-controls="projectAdd">＋ add project</button>
      <div id="projectAdd" class="project-add" hidden>
        <label class="sr-only" for="projectName">Project name (optional)</label>
        <input id="projectName" class="side-input" type="text" placeholder="project name (optional)" autocomplete="off" spellcheck="false">
        <label class="sr-only" for="projectPath">Existing folder path</label>
        <input id="projectPath" class="side-input" type="text" placeholder="absolute folder path" autocomplete="off" spellcheck="false">
        <div class="project-add-actions">
          <button id="projectSave" class="mbtn primary" type="button">add &amp; switch</button>
          <button id="projectCancel" class="mbtn" type="button">cancel</button>
        </div>
        <div id="projectErr" class="project-err" role="alert"></div>
      </div>
      <div id="projectFeedback" class="project-feedback" role="status" aria-live="polite"></div>
      <div class="sect">teammates</div>
      <div id="mateList"></div>
      <button id="newBtn" class="sidebtn">+ new session</button>
      <div class="sect">sessions</div>
      <div id="openList"></div>
      <details class="recentblock">
        <summary class="sect" style="cursor:pointer">recent</summary>
        <div id="recentList"></div>
      </details>
    </div>
    <div class="foot">
      <div id="footText">omni</div>
      <div id="spendFoot"></div>
    </div>
  </aside>
  <div id="sideBackdrop" aria-hidden="true"></div>
  <main id="main">
    <div id="topbar">
      <button id="menuBtn" class="viewbtn" type="button" aria-label="Open navigation" aria-controls="side" aria-expanded="false">☰</button>
      <span id="hdr">connecting…</span>
      <span id="stateChip" role="status" aria-live="polite"><span class="pulse" aria-hidden="true"></span><span id="stateText">running</span></span>
      <span class="spacer"></span>
      <span class="tchip" id="spendChip" title="tokens used today in this workspace"></span>
      <button id="viewBoard" class="viewbtn" title="kanban board">board</button>
      <button id="viewChat" class="viewbtn active" title="chat">chat</button>
      <span class="meterwrap"><span id="meter"></span></span>
      <span id="tokrate"></span>
    </div>
    <div id="boardStatus" class="board-status" role="status" aria-live="polite"></div>
    <div id="boardPane"></div>
    <div id="log"></div>
    <div class="banner" id="approval" role="alertdialog" aria-labelledby="approvalText" aria-describedby="approvalHint">
      <span id="approvalText"></span>
      <span class="approval-actions">
        <button type="button" onclick="respond('allow_once', banner.dataset.sid)">Allow once</button>
        <button type="button" onclick="respond('allow_session', banner.dataset.sid)">Allow for session</button>
        <button type="button" class="deny" onclick="respond('deny', banner.dataset.sid)">Deny</button>
      </span>
      <span id="approvalHint" class="approval-hint">“Allow for session” covers this tool in this chat only; the deny-list still applies.</span>
    </div>
    <form id="f">
      <textarea id="in" rows="1" aria-label="Message omni" placeholder="Type a task… (Enter to send, Shift+Enter for a new line)"></textarea>
      <button id="send" type="submit" aria-label="Send message">send</button>
    </form>
    <div id="frow">
      <select id="modelSel" aria-label="Model profile" title="switch model (saved presets)"></select>
      <select id="thinkSel" aria-label="Thinking effort" title="thinking effort for the next turns">
        <option value="">thinking: default</option>
        <option value="low">thinking: low</option>
        <option value="medium">thinking: medium</option>
        <option value="high">thinking: high</option>
        <option value="off">thinking: off</option>
      </select>
      <select id="presetSel" aria-label="Agent preset" title="agent presets — pick one to fill the composer, then spawn">
        <option value="">preset: none</option>
      </select>
      <span class="spacer"></span>
      <button id="spawnBtn" type="button" aria-label="Spawn a sub-agent from the composer text" title="spin up a sub-agent: runs the composer text detached, in its own session">🤖 spawn agent</button>
    </div>
    <div class="hint"><kbd>enter</kbd> send · <kbd>shift+enter</kbd> newline · <kbd>↑</kbd> history when empty · approvals appear above the composer</div>
  </main>
</div>
<div id="modalWrap"><div id="modal" role="dialog" aria-modal="true" aria-labelledby="settingsTitle" tabindex="-1">
  <div class="mhead"><b id="settingsTitle">Settings</b><button type="button" aria-label="Close settings" title="Close settings" onclick="closeSettings()">✕</button></div>
  <div class="mtabs" role="tablist" aria-label="Settings sections">
    <button class="mtab active" type="button" role="tab" aria-selected="true" data-t="general">Model</button>
    <button class="mtab" type="button" role="tab" aria-selected="false" data-t="agents">Agents</button>
    <button class="mtab" type="button" role="tab" aria-selected="false" data-t="tools">Tools</button>
    <button class="mtab" type="button" role="tab" aria-selected="false" data-t="projects">Projects</button>
    <button class="mtab" type="button" role="tab" aria-selected="false" data-t="mcp">MCP</button>
    <button class="mtab" type="button" role="tab" aria-selected="false" data-t="safety">Safety</button>
  </div>
  <div class="mpane active" role="tabpanel" data-p="general" id="paneGeneral"></div>
  <div class="mpane" role="tabpanel" data-p="agents" id="paneAgents"></div>
  <div class="mpane" role="tabpanel" data-p="tools" id="paneTools"></div>
  <div class="mpane" role="tabpanel" data-p="projects" id="paneProjects"></div>
  <div class="mpane" role="tabpanel" data-p="mcp" id="paneMCP"></div>
  <div class="mpane" role="tabpanel" data-p="safety" id="paneSafety"></div>
  <div class="mnote" id="mnote"></div>
</div></div>
<script>window.__OMNI_TOOLS__ = __OMNI_TOOLS_JSON__;</script>
<script>
// server-injected catalog (see ipc/http.go renderIndex): tools + MCP
// servers + projects. Tools/MCP render in the settings modal; projects in
// the sidebar.
const CATALOG = window.__OMNI_TOOLS__ || {tools: [], mcp: [], projects: []};
const hdr = document.getElementById('hdr'), modelChip = document.getElementById('modelChip'),
      meter = document.getElementById('meter'), tokrate = document.getElementById('tokrate'),
      banner = document.getElementById('approval'), bannerText = document.getElementById('approvalText'),
      form = document.getElementById('f'), input = document.getElementById('in'),
      sendBtn = document.getElementById('send'), stateText = document.getElementById('stateText'),
      modal = document.getElementById('modal'), modalWrap = document.getElementById('modalWrap'),
      menuBtn = document.getElementById('menuBtn'), side = document.getElementById('side'),
      sideBackdrop = document.getElementById('sideBackdrop'), boardStatus = document.getElementById('boardStatus'),
      modelSel = document.getElementById('modelSel'), thinkSel = document.getElementById('thinkSel'),
      presetSel = document.getElementById('presetSel'),
      spawnBtn = document.getElementById('spawnBtn'),
      stateChip = document.getElementById('stateChip'),
      openList = document.getElementById('openList'), recentList = document.getElementById('recentList'),
      projList = document.getElementById('projList'),
      addProjectBtn = document.getElementById('addProjectBtn'), projectAdd = document.getElementById('projectAdd'),
      projectName = document.getElementById('projectName'), projectPath = document.getElementById('projectPath'),
      projectSave = document.getElementById('projectSave'), projectCancel = document.getElementById('projectCancel'),
      projectErr = document.getElementById('projectErr'), projectFeedback = document.getElementById('projectFeedback'),
      mateList = document.getElementById('mateList'),
      footText = document.getElementById('footText'), spendFoot = document.getElementById('spendFoot'),
      spendChip = document.getElementById('spendChip'),
      boardPane = document.getElementById('boardPane'),
      viewBoard = document.getElementById('viewBoard'), viewChat = document.getElementById('viewChat');
let nextId = 1, hdrBase = 'omni';
let settingsReturnFocus = null;

// ── per-session views (multi-session) ───────────────────────────────────
// Each open session owns a hidden log div and its own input history.
// Notifications carry sessionId and route themselves.
const views = {};            // sid → {el, streamEl, inputHistory, historyPos}
const pendingApprovals = {}; // sid → full approval.request payload
const sessionTitles = {};    // sid → human-friendly task title for navigation
let reviewCount = 0;         // review-column cards in the active workspace
let lastReviewIds = {};      // baseline for "ready for review" notifications
let activeSid = null;

function viewOf(sid) {
  if (!views[sid]) {
    const el = document.createElement('div');
    el.className = 'logview';
    document.getElementById('log').appendChild(el);
    views[sid] = {el, streamEl: null, streamRaw: '', inputHistory: [], historyPos: -1, running: false, stopping: false};
  }
  return views[sid];
}

function shortTask(text, n) {
  const clean = String(text || '').replace(/\s+/g, ' ').trim();
  if (!clean) return '';
  return clean.length > n ? clean.slice(0, n - 1) + '…' : clean;
}
function sessionLabel(sid) {
  return shortTask(sessionTitles[sid], 30) || sid.slice(0, 13);
}
function rememberTitle(sid, text) {
  if (!sid || sessionTitles[sid]) return;
  const clean = shortTask(text, 90);
  if (clean) sessionTitles[sid] = clean;
}

function setSidebar(open) {
  side.classList.toggle('open', !!open);
  sideBackdrop.classList.toggle('show', !!open);
  menuBtn.setAttribute('aria-expanded', open ? 'true' : 'false');
  menuBtn.setAttribute('aria-label', open ? 'Close navigation' : 'Open navigation');
}
function closeSidebar() { setSidebar(false); }
menuBtn.onclick = () => setSidebar(!side.classList.contains('open'));
sideBackdrop.onclick = closeSidebar;

// Running UI follows the ACTIVE session, not whichever worker happened to
// finish last. Send doubles as Stop while that session has a turn in flight.
function syncRunningUI() {
  const v = activeSid ? views[activeSid] : null;
  const running = !!(v && v.running);
  stateChip.classList.toggle('on', running);
  if (stateText) stateText.textContent = v && v.stopping ? 'stopping…' : 'running';
  sendBtn.textContent = running ? '■ stop' : 'send';
  sendBtn.classList.toggle('stop', running);
  sendBtn.type = running ? 'button' : 'submit';
  sendBtn.setAttribute('aria-label', running ? 'Stop running turn' : 'Send message');
  sendBtn.title = running ? 'Stop the running turn (Esc interrupts on the server)' : '';
  sendBtn.disabled = !!(v && v.stopping);
  sendBtn.onclick = running ? ev => { ev.preventDefault(); interruptActive(); } : null;
}

async function interruptActive() {
  const sid = activeSid;
  const v = sid ? views[sid] : null;
  if (!v || !v.running || v.stopping) return;
  v.stopping = true;
  syncRunningUI();
  try {
    const res = await rpc('turn.interrupt', {sessionId: sid});
    if (!res || !res.interrupting) { v.running = false; v.stopping = false; }
  } catch (e) {
    v.stopping = false;
    row('▸', 'stop failed: ' + e.message, 'err', sid);
  } finally {
    syncRunningUI();
  }
}

function renderEmptyState(sid) {
  const v = viewOf(sid);
  if (v.el.querySelector('.empty')) return;
  const box = el('div', 'empty');
  box.appendChild(el('div', 'empty-logo', '›_'));
  box.appendChild(el('div', 'empty-title', 'What should we work on?'));
  box.appendChild(el('div', 'empty-sub', 'Describe a task, ask a question, or pick a starting point. omni can read and edit files, run approved commands, and coordinate teammates in this workspace.'));
  const chips = el('div', 'empty-chips');
  for (const [label, prompt] of [
    ['Map this repository', 'Map this repository: summarize the structure and point me to the key files.'],
    ['Fix a failing test', 'Run the test suite, find the first failure, and fix it.'],
    ['Review my changes', 'Review my uncommitted changes for bugs, regressions, and missing tests.'],
    ['Explore an idea', 'Help me think through the architecture of the next feature. Ask clarifying questions first.'],
  ]) {
    const chip = el('button', 'prompt-chip', label);
    chip.type = 'button';
    chip.onclick = () => { input.value = prompt; input.focus(); autoGrow(); };
    chips.appendChild(chip);
  }
  box.appendChild(chips);
  box.appendChild(el('div', 'empty-tip', 'Enter sends · Shift+Enter adds a line · ↑ recalls earlier prompts'));
  v.el.appendChild(box);
}

function resetViews() {
  for (const id of Object.keys(views)) delete views[id];
  for (const id of Object.keys(pendingApprovals)) delete pendingApprovals[id];
  for (const id of Object.keys(sessionTitles)) delete sessionTitles[id];
  reviewCount = 0;
  lastReviewIds = {};
  activeSid = null;
  document.getElementById('log').innerHTML = '';
  syncRunningUI();
  meter.style.width = '0';
  banner.style.display = 'none';
  banner.dataset.sid = '';
  closeSidebar();
}

// The embedded CATALOG is only the first paint. Re-fetch live tools/MCP/
// workspace data when entering settings or switching workspaces.
async function refreshCatalog() {
  try {
    const c = await rpc('ui.catalog', {});
    if (c) {
      CATALOG.tools = c.tools || [];
      CATALOG.mcp = c.mcp || [];
      CATALOG.projects = c.projects || [];
    }
  } catch {}
  return CATALOG;
}

function updateReviewBadgeEl(badge) {
  if (!badge) return;
  const n = reviewCount;
  badge.textContent = n ? String(n) : '';
  badge.hidden = !n;
  badge.title = n ? n + ' card' + (n === 1 ? '' : 's') + ' waiting in review — click to open the board' : '';
  badge.setAttribute('aria-label', n ? n + ' card' + (n === 1 ? '' : 's') + ' waiting in review' : '');
}
function setProjectFeedback(msg, isErr) {
  projectFeedback.textContent = msg || '';
  projectFeedback.classList.toggle('err', !!isErr);
}
function setProjectForm(open) {
  projectAdd.hidden = !open;
  addProjectBtn.setAttribute('aria-expanded', open ? 'true' : 'false');
  addProjectBtn.textContent = open ? '× close' : '＋ add project';
  projectErr.textContent = '';
  if (open) requestAnimationFrame(() => projectName.focus());
}
addProjectBtn.onclick = () => {
  const opening = projectAdd.hidden;
  setProjectFeedback('');
  if (!opening) { projectName.value = ''; projectPath.value = ''; }
  setProjectForm(opening);
};
projectCancel.onclick = () => {
  projectName.value = ''; projectPath.value = '';
  setProjectForm(false);
  addProjectBtn.focus();
};
async function submitNewProject() {
  if (projectSave.disabled) return;
  const rawPath = projectPath.value.trim();
  let name = projectName.value.trim();
  projectErr.textContent = '';
  if (!rawPath) { projectErr.textContent = 'Enter the folder path of an existing project directory.'; projectPath.focus(); return; }
  if (!name) {
    const clean = rawPath.replace(/[\\/]+$/, '');
    const parts = clean.split(/[\\/]/).filter(Boolean);
    name = parts.length ? parts[parts.length - 1] : '';
  }
  if (!name) { projectErr.textContent = 'Give this project a short name, for example "website".'; projectName.focus(); return; }
  projectSave.disabled = true;
  const label = projectSave.textContent;
  projectSave.textContent = 'adding…';
  setProjectFeedback('');
  try {
    await rpc('settings.addProject', {name, path: rawPath});
    await refreshCatalog();
    projectName.value = ''; projectPath.value = '';
    setProjectForm(false);
    const ok = await switchWorkspace(name, null);
    if (ok) setProjectFeedback('Added and opened project "' + name + '".');
  } catch (e) {
    projectErr.textContent = e.message || String(e);
  } finally {
    projectSave.disabled = false;
    projectSave.textContent = label;
  }
}
projectSave.onclick = submitNewProject;
for (const field of [projectName, projectPath]) {
  field.addEventListener('keydown', ev => {
    if (ev.key === 'Enter') { ev.preventDefault(); submitNewProject(); }
    else if (ev.key === 'Escape') { ev.preventDefault(); ev.stopPropagation(); projectCancel.onclick(); }
  });
}

async function switchWorkspace(name, btn) {
  const pr = (CATALOG.projects || []).find(p => p.name === name);
  if (!pr) { setProjectFeedback('Project "' + name + '" is no longer configured.', true); return false; }
  if (btn) btn.textContent = pr.name + ' …';
  try {
    await rpc('workspace.switch', {name: pr.name});
    resetViews();
    await refreshCatalog();
    await refreshBoardBadges();
    renderSidebar();
    const sessions = await renderRecent();
    if (sessions.length) await switchSession(sessions[0].id);
    else await newSession();
    closeSidebar();
    row('▸', 'switched to workspace ' + pr.name + ' (' + pr.path + ')', 'dim');
    renderSidebar();
    return true;
  } catch (e) {
    if (btn) btn.textContent = pr.name;
    setProjectFeedback('Could not open project "' + pr.name + '": ' + e.message, true);
    row('▸', 'workspace switch failed: ' + e.message, 'err');
    return false;
  }
}

function renderSidebar() {
  openList.innerHTML = '';
  for (const sid of Object.keys(views)) {
    const b = document.createElement('button');
    b.className = 'sideitem' + (sid === activeSid ? ' active' : '');
    b.type = 'button';
    b.textContent = sessionLabel(sid);
    const sub = el('span', 'sub', sid.slice(-8));
    b.appendChild(sub);
    b.title = sid;
    b.setAttribute('aria-label', 'Open session: ' + sessionLabel(sid) + ' (' + sid + ')');
    b.onclick = () => { closeSidebar(); switchSession(sid); };
    openList.appendChild(b);
  }
  // durable teammates (named agents): live running dot, click to open
  rpc('agent.list', {}).then(r => {
    mateList.innerHTML = '';
    for (const tm of (r.teammates || [])) {
      const b = document.createElement('button');
      b.className = 'sideitem' + (tm.sessionId === activeSid ? ' active' : '');
      b.type = 'button';
      const dot = document.createElement('span');
      dot.className = 'mateDot' + (tm.running ? ' running' : '');
      dot.setAttribute('aria-hidden', 'true');
      b.appendChild(dot);
      b.appendChild(document.createTextNode(tm.name));
      const state = el('span', 'sub mateState', tm.running ? 'working' : 'idle');
      b.appendChild(state);
      b.title = tm.running ? 'Teammate is working — open its session to watch' : 'Teammate is idle — open and message it with the composer';
      b.setAttribute('aria-label', tm.name + ' teammate, ' + (tm.running ? 'working' : 'idle'));
      b.onclick = () => { closeSidebar(); switchSession(tm.sessionId); };
      mateList.appendChild(b);
    }
  }).catch(() => {});
  projList.innerHTML = '';
  for (const pr of (CATALOG.projects || [])) {
    const b = document.createElement('button');
    b.className = 'sideitem' + (pr.active ? ' active' : '');
    b.type = 'button';
    b.dataset.project = pr.name;
    b.textContent = pr.name;
    if (pr.active) {
      const badge = document.createElement('span');
      badge.id = 'reviewBadge';
      badge.className = 'badge m';
      badge.style.marginLeft = 'auto';
      updateReviewBadgeEl(badge);
      b.appendChild(badge);
    }
    b.title = pr.path + (pr.active && reviewCount ? ' · ' + reviewCount + ' waiting in review' : '');
    b.onclick = () => {
      if (pr.active) {
        if (reviewCount > 0) { closeSidebar(); setPane('board'); }
        return;
      }
      setProjectFeedback('');
      switchWorkspace(pr.name, b);
    };
    projList.appendChild(b);
  }
}

async function renderRecent() {
  try {
    const sessions = (await rpc('session.list', {})).sessions || [];
    recentList.innerHTML = '';
    for (const s of sessions.slice(0, 12)) {
      if (s.firstTask) rememberTitle(s.id, s.firstTask);
      const b = document.createElement('button');
      b.className = 'sideitem';
      b.type = 'button';
      b.textContent = sessionLabel(s.id);
      const sub = document.createElement('span'); sub.className = 'sub';
      sub.textContent = s.id.slice(0, 10);
      b.appendChild(sub);
      b.title = s.id + (s.firstTask ? ' · ' + s.firstTask : '');
      b.setAttribute('aria-label', 'Open session: ' + sessionLabel(s.id));
      b.onclick = () => { closeSidebar(); switchSession(s.id); };
      recentList.appendChild(b);
    }
    return sessions;
  } catch { return []; }
}

// ── tiny markdown renderer (stdlib-free) ────────────────────────────────
// Fenced code blocks (with language chip + copy), inline code spans,
// **bold**, *italic*, headings, lists, paragraphs. HTML-escaped first —
// no injection path from model output. No literal backticks below: this
// file is a Go raw string; BT is the backtick character via char code.

function esc(s) {
  return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;');
}
const BT = String.fromCharCode(96);
function inlineMd(s) {
  let h = esc(s);
  // Protect code spans from bold/italic substitution inside them.
  const codes = [];
  h = h.replace(new RegExp(BT + '([^' + BT + ']+)' + BT, 'g'), (_, code) => '\u0001' + (codes.push(code) - 1) + '\u0002');
  h = h.replace(/\*\*([^*]+)\*\*/g, '<b>$1</b>');
  h = h.replace(/\*([^*\n]+)\*/g, '<i>$1</i>');
  h = h.replace(/\u0001(\d+)\u0002/g, (_, i) => '<code>' + codes[Number(i)] + '</code>');
  return h;
}
let mdCopySeq = 0;
function mdToHtml(src) {
  const lines = src.split('\n');
  let html = '', inCode = false, codeLang = '', inList = false, listTag = '';
  const closeList = () => { if (inList) { html += '</' + listTag + '>'; inList = false; } };
  const fence = new RegExp('^' + BT + BT + BT + '(\\w*)\\s*$');
  for (const raw of lines) {
    const m = raw.match(fence);
    if (m) {
      closeList();
      if (!inCode) {
        codeLang = m[1] || '';
        html += '<div class="mdcodewrap">';
        if (codeLang) html += '<span class="mdlang">' + esc(codeLang) + '</span>';
        html += '<button class="mdcopy" data-seq="' + (++mdCopySeq) + '">copy</button>';
        html += '<pre class="mdcode" data-seq="' + mdCopySeq + '">';
        inCode = true;
      } else { html += '</pre></div>'; inCode = false; }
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
  if (inCode) html += '</pre></div>';
  return html;
}
// event delegation for code-copy buttons (works inside streaming-safe rows)
document.addEventListener('click', ev => {
  const btn = ev.target.closest ? ev.target.closest('.mdcopy') : null;
  if (!btn) return;
  const pre = document.querySelector('.mdcode[data-seq="' + btn.dataset.seq + '"]');
  if (pre && navigator.clipboard) {
    navigator.clipboard.writeText(pre.textContent).then(() => {
      btn.textContent = 'copied';
      setTimeout(() => { btn.textContent = 'copy'; }, 1200);
    }).catch(() => {});
  }
});
// ── end markdown ────────────────────────────────────────────────────────

function row(prefix, text, cls, sid) {
  if (sid === undefined) sid = activeSid;
  const v = viewOf(sid);
  const d = document.createElement('div'); d.className = 'row';
  const who = prefix.trim();
  if (who === 'you') d.className += ' you';
  else if (who === 'omni') d.className += ' ai';
  const p = document.createElement('span'); p.className = 'pref'; p.textContent = prefix.padStart(9) + ' ';
  const t = document.createElement('span'); if (cls) t.className = cls;
  if (who === 'omni' && !cls) t.innerHTML = mdToHtml(text);
  else t.textContent = text;
  d.appendChild(p); d.appendChild(t); v.el.appendChild(d);
  if (sid === activeSid) scrollBottom(v);
}
function stream(text, sid) {
  if (sid === undefined) sid = activeSid;
  const v = viewOf(sid);
  if (v.act) { finalizeActivity(v, ''); } // assistant text ends the tool burst (properly removes the working state)
  if (!v.streamEl) {
    const d = document.createElement('div'); d.className = 'row ai';
    const p = document.createElement('span'); p.className = 'pref'; p.textContent = '     omni ';
    const t = document.createElement('span');
    d.appendChild(p); d.appendChild(t); v.el.appendChild(d);
    v.streamEl = t;
    v.streamRaw = '';
  }
  // Render Markdown live (not only after a reload). mdToHtml HTML-escapes
  // first; unfinished fences are closed by the renderer on each update.
  v.streamRaw = (v.streamRaw || '') + text;
  v.streamEl.innerHTML = mdToHtml(v.streamRaw);
  if (sid === activeSid) scrollBottom(v);
}
function closeStream(sid) {
  if (sid === undefined) sid = activeSid;
  const v = viewOf(sid);
  v.streamEl = null;
  v.streamRaw = '';
  v.el.appendChild(document.createElement('div'));
  if (sid === activeSid) scrollBottom(v);
}
function scrollBottom(v) {
  const logEl = document.getElementById('log');
  logEl.scrollTop = logEl.scrollHeight;
}

async function rpc(method, params) {
  const id = nextId++;
  // Custom header is CSRF defense for cookie-authenticated writes: it
  // forces a CORS preflight cross-origin and is rejected without it.
  const res = await fetch('/rpc', {method:'POST', headers:{'Content-Type':'application/json','X-Omni-CSRF':'1'},
    body: JSON.stringify({jsonrpc:'2.0', id, method, params})});
  const v = await res.json();
  if (v.error) throw new Error(v.error.message);
  return v.result;
}

function respond(decision, sid) {
  const params = {decision, sessionId: sid};
  rpc('approval.respond', params).then(res => {
    if (res && res.delivered) {
      delete pendingApprovals[sid];
      renderApproval();
    } else {
      row('▸', 'no approval was pending for session ' + (sid || '').slice(0, 8) + ' (it may have expired or been answered elsewhere)', 'warn', sid);
      delete pendingApprovals[sid];
      renderApproval();
    }
  }).catch(e => row('▸', 'approval failed: ' + e.message, 'err', sid));
}

// Show the active session's pending approval. Other tabs keep theirs queued
// in pendingApprovals and reveal it when switched to.
function renderApproval() {
  const p = activeSid ? pendingApprovals[activeSid] : null;
  if (!p) {
    banner.style.display = 'none';
    banner.dataset.sid = '';
    return;
  }
  bannerText.textContent = ' ⚠ ' + p.tool + ' ' + (p.summary || '') + '  (session ' + activeSid.slice(0, 8) + ')';
  banner.dataset.sid = activeSid;
  banner.style.display = 'block';
}

function handleNotif(n) {
  const p = n.params || {};
  const sid = p.sessionId || activeSid;
  const markRunning = s => {
    if (!s) return;
    const vv = viewOf(s);
    if (!vv.running || vv.stopping) { vv.running = true; vv.stopping = false; }
    if (s === activeSid) syncRunningUI();
  };
  switch (n.method) {
    case 'stream.delta': markRunning(sid); stream(p.text, sid); break;
    case 'stream.reasoning': markRunning(sid); break;
    case 'tool.event':
      markRunning(sid);
      closeStream(sid);
      if (p.phase === 'start') activityStart(sid, p.name || 'tool', p.argsPreview || '');
      else if (p.phase === 'preview') {
        activityNote(sid, '◇ diff ' + (p.path || ''));
        (p.diff || '').split('\n').forEach(ln => activityNote(sid, '  ' + ln));
      }
      else activityDone(sid, p.name || 'tool', p.durationMs || 0, p.resultPreview || '');
      break;
    case 'compacted':
      markRunning(sid);
      closeStream(sid);
      row('▸', 'compacted: ' + p.evicted + ' folded into summary, ' + p.kept + ' kept', 'dim', sid);
      break;
    case 'approval.request':
      markRunning(sid);
      closeStream(sid);
      if (p.status === 'pending' && !p.tool) row('▸', 'an approval is pending on the server', 'warn', sid);
      else {
        if (p.diff) {
          row('◇', 'diff ' + (p.path || '') + ' — review before deciding', 'warn', sid);
          (p.diff || '').split('\n').forEach(ln => row('', ln, 'dim', sid));
        }
        pendingApprovals[sid] = p;
        renderApproval();
        if (sid !== activeSid) toast('omni: approval needed', 'session ' + sid.slice(0, 8) + ': ' + (p.tool || 'tool') + ' ' + (p.summary || '').slice(0, 100));
      }
      break;
    case 'job.output':
      row('[' + (p.jobId || 'job') + ']', p.chunk || '', 'dim', sid);
      break;
    case 'teammates.updated':
      renderSidebar(); // teammate roster changed (spawn/finish)
      break;
    case 'board.updated':
      if (boardPane.className === 'active') renderBoard();
      refreshBoardBadges();
      break;
    case 'turn.complete':
      closeStream(sid);
      delete pendingApprovals[sid];
      if (sid === activeSid) renderApproval();
      const v = viewOf(sid);
      v.running = false;
      v.stopping = false;
      syncRunningUI();
      const durTxt = fmtDur(p.durationMs || 0);
      const tokTxt = fmtTok(p.tokensIn || 0) + '/' + fmtTok(p.tokensOut || 0) + ' tok';
      // fold the finished turn into the activity summary — a normal user
      // cares that it finished, not the bookkeeping
      finalizeActivity(v, durTxt + ' · ' + tokTxt);
      if (p.reason !== 'done') {
        const cls = p.reason === 'interrupted' ? 'warn' : (p.error ? 'err' : 'warn');
        row('▸', 'turn ' + p.reason + (p.error ? ': ' + p.error : ''), cls, sid);
      }
      renderRecent();
      refreshSpend();
      if (boardPane.className === 'active') renderBoard();
      if (p.reason === 'error' && sid !== activeSid) toast('omni: worker error', 'session ' + (sid || '').slice(0, 8) + ': ' + (p.error || '').slice(0, 120));
      break;
    case 'usage':
      markRunning(sid);
      if (sid && sid !== activeSid) break;
      meter.style.width = p.windowTokens > 0 ? Math.min(100, p.contextTokens / p.windowTokens * 100) + '%' : '0';
      tokrate.textContent = (p.tokPerSec || 0).toFixed(1) + ' tok/s';
      break;
  }
}
function firstLine(s) { return s.split('\n')[0].slice(0, 100); }

// ── per-turn activity (v1.1 polish 3): tool plumbing collapses into one
// collapsible line per burst instead of model-facing rows; the summary
// carries the running state and the final bookkeeping ────────────────────
function activityEnsure(sid) {
  const v = viewOf(sid);
  if (!v.act || !v.act.open) {
    const det = document.createElement('details'); det.className = 'act working';
    const sum = document.createElement('summary'); sum.textContent = '⚙ working';
    const body = document.createElement('div'); body.className = 'actbody';
    det.appendChild(sum); det.appendChild(body); v.el.appendChild(det);
    v.act = {det, sum, body, count: 0, open: true};
  }
  if (sid === activeSid) scrollBottom(v);
  return v.act;
}
function activityStart(sid, name, args) {
  const act = activityEnsure(sid);
  act.count++;
  act.sum.textContent = '⚙ ' + name + '…';
  const l = document.createElement('div');
  l.textContent = '▸ ' + name + ' ' + firstLine(args);
  act.body.appendChild(l);
}
function activityDone(sid, name, durMS, preview) {
  const v = viewOf(sid);
  if (!v.act) return;
  const l = document.createElement('div');
  const bad = /^Error:/.test(preview);
  l.className = bad ? 'bad' : 'ok';
  l.textContent = (bad ? '✗ ' : '✓ ') + name + ' · ' + fmtDur(durMS) + ' · ' + firstLine(preview);
  v.act.body.appendChild(l);
}
function activityNote(sid, text) {
  const act = activityEnsure(sid);
  const l = document.createElement('div');
  l.textContent = text;
  act.body.appendChild(l);
}
function finalizeActivity(v, durTok) {
  if (!v.act) return;
  const a = v.act;
  a.det.className = 'act';
  let label = a.count === 0 ? 'done' : ('⚙ ' + a.count + ' tool call' + (a.count === 1 ? '' : 's'));
  if (durTok) label += ' · ' + durTok;
  a.sum.textContent = label;
  a.open = false;
  v.act = null;
}
function fmtDur(ms) {
  if (ms < 1000) return ms + 'ms';
  if (ms < 60000) return (ms / 1000).toFixed(1) + 's';
  const m = Math.floor(ms / 60000), s = Math.round((ms % 60000) / 1000);
  return m + 'm' + (s < 10 ? '0' : '') + s + 's';
}
function fmtTok(n) { return n >= 1000 ? (n / 1000).toFixed(1) + 'k' : String(n); }

const es = new EventSource('/events');
let streamWasLost = false;
es.onmessage = e => { try { handleNotif(JSON.parse(e.data)); } catch {} };
es.onerror = () => { streamWasLost = true; hdr.textContent = 'event stream lost — reconnecting…'; };
es.onopen = () => {
  if (!streamWasLost) return;
  streamWasLost = false;
  // Events during the outage were not replayed. Re-fetch the active session
  // snapshot (and pending approval details) instead of leaving a stuck UI.
  if (activeSid) resyncActiveSession();
};

// ── spend chip (today's tokens + optional cost, Tier-A visibility) ──────
async function refreshSpend() {
  try {
    const s = await rpc('settings.get', {});
    let txt = (s.spend.tokens || 0).toLocaleString() + ' tok today';
    if (s.spend.costUsd > 0) txt += ' · $' + s.spend.costUsd.toFixed(4);
    if (s.spend.cap > 0) txt += ' / ' + s.spend.cap.toLocaleString();
    spendChip.textContent = txt;
    spendChip.title = 'tokens used today in this workspace' + (s.spend.cap > 0 ? ' (cap ' + s.spend.cap.toLocaleString() + ')' : ' (uncapped)');
    spendFoot.innerHTML = '<b>today</b> ' + (s.spend.tokens || 0).toLocaleString() + ' tok' +
      (s.spend.costUsd > 0 ? ' · $' + s.spend.costUsd.toFixed(4) : '');
  } catch {}
}

// ── boot: never a null session; reload auto-resumes the newest ──────────
async function boot() {
  try {
    const init = await rpc('initialize', {protocol: 1, client: 'web-gui'});
    hdrBase = init.model || 'omni';
    modelChip.textContent = hdrBase;
    footText.innerHTML = '<b>omni v' + (init.version || '?') + '</b><br>' +
      (init.baseUrl || '').replace(/^https?:\/\//, '');
    await refreshCatalog();
    renderSidebar();
    renderRecent();
    refreshModelSel();
    refreshPresets();
    refreshSpend();
    const sessions = (await rpc('session.list', {})).sessions || [];
    if (sessions.length) await switchSession(sessions[0].id);
    else await newSession();
  } catch (e) {
    hdr.textContent = 'connection failed: ' + e.message;
  }
}

function renderSnapshot(snap, sid) {
  // replay uses the SAME activity-collapse grammar as live turns: tool
  // messages fold into collapsible blocks instead of dumping every result
  // as its own row (polish-3 follow-up — replay kept the old noise, found
  // in the field when auto-resume reopened a worker's session)
  const msgs = (snap && snap.messages) || [];
  const firstUser = msgs.find(m => m.role === 'user' && !m.summary && m.content);
  if (firstUser) rememberTitle(sid, firstUser.content);
  let rep = null; // current replay activity block
  const repAdd = m => {
    if (!rep) {
      const det = document.createElement('details'); det.className = 'act';
      const sum = document.createElement('summary'); sum.textContent = '⚙ tool activity';
      const body = document.createElement('div'); body.className = 'actbody';
      det.appendChild(sum); det.appendChild(body);
      viewOf(sid).el.appendChild(det);
      rep = {det, sum, body, count: 0};
    }
    rep.count++;
    rep.sum.textContent = '⚙ ' + rep.count + ' tool call' + (rep.count === 1 ? '' : 's');
    const l = document.createElement('div');
    const bad = /^Error:/.test(m.content || '');
    l.className = bad ? 'bad' : 'ok';
    l.textContent = (bad ? '✗ ' : '✓ ') + (m.toolName || 'tool') + ' · ' + firstLine(m.content || '');
    rep.body.appendChild(l);
  };
  for (const m of msgs) {
    if (!m.content) continue;
    if (m.role === 'tool') { repAdd(m); continue; }
    rep = null; // user/assistant text closes the tool block
    if (m.summary) {
      row(' summary', m.content.length > 2000 ? m.content.slice(0, 2000) + ' …' : m.content, 'dim', sid);
      closeStream(sid);
      continue;
    }
    if (m.role === 'user') row('    you', m.content, '', sid);
    else row('     omni', m.content.length > 2000 ? m.content.slice(0, 2000) + ' …' : m.content, '', sid);
    closeStream(sid);
  }
  closeStream(sid);
}

function renderSnapshotHasContent(snap) {
  return !!((snap && snap.messages) || []).some(m => m.content);
}

async function resyncActiveSession() {
  const id = activeSid;
  if (!id) return;
  try {
    const res = await rpc('session.resume', {sessionId: id});
    if (activeSid !== id) return;
    const v = viewOf(id);
    v.el.innerHTML = '';
    v.streamEl = null;
    v.streamRaw = '';
    v.act = null;
    v.running = !!(res.snapshot && res.snapshot.running);
    v.stopping = false;
    renderSnapshot(res.snapshot, id);
    if (!renderSnapshotHasContent(res.snapshot)) renderEmptyState(id);
    hdr.textContent = sessionLabel(id);
    hdr.title = id;
    syncRunningUI();
    renderSidebar();
    renderApproval();
  } catch (e) {
    hdr.textContent = 'reconnect sync failed — retrying…';
  }
}

async function switchSession(id) {
  if (!id) return;
  if (!views[id]) {
    try {
      const res = await rpc('session.resume', {sessionId: id});
      const v = viewOf(id);
      v.running = !!(res.snapshot && res.snapshot.running);
      activeSid = id;
      renderSnapshot(res.snapshot, id);
      if (!renderSnapshotHasContent(res.snapshot)) renderEmptyState(id);
    } catch (e) {
      row('▸', 'resume failed: ' + e.message, 'err');
      return;
    }
  }
  activeSid = id;
  for (const [sid, v] of Object.entries(views)) v.el.className = 'logview' + (sid === id ? ' active' : '');
  renderSidebar();
  hdr.textContent = sessionLabel(id);
  hdr.title = id;
  syncRunningUI();
  renderApproval();
  closeSidebar();
}

document.getElementById('newBtn').onclick = () => newSession();

async function newSession() {
  try {
    const res = await rpc('session.new', {});
    await switchSession(res.sessionId);
    renderRecent();
  } catch (e) { row('▸', e.message, 'err'); }
}

// ── composer: multiline (shift+enter newline), auto-grow, ↑ history ─────
form.onsubmit = async ev => {
  ev.preventDefault();
  const text = input.value.trim();
  if (!text || !activeSid) return;
  const v = viewOf(activeSid);
  if (v.running) return; // Enter never queues a duplicate; the button is Stop while running
  const sid = activeSid;
  input.value = '';
  autoGrow();
  v.running = true;
  v.stopping = false;
  syncRunningUI();
  try {
    await rpc('turn.submit', {sessionId: sid, text, reasoning: thinkSel.value, idempotencyKey: 'gui-' + Date.now() + '-' + Math.random().toString(36).slice(2)});
    const empty = v.el.querySelector('.empty');
    if (empty) empty.remove();
    v.inputHistory.push(text);
    if (v.inputHistory.length > 100) v.inputHistory.shift();
    v.historyPos = -1;
    rememberTitle(sid, text);
    row('    you', text, '', sid);
    renderSidebar();
    renderRecent();
  } catch (e) {
    v.running = false;
    v.stopping = false;
    if (activeSid === sid && !input.value.trim()) { input.value = text; autoGrow(); }
    row('▸', e.message, 'err', sid);
  } finally {
    syncRunningUI();
  }
};

// spin up a sub-agent from the composer text (no board card needed)
spawnBtn.onclick = async () => {
  const text = input.value.trim();
  if (!text) { row('▸', 'type the agent task in the composer first, then press spawn', 'warn'); return; }
  input.value = ''; autoGrow();
  row('▸', 'spawning sub-agent…', 'dim');
  try {
    const res = await rpc('agent.spawn', {text, preset: presetSel.value, reasoning: thinkSel.value});
    row('▸', 'sub-agent running in session ' + res.sessionId.slice(0, 8) + ' — it appears in the sidebar as it works', 'dim');
    renderRecent();
  } catch (e) { row('▸', 'spawn failed: ' + e.message, 'err'); }
};

// thinking effort persists per browser
thinkSel.value = localStorage.getItem('omni_thinking') || '';
thinkSel.onchange = () => localStorage.setItem('omni_thinking', thinkSel.value);

// agent presets: pick one → the composer fills with the task template and
// the preset is remembered for the next spawn (its model/effort ride along)
async function refreshPresets() {
  try {
    const s = await rpc('settings.get', {});
    presetSel.innerHTML = '';
    const none = el('option', null, 'preset: none'); none.value = ''; presetSel.appendChild(none);
    for (const p of (s.agents.presets || [])) {
      const o = el('option', null, p.name); o.value = p.name; presetSel.appendChild(o);
    }
  } catch {}
}
presetSel.onchange = async () => {
  const name = presetSel.value;
  if (!name) return;
  const s = await rpc('settings.get', {});
  const p = (s.agents.presets || []).find(x => x.name === name);
  if (!p) return;
  input.value = p.task;
  autoGrow();
  if (p.effort) { thinkSel.value = p.effort; localStorage.setItem('omni_thinking', p.effort); }
  row('▸', 'preset ' + name + ' loaded into the composer' + (p.model ? ' (runs on model profile ' + p.model + ')' : ''), 'dim');
};
function autoGrow() {
  input.style.height = 'auto';
  input.style.height = Math.min(200, input.scrollHeight) + 'px';
}
input.addEventListener('input', autoGrow);
input.addEventListener('keydown', ev => {
  if (ev.key === 'Enter' && !ev.shiftKey) {
    ev.preventDefault();
    form.requestSubmit ? form.requestSubmit() : form.onsubmit(new Event('submit'));
    return;
  }
  const v = viewOf(activeSid);
  if (ev.key === 'ArrowUp' && input.value === '' && v.inputHistory.length) {
    ev.preventDefault();
    v.historyPos = Math.min(v.historyPos + 1, v.inputHistory.length - 1);
    input.value = v.inputHistory[v.inputHistory.length - 1 - v.historyPos];
    autoGrow();
  } else if (ev.key === 'ArrowDown' && v.historyPos >= 0) {
    ev.preventDefault();
    v.historyPos--;
    input.value = v.historyPos < 0 ? '' : v.inputHistory[v.inputHistory.length - 1 - v.historyPos];
    autoGrow();
  }
});

// Escape: close the modal, or leave the board back to chat
document.addEventListener('keydown', ev => {
  if (modalWrap.classList.contains('open')) {
    if (ev.key === 'Escape') { ev.preventDefault(); closeSettings(); return; }
    if (ev.key === 'Tab') {
      const focusables = [...modal.querySelectorAll('button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])')]
        .filter(e => e.offsetParent !== null);
      if (!focusables.length) { ev.preventDefault(); modal.focus(); return; }
      const first = focusables[0], last = focusables[focusables.length - 1];
      if (!modal.contains(document.activeElement)) { ev.preventDefault(); (ev.shiftKey ? last : first).focus(); }
      else if (ev.shiftKey && (document.activeElement === first || document.activeElement === modal)) { ev.preventDefault(); last.focus(); }
      else if (!ev.shiftKey && document.activeElement === last) { ev.preventDefault(); first.focus(); }
    }
    return;
  }
  if (ev.key !== 'Escape') return;
  if (side.classList.contains('open')) { closeSidebar(); return; }
  if (boardPane.className === 'active') setPane('chat');
});

// ── board pane ──────────────────────────────────────────────────────────
viewBoard.onclick = () => setPane('board');
viewChat.onclick = () => setPane('chat');
function setPane(p) {
  const boardMode = p === 'board';
  boardPane.className = boardMode ? 'active' : '';
  document.getElementById('log').style.display = boardMode ? 'none' : '';
  document.getElementById('f').style.display = boardMode ? 'none' : '';
  document.getElementById('frow').style.display = boardMode ? 'none' : '';
  document.querySelector('.hint').style.display = boardMode ? 'none' : '';
  boardStatus.style.display = boardMode && boardStatus.textContent ? 'block' : 'none';
  viewBoard.className = 'viewbtn' + (boardMode ? ' active' : '');
  viewChat.className = 'viewbtn' + (!boardMode ? ' active' : '');
  if (boardMode) renderBoard();
}

let boardStatusTimer = null;
function setBoardStatus(msg, isErr) {
  if (boardStatusTimer) { clearTimeout(boardStatusTimer); boardStatusTimer = null; }
  boardStatus.textContent = msg || '';
  boardStatus.className = 'board-status' + (isErr ? ' err' : '');
  boardStatus.style.display = boardPane.className === 'active' && msg ? 'block' : 'none';
  if (msg && !isErr) boardStatusTimer = setTimeout(() => {
    boardStatus.textContent = '';
    boardStatus.style.display = 'none';
  }, 6000);
}

const COLS = ['backlog', 'todo', 'in-progress', 'review', 'done'];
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
        const inp = el('input'); inp.placeholder = 'new card…'; inp.setAttribute('aria-label', 'New card title in todo');
        inp.onkeydown = async ev => {
          if (ev.key !== 'Enter' || !inp.value.trim()) return;
          try {
            await rpc('board.add', {title: inp.value.trim(), column: 'todo'});
            setBoardStatus('Added card. It is parked in todo until you or a worker picks it up.');
            renderBoard();
          } catch (e) { setBoardStatus('Could not add card: ' + e.message, true); }
        };
        add.appendChild(inp); colEl.appendChild(add);
      }
      for (const c of snap.cards.filter(x => x.column === col)) {
        const card = el('div', 'bcard b-' + col);
        card.appendChild(el('div', 't', c.title));
        const notes = Array.isArray(c.notes) ? c.notes : [];
        if (notes.length) {
          const nd = el('details', 'bnotes');
          if (col === 'review') nd.open = true; // surface the worker's hand-off summary for review
          const ns = el('summary', null, notes.length + ' note' + (notes.length === 1 ? '' : 's'));
          ns.setAttribute('aria-label', notes.length + ' card notes');
          nd.appendChild(ns);
          const nb = el('div', 'bnote-body');
          notes.forEach(n => nb.appendChild(el('div', 'bnote-item', n)));
          nd.appendChild(nb);
          card.appendChild(nd);
        }
        const m = el('div', 'm');
        m.appendChild(el('span', null, c.id));
        if (c.agent) m.appendChild(el('span', null, '· ' + c.agent));
        if (c.session) {
          const open = el('a', null, 'open');
          open.onclick = () => { setPane('chat'); switchSession(c.session); };
          m.appendChild(open);
        }
        const mv = el('select');
        mv.setAttribute('aria-label', 'Move card ' + c.id + ' to column');
        for (const cc of COLS) { const o = el('option', null, cc); o.value = cc; if (cc === col) o.selected = true; mv.appendChild(o); }
        mv.onchange = async () => {
          try {
            await rpc('board.move', {id: c.id, column: mv.value});
            setBoardStatus('Moved ' + c.id + ' to ' + mv.value + '.');
          } catch (e) { setBoardStatus('Could not move ' + c.id + ': ' + e.message, true); }
          renderBoard();
        };
        m.appendChild(mv);
        if ((col === 'backlog' || col === 'todo' || col === 'in-progress') && !c.agent) {
          const retry = col === 'in-progress';
          const w = el('button', null, retry ? '↻ retry worker' : '▶ worker');
          w.type = 'button';
          w.title = retry ? 'This card was left in progress without an active worker — start a new worker' : 'spawn a worker agent on this card';
          w.onclick = async () => {
            w.textContent = 'starting…';
            w.disabled = true;
            try {
              const res = await rpc('agent.start', {cardId: c.id});
              setBoardStatus('Worker started on ' + c.id + ' — open session ' + res.sessionId.slice(0, 8) + ' to watch it work.');
              renderBoard();
            } catch (e) {
              w.textContent = retry ? '↻ retry worker' : '▶ worker';
              w.disabled = false;
              setBoardStatus('Worker failed to start on ' + c.id + ': ' + e.message, true);
            }
          };
          m.appendChild(w);
        }
        card.appendChild(m);
        colEl.appendChild(card);
      }
      boardPane.appendChild(colEl);
    }
  } catch (e) {
    boardPane.innerHTML = '';
    boardPane.appendChild(el('div', 'mnote', 'board unavailable: ' + e.message));
    setBoardStatus('Board unavailable: ' + e.message, true);
  }
}

// ── board notifications + review badge ──────────────────────────────────
let toastAsked = false;
function toast(title, body) {
  if (!('Notification' in window)) return;
  if (Notification.permission === 'granted') {
    try { new Notification(title, {body}); } catch {}
  } else if (!toastAsked && Notification.permission !== 'denied') {
    toastAsked = true;
    Notification.requestPermission();
  }
}
async function refreshBoardBadges(pre) {
  try {
    const snap = pre || await rpc('board.get', {});
    const inReview = snap.cards.filter(c => c.column === 'review');
    reviewCount = inReview.length;
    updateReviewBadgeEl(document.getElementById('reviewBadge'));
    // Keep the sidebar title in sync with the badge count/affordance.
    const activeProject = (CATALOG.projects || []).find(p => p.active);
    const activeBtn = activeProject ? [...projList.children].find(b => b.dataset.project === activeProject.name) : null;
    if (activeBtn) activeBtn.title = activeProject.path + (reviewCount ? ' · ' + reviewCount + ' waiting in review' : '');
    if (Object.keys(lastReviewIds).length) {
      for (const c of inReview) {
        if (!lastReviewIds[c.id]) toast('omni: card ready for review', c.id + ' — ' + c.title);
      }
    }
    lastReviewIds = {};
    for (const c of inReview) lastReviewIds[c.id] = true;
  } catch {}
}

// ── settings modal ──────────────────────────────────────────────────────
let S = null;
document.getElementById('gearTop').onclick = () => openSettings();

async function openSettings() {
  try {
    settingsReturnFocus = document.activeElement;
    closeSidebar();
    await refreshCatalog();
    S = await rpc('settings.get', {});
    renderSettings();
    modalWrap.classList.add('open');
    // Move focus into the dialog; the Tab trap above cycles within it.
    requestAnimationFrame(() => modal.focus());
  } catch (e) { row('▸', 'settings failed: ' + e.message, 'err'); }
}
function closeSettings() {
  modalWrap.classList.remove('open');
  const back = settingsReturnFocus;
  settingsReturnFocus = null;
  if (back && typeof back.focus === 'function' && document.contains(back)) back.focus();
}
modalWrap.addEventListener('mousedown', ev => { if (ev.target === modalWrap) closeSettings(); });

const settingsTabs = [...document.querySelectorAll('.mtab')];
function activateSettingsTab(b) {
  settingsTabs.forEach(x => { const on = x === b; x.classList.toggle('active', on); x.setAttribute('aria-selected', on ? 'true' : 'false'); });
  document.querySelectorAll('.mpane').forEach(x => x.classList.toggle('active', x.dataset.p === b.dataset.t));
}
settingsTabs.forEach((b, i) => {
  b.onclick = () => activateSettingsTab(b);
  b.onkeydown = ev => {
    if (ev.key !== 'ArrowRight' && ev.key !== 'ArrowLeft') return;
    ev.preventDefault();
    const next = settingsTabs[(i + (ev.key === 'ArrowRight' ? 1 : settingsTabs.length - 1)) % settingsTabs.length];
    activateSettingsTab(next);
    next.focus();
  };
});
function note(msg) { document.getElementById('mnote').textContent = msg || ''; }
function el(tag, cls, text) {
  const d = document.createElement(tag); if (cls) d.className = cls; if (text !== undefined) d.textContent = text; return d;
}

function renderSettings() {
  renderGeneral(); renderAgents(); renderTools(); renderProjects(); renderMCP(); renderSafety();
}

function renderAgents() {
  const p = document.getElementById('paneAgents'); p.innerHTML = '';
  const A = S.agents;
  p.appendChild(el('div', 'mdh', 'Worker pool'));
  // numeric knobs: applied live via settings.setAgentConfig
  const numRow = (label, key, hint) => {
    const r = el('div', 'mrow');
    r.appendChild(el('span', null, label));
    const inp = el('input', 'minput'); inp.style.width = '110px'; inp.value = A[key];
    inp.setAttribute('aria-label', label);
    inp.onchange = () => applyAgents(key, parseInt(inp.value, 10) || 0);
    r.appendChild(inp);
    r.appendChild(el('span', 'sub', hint));
    p.appendChild(r);
  };
  numRow('max workers', 'maxWorkers', 'concurrent agents (0 = no new spawns)');
  numRow('daily token cap', 'dailyTokenCap', '0 = unlimited; dispatch pauses at the cap until midnight');
  numRow('worker turn budget', 'workerMaxTurnTokens', 'per-worker output tokens (0 = engine default)');
  numRow('worker step cap', 'workerMaxSteps', 'per-worker tool steps (0 = engine default)');
  numRow('stale claim reaper (min)', 'claimTimeoutMinutes', '0 = off; released cards return to todo');
  const auto = el('div', 'mrow');
  auto.appendChild(el('span', 'grow', 'auto-pickup — workers claim new todo cards automatically'));
  const t = el('input', 'toggle'); t.type = 'checkbox'; t.checked = A.autoPickup;
  t.onchange = () => applyAgents('autoPickup', t.checked);
  auto.appendChild(t); p.appendChild(auto);

  p.appendChild(el('div', 'mdh', 'Agent presets'));
  p.appendChild(el('div', 'mnote', 'a preset is a saved spawn template: task text plus an optional model profile and thinking effort. Presets appear in the dropdown beside the spawn button.'));
  for (const pr of (A.presets || [])) {
    const r = el('div', 'mrow');
    const nm = el('span', 'grow wrap'); nm.textContent = pr.name;
    const sub = el('div', 'desc'); sub.textContent = pr.task.slice(0, 140) + (pr.task.length > 140 ? '…' : '');
    nm.appendChild(document.createElement('br')); nm.appendChild(sub);
    const meta = [pr.model ? 'model: ' + pr.model : '', pr.effort ? 'effort: ' + pr.effort : ''].filter(Boolean).join(' · ');
    if (meta) { const me = el('span', 'sub'); me.textContent = meta; r.appendChild(me); }
    const use = el('button', 'mbtn', 'use');
    use.onclick = async () => {
      await refreshPresets();
      const found = (S.agents.presets || []).find(x => x.name === pr.name);
      input.value = found ? found.task : pr.task; autoGrow();
      if (pr.effort) { thinkSel.value = pr.effort; localStorage.setItem('omni_thinking', pr.effort); }
      closeSettings();
      row('▸', 'preset ' + pr.name + ' loaded into the composer — press 🤖 spawn agent to run it', 'dim');
    };
    r.appendChild(use);
    const rm = el('button', 'mbtn danger', 'remove');
    rm.onclick = async () => {
      try { await rpc('settings.removeAgentPreset', {name: pr.name}); await openSettingsRefresh(); refreshPresets(); }
      catch (e) { note('failed: ' + e.message); }
    };
    r.appendChild(rm);
    p.appendChild(r);
  }
  // add form — self-contained: the task template is typed HERE. (The first
  // version stole it from the composer, which is hidden behind the modal —
  // saves silently failed with empty tasks; field report v1.1.)
  const nr = el('div'); nr.style.marginTop = '10px';
  const prow1 = el('div'); prow1.style.cssText = 'display:flex;gap:8px;margin-bottom:6px;';
  const pn = el('input', 'minput'); pn.placeholder = 'preset name'; pn.style.flex = '1'; pn.setAttribute('aria-label', 'New preset name');
  const pm = el('select', 'minput');
  pm.setAttribute('aria-label', 'Preset model profile');
  const def = el('option', null, 'model: default'); def.value = ''; pm.appendChild(def);
  for (const pr of (S.profiles || [])) { const o = el('option', null, 'model: ' + pr.name); o.value = pr.name; pm.appendChild(o); }
  const pe = el('select', 'minput');
  pe.setAttribute('aria-label', 'Preset thinking effort');
  for (const [v, l] of [['', 'effort: default'], ['low', 'effort: low'], ['medium', 'effort: medium'], ['high', 'effort: high'], ['off', 'effort: off']]) {
    const o = el('option', null, l); o.value = v; pe.appendChild(o);
  }
  prow1.appendChild(pn); prow1.appendChild(pm); prow1.appendChild(pe);
  const pt = el('textarea', 'minput'); pt.id = 'presetTask'; pt.rows = 3;
  pt.setAttribute('aria-label', 'Preset task template');
  pt.placeholder = 'task template — complete instructions for the agent (it starts with no other context)';
  pt.style.cssText = 'width:100%;resize:vertical;margin-bottom:6px;font:inherit;';
  const prow2 = el('div'); prow2.style.cssText = 'display:flex;gap:8px;align-items:center;';
  const btn = el('button', 'mbtn primary', 'save preset');
  const fb = el('span', 'sub');
  btn.onclick = async () => {
    if (!pn.value.trim()) { fb.style.color = 'var(--err)'; fb.textContent = 'a preset name is required'; return; }
    if (!pt.value.trim()) { fb.style.color = 'var(--err)'; fb.textContent = 'the task template is required'; return; }
    btn.disabled = true; btn.textContent = 'saving…'; fb.textContent = '';
    try {
      const res = await rpc('settings.addAgentPreset', {name: pn.value, task: pt.value, model: pm.value, effort: pe.value});
      btn.textContent = 'saved ✓'; fb.style.color = 'var(--ok)';
      fb.textContent = (res.note || 'saved') + ' — it is in the preset dropdown by the spawn button';
      pn.value = ''; pt.value = '';
      await openSettingsRefresh(); await refreshPresets();
      setTimeout(() => { btn.textContent = 'save preset'; btn.disabled = false; fb.textContent = ''; }, 2500);
    } catch (e) {
      btn.disabled = false; btn.textContent = 'save preset';
      fb.style.color = 'var(--err)'; fb.textContent = 'failed: ' + e.message;
    }
  };
  prow2.appendChild(btn); prow2.appendChild(fb);
  nr.appendChild(prow1); nr.appendChild(pt); nr.appendChild(prow2);
  p.appendChild(nr);
}

async function applyAgents(key, value) {
  note('applying…');
  try {
    const cfg = {
      maxWorkers: S.agents.maxWorkers, autoPickup: S.agents.autoPickup,
      workerMaxTurnTokens: S.agents.workerMaxTurnTokens, workerMaxSteps: S.agents.workerMaxSteps,
      dailyTokenCap: S.agents.dailyTokenCap, claimTimeoutMinutes: S.agents.claimTimeoutMinutes,
      presets: S.agents.presets,
    };
    cfg[key] = value;
    const res = await rpc('settings.setAgentConfig', cfg);
    S.agents[key] = value;
    note(res.note || 'applied');
    row('▸', 'agent config applied: ' + key + ' = ' + value, 'dim');
  } catch (e) {
    // Reload the server's effective values, then keep the error visible
    // (openSettingsRefresh clears the note while enabling the form again).
    await openSettingsRefresh();
    note('failed: ' + e.message);
  }
}

function renderGeneral() {
  const p = document.getElementById('paneGeneral'); p.innerHTML = '';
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
  const pn = el('input', 'minput'); pn.placeholder = 'name'; pn.style.width = '110px'; pn.setAttribute('aria-label', 'Profile name');
  const pb = el('select', 'minput');
  pb.setAttribute('aria-label', 'Profile backend');
  for (const [val, label] of [['openai', 'openai-dialect'], ['ollama', 'ollama']]) {
    const o = el('option', null, label); o.value = val; pb.appendChild(o);
  }
  const pu = el('input', 'minput'); pu.placeholder = 'base url'; pu.style.width = '190px'; pu.setAttribute('aria-label', 'Profile base URL');
  const pm = el('input', 'minput'); pm.placeholder = 'model id'; pm.style.width = '150px'; pm.setAttribute('aria-label', 'Profile model id');
  const pk = el('input', 'minput'); pk.placeholder = 'api key (optional)'; pk.type = 'password'; pk.style.width = '120px'; pk.setAttribute('aria-label', 'Profile API key (optional)');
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

// Tools tab: the full catalog with search — moved out of the sidebar where
// it was read-only filler (DECISIONS #36)
function renderTools() {
  const p = document.getElementById('paneTools'); p.innerHTML = '';
  const search = el('input', 'minput'); search.id = 'toolSearch'; search.setAttribute('aria-label', 'Filter tools'); search.type = 'search';
  search.placeholder = 'filter tools…';
  const list = el('div');
  const draw = () => {
    const q = search.value.trim().toLowerCase();
    list.innerHTML = '';
    let shown = 0;
    for (const t of (CATALOG.tools || [])) {
      if (q && (t.name + ' ' + (t.description || '')).toLowerCase().indexOf(q) < 0) continue;
      shown++;
      const r = el('div', 'mrow');
      const nm = el('span', 'grow wrap');
      nm.innerHTML = '<b>' + esc(t.name) + '</b> <span class="badge' +
        (t.perm === 'readonly' ? '' : (t.perm === 'mcp' ? ' m' : '')) + '">' +
        (t.perm === 'readonly' ? 'read-only' : (t.perm === 'mcp' ? 'mcp' : 'ask first')) + '</span>';
      const d = el('div', 'desc'); d.textContent = t.description || '';
      nm.appendChild(document.createElement('br')); nm.appendChild(d);
      r.appendChild(nm);
      list.appendChild(r);
    }
    if (!shown) list.appendChild(el('div', 'mrow', 'no tools match'));
  };
  search.oninput = draw;
  p.appendChild(search); p.appendChild(list);
  draw();
}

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
          const wasActive = pr.active;
          note(res.note || 'removed');
          await openSettingsRefresh();
    await refreshCatalog();
    await refreshBoardBadges();
    renderSidebar();
          if (wasActive) {
            resetViews();
            const sessions = await renderRecent();
            if (sessions.length) await switchSession(sessions[0].id);
            else await newSession();
            renderSidebar();
          }
        } catch (e) { note('failed: ' + e.message); }
      };
      r.appendChild(rm);
    } else {
      r.appendChild(el('span', 'badge', 'default'));
    }
    p.appendChild(r);
  }
  const add = el('div', 'mrow');
  const n = el('input', 'minput'); n.placeholder = 'name'; n.style.width = '130px'; n.setAttribute('aria-label', 'New project name');
  const pa = el('input', 'minput'); pa.placeholder = 'absolute path to an existing directory'; pa.style.flex = '1'; pa.setAttribute('aria-label', 'New project absolute path');
  const btn = el('button', 'mbtn primary', 'add project');
  btn.onclick = async () => {
    note('adding…');
    try {
      const res = await rpc('settings.addProject', {name: n.value, path: pa.value});
      note(res.note || 'added'); await openSettingsRefresh(); await refreshCatalog(); renderSidebar();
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
    const target = s.url || s.command || 'remote';
    const sub = el('span', 'sub'); sub.textContent = target + ' · ' + s.tools + ' tool(s)';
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
    ['approval mode: ' + (S.approvalMode || 'strict') + ' (relaxed pre-approves curated dev workflows and read-only MCP tools; auto only keeps the deny-list)', (S.approvalMode || 'strict') !== 'strict'],
    ['review file edits via approval flow', S.reviewEdits],
    ['daily token cap (' + (S.spend.cap ? S.spend.cap.toLocaleString() + ' tokens' : 'uncapped') + ')', S.spend.cap > 0],
  ];
  for (const [label, on] of rows) {
    const r = el('div', 'mrow');
    r.appendChild(el('span', 'grow', label));
    const t = el('input', 'toggle'); t.type = 'checkbox'; t.checked = on;
    t.disabled = true; t.title = 'edit in config.json';
    r.appendChild(t); p.appendChild(r);
  }
  p.appendChild(el('div', 'mnote', 'safety toggles are read-only here by design — they belong in the reviewed config file'));
}

async function openSettingsRefresh() {
  await refreshCatalog();
  S = await rpc('settings.get', {});
  renderSettings(); note('');
  refreshPresets(); // keep the composer preset dropdown in sync after saves
}

// ── model quick switcher (composer row) ─────────────────────────────────
// ALWAYS visible: the current model is an active choice, not a hidden one
// (hiding it when no profiles exist made the model look unconfigured —
// found in the field). Inactive profiles appear as switch options.
async function refreshModelSel() {
  try {
    S = await rpc('settings.get', {});
    modelSel.innerHTML = '';
    const cur = el('option', null, S.model + ' (current)'); cur.value = '__current__'; modelSel.appendChild(cur);
    for (const pr of (S.profiles || [])) {
      if (pr.active) continue;
      const o = el('option', null, pr.name + ' · ' + pr.model); o.value = pr.name; modelSel.appendChild(o);
    }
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
    await refreshModelSel();
  }
};
boot();
</script>
</body>
</html>
`
