//! app.rs — terminal UI state and rendering. The TUI owns nothing but its
//! own pixels: every fact it shows came from the protocol.

use crate::rpc::{Client, Notif};
use ratatui::{
    backend::CrosstermBackend,
    layout::{Constraint, Direction, Layout},
    style::{Color, Modifier, Style},
    text::{Line, Span},
    widgets::{Block, Borders, List, ListItem, Paragraph},
    Terminal,
};
use std::io::Stdout;
use std::time::{Duration, SystemTime, UNIX_EPOCH};
use unicode_width::{UnicodeWidthChar, UnicodeWidthStr};

pub struct App {
    pub client: Client,
    pub session_id: String,
    pub model: String,
    /// transcript lines (role-prefixed history + live stream)
    pub lines: Vec<Line<'static>>,
    pub input: String,
    pub status: String,
    pub turn_running: bool,
    /// lines of scrollback from the bottom (0 = follow the stream)
    pub scroll_back: u16,
    /// pending approval: (tool, args summary) — y/a/n keys answer it
    pub approval: Option<(String, String)>,
    /// telemetry (v1.0): rolling tok/s and context estimate vs window
    pub tok_per_sec: f64,
    pub context_tokens: i64,
    pub window_tokens: i64,
    stream_buf: String,
}

fn now_key() -> String {
    let n = SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .unwrap_or_default()
        .as_nanos();
    format!("tui-{n}")
}

impl App {
    pub fn new(client: Client, session_id: String, snapshot: Option<serde_json::Value>, model: String) -> App {
        let mut lines = Vec::new();
        if let Some(snap) = &snapshot {
            if let Some(msgs) = snap.get("messages").and_then(|m| m.as_array()) {
                for m in msgs {
                    let role = m.get("role").and_then(|r| r.as_str()).unwrap_or("?").to_string();
                    let content = m.get("content").and_then(|c| c.as_str()).unwrap_or("").to_string();
                    let summary = m.get("summary").and_then(|s| s.as_bool()).unwrap_or(false);
                    if content.is_empty() {
                        continue;
                    }
                    let prefix = if summary {
                        "▸ summary"
                    } else {
                        match role.as_str() {
                            "user" => "you",
                            "assistant" => "omni",
                            "tool" => "tool",
                            other => other,
                        }
                    };
                    for (i, ln) in content.lines().enumerate() {
                        if i == 0 {
                            lines.push(Line::from(vec![
                                Span::styled(format!("{prefix:>8} "), Style::default().fg(Color::DarkGray)),
                                Span::raw(ln.to_string()),
                            ]));
                        } else {
                            lines.push(Line::from(vec![
                                Span::styled("        ", Style::default().fg(Color::DarkGray)),
                                Span::raw(ln.to_string()),
                            ]));
                        }
                    }
                }
            }
        }
        lines.push(Line::from(Span::styled(
            "─ connected — type a task, Enter to run, Ctrl-C interrupts a running turn, Esc quits ─",
            Style::default().fg(Color::DarkGray),
        )));
        App {
            client,
            session_id,
            model,
            lines,
            input: String::new(),
            status: "idle".into(),
            turn_running: false,
            scroll_back: 0,
            approval: None,
            tok_per_sec: 0.0,
            context_tokens: 0,
            window_tokens: 0,
            stream_buf: String::new(),
        }
    }

    pub fn push(&mut self, prefix: &str, text: &str, dim: bool) {
        for (i, ln) in text.lines().enumerate() {
            if i == 0 && !prefix.is_empty() {
                self.lines.push(Line::from(vec![
                    Span::styled(format!("{prefix:>8} "), Style::default().fg(Color::DarkGray)),
                    if dim {
                        Span::styled(ln.to_string(), Style::default().fg(Color::DarkGray))
                    } else {
                        Span::raw(ln.to_string())
                    },
                ]));
            } else {
                self.lines.push(Line::from(vec![
                    Span::styled("        ", Style::default().fg(Color::DarkGray)),
                    if dim {
                        Span::styled(ln.to_string(), Style::default().fg(Color::DarkGray))
                    } else {
                        Span::raw(ln.to_string())
                    },
                ]));
            }
        }
    }

    fn push_stream(&mut self, text: &str) {
        // streaming text appends to the current open stream line
        if self.stream_buf.is_empty() {
            self.lines.push(Line::from(vec![
                Span::styled("   omni ", Style::default().fg(Color::DarkGray)),
                Span::raw(text.to_string()),
            ]));
        } else if let Some(last) = self.lines.last_mut() {
            last.spans.push(Span::raw(text.to_string()));
        }
        self.stream_buf.push_str(text);
    }

    fn close_stream(&mut self) {
        if !self.stream_buf.is_empty() {
            self.lines.push(Line::from(Span::raw(String::new())));
        }
        self.stream_buf.clear();
    }

    /// Scrolling: the viewport is anchored to the bottom when scroll_back is
    /// 0 (auto-follow); PageUp/PageDown move the window. New content never
    /// yanks the view while the user is scrolled up.
    pub fn page_up(&mut self) {
        self.scroll_back = self.scroll_back.saturating_add(10);
    }

    pub fn page_down(&mut self) {
        self.scroll_back = self.scroll_back.saturating_sub(10);
    }

    /// Drain pending notifications; returns exit signal on turn error.
    pub fn drain_notifs(&mut self) {
        const MAX_PER_TICK: usize = 512;
        for _ in 0..MAX_PER_TICK {
            match self.client.notifs.try_recv() {
                Ok(notif) => match notif {
                    Notif::Delta { text } => self.push_stream(&text),
                    Notif::Reasoning { .. } => {} // hidden in v0.3 TUI
                    Notif::ToolStart { name, args_preview } => {
                        self.close_stream();
                        self.push("▸", &format!("{name} {args_preview}"), false);
                    }
                    Notif::ToolDone { name, result_preview, duration_ms } => {
                        let prev: String = result_preview.lines().next().unwrap_or("").to_string();
                        let prev = if prev.chars().count() > 100 {
                            format!("{}…", prev.chars().take(100).collect::<String>())
                        } else {
                            prev
                        };
                        self.push(
                            "✓",
                            &format!("{name} {duration_ms}ms {prev}"),
                            true,
                        );
                    }
                    Notif::Compacted { evicted, kept } => {
                        self.close_stream();
                        self.push("▸", &format!("compacted: {evicted} messages folded into summary, {kept} kept"), true);
                    }
                    Notif::TurnComplete { reason, error } => {
                        self.close_stream();
                        self.turn_running = false;
                        self.approval = None;
                        self.status = match (&reason[..], &error) {
                            ("done", _) => "idle".into(),
                            ("interrupted", _) => "interrupted — history kept".into(),
                            ("max_steps", _) => "step budget reached".into(),
                            (_, Some(e)) => format!("error: {e}"),
                            (r, _) => format!("ended: {r}"),
                        };
                    }
                    Notif::ApprovalRequest { tool, summary, pending } => {
                        if pending {
                            // reconnect notice without details: the server will
                            // re-broadcast with details if one is truly waiting
                            self.push("▸", "an approval is pending on the server", true);
                        } else {
                            self.approval = Some((tool.clone(), summary.clone()));
                            self.push("▸", &format!("approval needed: {tool} {summary} — [y] once, [a] session, [n] deny"), false);
                        }
                    }
                    Notif::Usage { context_tokens, window_tokens, out_tokens, tok_per_sec } => {
                        self.tok_per_sec = tok_per_sec;
                        self.context_tokens = context_tokens;
                        self.window_tokens = window_tokens;
                        let _ = out_tokens;
                    }
                    Notif::DiffPreview { path, diff, truncated } => {
                        self.close_stream();
                        self.push("◇", &format!("diff {path}{}", if truncated { " (capped)" } else { "" }), true);
                        for ln in diff.lines() {
                            self.push("", ln, true);
                        }
                    }
                    Notif::JobOutput { job_id, chunk } => {
                        for ln in chunk.lines() {
                            self.push(&format!("[{job_id}]"), ln, true);
                        }
                    }
                    Notif::Unknown(m) => {
                        self.push("▸", &format!("(unhandled notification: {m})"), true);
                    }
                },
                Err(_) => break,
            }
        }
    }

    pub fn submit(&mut self) -> Result<(), String> {
        let text = self.input.trim().to_string();
        if text.is_empty() || self.turn_running {
            return Ok(());
        }
        self.client
            .turn_submit(&self.session_id, &text, &now_key())?;
        self.input.clear();
        self.push("    you", &text, false);
        self.turn_running = true;
        self.status = "running… (Ctrl-C to interrupt)".into();
        Ok(())
    }

    /// Answer the pending approval (allow_once | allow_session | deny).
    pub fn respond_approval(&mut self, decision: &str) {
        if self.approval.is_none() {
            return;
        }
        match self.client.approval_respond(decision, &self.session_id) {
            Ok(true) => self.push("▸", &format!("approval: {decision}"), true),
            Ok(false) => {
                self.push("▸", "no approval was pending", true);
                self.approval = None;
            }
            Err(e) => self.push("▸", &format!("approval failed: {e}"), true),
        }
        self.approval = None;
    }
}

/// Split `s` so the first part fits `max_w` display columns (CJK-aware).
fn split_at_width(s: &str, max_w: usize) -> (&str, &str) {
    let mut w = 0usize;
    for (i, ch) in s.char_indices() {
        let cw = ch.width().unwrap_or(0);
        if w + cw > max_w {
            return (&s[..i], &s[i..]);
        }
        w += cw;
    }
    (s, "")
}

/// Word-wrap one styled line to `width` display columns. Greedy: break at
/// whitespace runs (dropped at the wrap point), hard-break words longer than
/// a full row. Every returned row is guaranteed ≤ width, and the row count
/// is exact — the renderer draws these rows verbatim, so scrollback
/// math stays bottom-anchored (no estimate drift).
pub(crate) fn wrap_line(line: &Line<'static>, width: usize) -> Vec<Line<'static>> {
    if width == 0 || line.width() <= width {
        return vec![line.clone()];
    }
    let mut rows: Vec<Vec<Span<'static>>> = Vec::new();
    let mut cur: Vec<Span<'static>> = Vec::new();
    let mut cur_w = 0usize;

    macro_rules! flush {
        () => {
            rows.push(std::mem::take(&mut cur));
            cur_w = 0;
        };
    }

    for span in &line.spans {
        let style = span.style;
        let mut it: &str = &span.content;
        while !it.is_empty() {
            let is_space = it.starts_with(|c: char| c.is_whitespace());
            let end = it
                .find(|c: char| c.is_whitespace() != is_space)
                .unwrap_or(it.len());
            let (tok, rest) = it.split_at(end);
            it = rest;

            if is_space {
                let sw = tok.width();
                if cur_w + sw <= width || cur.is_empty() && sw <= width {
                    cur.push(Span::styled(tok.to_string(), style));
                    cur_w += sw;
                } // else: drop the separator at the wrap point
                continue;
            }

            let mut word = tok;
            loop {
                let room = width - cur_w.min(width);
                let ww = word.width();
                if ww <= room {
                    cur.push(Span::styled(word.to_string(), style));
                    cur_w += ww;
                    break;
                }
                if cur_w == 0 {
                    // word longer than a full row: hard-break
                    let (head, tail) = split_at_width(word, width);
                    cur.push(Span::styled(head.to_string(), style));
                    flush!();
                    word = tail;
                    if word.is_empty() {
                        break;
                    }
                    continue;
                }
                flush!(); // retry the word on a fresh row
            }
        }
    }
    if !cur.is_empty() || rows.is_empty() {
        rows.push(cur);
    }
    rows.into_iter().map(Line::from).collect()
}

/// One full-frame render. The transcript pane is word-wrapped with an exact
/// bottom-anchored viewport: walk logical lines from the newest, wrapping
/// each, until `pane height + scroll_back` visual rows are collected, then
/// slice. PageUp/PageDown scroll in visual rows; new content never yanks
/// the view while scrolled up.
/// fmt_k renders token counts compactly (1234 → "1.2k", 1048576 → "1.0M").
fn fmt_k(n: i64) -> String {
    if n >= 1_000_000 {
        format!("{:.1}M", n as f64 / 1_000_000.0)
    } else if n >= 1_000 {
        format!("{:.1}k", n as f64 / 1_000.0)
    } else {
        format!("{n}")
    }
}

/// The wrapped visual window: newest `h + scroll_back` rows, oldest first.
/// Pure so the bottom-anchored contract stays unit-tested.
fn collect_window(
    lines: &[Line<'static>],
    width: usize,
    height: usize,
    scroll_back: usize,
) -> Vec<Line<'static>> {
    let need = height.saturating_add(scroll_back);
    let mut window: Vec<Line<'static>> = Vec::new();
    let mut i = lines.len();
    while i > 0 && window.len() < need {
        i -= 1;
        let mut rows = wrap_line(&lines[i], width);
        rows.reverse();
        window.extend(rows);
    }
    window.reverse();
    window
}

pub fn render(t: &mut Terminal<CrosstermBackend<Stdout>>, app: &mut App) -> std::io::Result<()> {
    t.draw(|f| {
        let chunks = Layout::default()
            .direction(Direction::Vertical)
            .constraints([Constraint::Min(1), Constraint::Length(3)])
            .split(f.area());
        let pane = chunks[0];
        let w = pane.width as usize;
        let h = pane.height as usize;

        let window = collect_window(&app.lines, w, h, app.scroll_back as usize);
        let total = window.len();
        let end = total.saturating_sub(app.scroll_back as usize).max(h.min(total));
        let start = end.saturating_sub(h);
        let visible_rows: Vec<Line<'static>> = window[start..end].to_vec();

        let para = Paragraph::new(visible_rows)
            .block(Block::default().borders(Borders::NONE));
        f.render_widget(para, pane);

        let input_line = Line::from(vec![
            Span::styled(" you › ", Style::default().fg(Color::Green).add_modifier(Modifier::BOLD)),
            Span::raw(app.input.clone()),
        ]);
        let title = if let Some((tool, summary)) = &app.approval {
            Span::styled(
                format!(" ⚠ APPROVAL {tool} {summary} — [y] once  [a] session  [n] deny "),
                Style::default().fg(Color::Red).add_modifier(Modifier::BOLD),
            )
        } else {
            let telemetry = if app.tok_per_sec > 0.0 {
                format!(" · {:.1} tok/s · ctx {}/{}", app.tok_per_sec, fmt_k(app.context_tokens), fmt_k(app.window_tokens))
            } else {
                String::new()
            };
            let scroll_hint = if app.scroll_back > 0 {
                format!(" · scrollback {} rows (PgDn to follow)", app.scroll_back)
            } else {
                String::new()
            };
            Span::styled(
                format!(" {} · {}{}{} ", app.model, app.status, telemetry, scroll_hint),
                Style::default().fg(Color::DarkGray),
            )
        };
        // horizontal auto-scroll keeps the typing cursor visible on long inputs
        let inner_w = chunks[1].width.saturating_sub(2) as usize;
        let scroll_x = input_line.width().saturating_sub(inner_w) as u16;
        let input = Paragraph::new(input_line)
            .block(Block::default().borders(Borders::TOP).title(title))
            .scroll((0, scroll_x));
        f.render_widget(input, chunks[1]);
    })?;
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    fn line(s: &str) -> Line<'static> {
        Line::from(s.to_string())
    }

    #[test]
    fn wrap_short_lines_pass_through() {
        let rows = wrap_line(&line("hello"), 80);
        assert_eq!(rows.len(), 1);
        assert_eq!(rows[0].width(), 5);
    }

    #[test]
    fn wrap_breaks_at_words_and_drops_separators() {
        // "alpha beta gamma" at width 10 → "alpha beta" / "gamma"
        let rows = wrap_line(&line("alpha beta gamma"), 10);
        assert_eq!(rows.len(), 2);
        assert_eq!(rows[0].spans.iter().map(|s| s.content.as_ref()).collect::<String>(), "alpha beta");
        assert_eq!(rows[1].spans.iter().map(|s| s.content.as_ref()).collect::<String>(), "gamma");
        for r in &rows {
            assert!(r.width() <= 10, "row overflow: {}", r.width());
        }
    }

    #[test]
    fn wrap_hard_breaks_words_longer_than_a_row() {
        let rows = wrap_line(&line("xxxxxxxxxxxxxxxxxxxx"), 6); // 20 x's
        assert_eq!(rows.len(), 4); // 6+6+6+2
        assert_eq!(rows[0].width(), 6);
        assert_eq!(rows[3].width(), 2);
    }

    #[test]
    fn wrap_counts_cjk_widths() {
        // 6 CJK chars = 12 columns → two rows at width 8 (5 chars fit? 5*2=10 >8 → 4 chars per row)
        let rows = wrap_line(&line("你好世界再见吗"), 8);
        assert_eq!(rows.len(), 2);
        assert_eq!(rows[0].width(), 8);
    }

    #[test]
    fn wrap_preserves_styles_across_rows() {
        let styled = Line::from(vec![
            Span::styled("prefix ".to_string(), Style::default().fg(Color::Red)),
            Span::raw("and a long continuation that must wrap somewhere"),
        ]);
        let rows = wrap_line(&styled, 20);
        assert!(rows.len() >= 2);
        assert_eq!(rows[0].spans[0].style.fg, Some(Color::Red));
    }

    #[test]
    fn viewport_anchors_to_bottom_and_reaches_top() {
        // 30 logical lines, 3 rows each after wrapping at width 5 ("x x x")
        let lines: Vec<Line<'static>> = (0..30).map(|i| line(&format!("line{} more", i))).collect();
        let window = collect_window(&lines, 20, 5, 0);
        assert_eq!(window.len(), 5, "follow mode shows exactly the pane height");
        let last = window[4].spans.iter().map(|s| s.content.as_ref()).collect::<String>();
        assert!(last.contains("line29"), "newest logical line must be visible: {last}");

        // scrolled up: the window extends further back
        let window2 = collect_window(&lines, 20, 5, 10);
        assert_eq!(window2.len(), 15);
        // huge scrollback reaches the first logical line
        let window3 = collect_window(&lines, 20, 5, u16::MAX as usize);
        let first = window3[0].spans.iter().map(|s| s.content.as_ref()).collect::<String>();
        assert!(first.contains("line0"), "top of history must be reachable: {first}");
        // regression for the v0.3 empty-pane bug: never produce a window past the end
        assert!(!window.is_empty());
    }

    #[test]
    fn long_lines_wrap_inside_the_window() {
        let long = "y".repeat(200);
        let lines = vec![line(&long)];
        let window = collect_window(&lines, 20, 5, 0);
        assert!(!window.is_empty());
        for r in &window {
            assert!(r.width() <= 20, "unwrapped row of width {}", r.width());
        }
    }
}

/// The picker shown before a session is chosen: sessions + [new].
pub fn pick_session(
    t: &mut Terminal<CrosstermBackend<Stdout>>,
    client: &Client,
) -> Result<String, String> {
    let mut sessions = client.session_list()?;
    sessions.reverse(); // newest first
    let mut selected = 0usize;
    loop {
        let items: Vec<ListItem> = std::iter::once(ListItem::new(Line::from(Span::styled(
            "  ▸ start a new session",
            Style::default().fg(Color::Green),
        ))))
        .chain(sessions.iter().map(|(id, task)| {
            ListItem::new(Line::from(Span::raw(format!("    {id}  {task}"))))
        }))
        .collect();

        t.draw(|f| {
            let area = f.area();
            let block = Block::default()
                .borders(Borders::ALL)
                .title(" omni — pick a session (↑/↓, Enter; Esc quits) ");
            let list = List::new(items.clone()).block(block);
            f.render_widget(list, area);
        })
        .map_err(|e| e.to_string())?;

        if crossterm::event::poll(Duration::from_millis(120)).map_err(|e| e.to_string())? {
            if let crossterm::event::Event::Key(k) = crossterm::event::read().map_err(|e| e.to_string())? {
                use crossterm::event::{KeyCode, KeyModifiers};
                if k.kind != crossterm::event::KeyEventKind::Press {
                    return pick_session(t, client); // release/repeat: keep polling
                }
                match (k.code, k.modifiers) {
                    (KeyCode::Char('c'), KeyModifiers::CONTROL) => return Err("quit".into()),
                    (KeyCode::Esc, _) => return Err("quit".into()),
                    (KeyCode::Up, _) | (KeyCode::Char('k'), _) => {
                        selected = selected.saturating_sub(1)
                    }
                    (KeyCode::Down, _) | (KeyCode::Char('j'), _) => {
                        if selected < sessions.len() {
                            selected += 1;
                        }
                    }
                    (KeyCode::Enter, _) => {
                        return if selected == 0 {
                            client.session_new()
                        } else {
                            Ok(sessions[selected - 1].0.clone())
                        };
                    }
                    _ => {}
                }
            }
        }
    }
}
