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

pub struct App {
    pub client: Client,
    pub session_id: String,
    pub model: String,
    /// transcript lines (role-prefixed history + live stream)
    pub lines: Vec<Line<'static>>,
    pub input: String,
    pub status: String,
    pub turn_running: bool,
    pub scroll: u16,
    /// pending approval: (tool, args summary) — y/a/n keys answer it
    pub approval: Option<(String, String)>,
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
            scroll: 0,
            approval: None,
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
        self.scroll_to_bottom();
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
        self.scroll_to_bottom();
    }

    fn close_stream(&mut self) {
        if !self.stream_buf.is_empty() {
            self.lines.push(Line::from(Span::raw(String::new())));
        }
        self.stream_buf.clear();
        self.scroll_to_bottom();
    }

    fn scroll_to_bottom(&mut self) {
        self.scroll = u16::MAX; // render clamps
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
        match self.client.approval_respond(decision) {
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

/// One full-frame render.
pub fn render(t: &mut Terminal<CrosstermBackend<Stdout>>, app: &mut App) -> std::io::Result<()> {
    let max = app.lines.len().saturating_sub(1) as u16;
    if app.scroll == u16::MAX || app.scroll > max {
        app.scroll = max;
    }
    t.draw(|f| {
        let chunks = Layout::default()
            .direction(Direction::Vertical)
            .constraints([Constraint::Min(1), Constraint::Length(3)])
            .split(f.area());
        let visible: Vec<Line> = app.lines.iter().skip(app.scroll as usize).cloned().collect();
        let para = Paragraph::new(visible)
            .block(Block::default().borders(Borders::NONE));
        f.render_widget(para, chunks[0]);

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
            Span::styled(
                format!(" {} · {} ", app.model, app.status),
                Style::default().fg(Color::DarkGray),
            )
        };
        let input = Paragraph::new(input_line)
            .block(Block::default().borders(Borders::TOP).title(title));
        f.render_widget(input, chunks[1]);
    })?;
    Ok(())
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
