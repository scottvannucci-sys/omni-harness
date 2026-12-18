//! omni-tui — the terminal client of the omni harness. Connects to
//! `omni serve --tcp <addr>`, renders the stream, never owns agent state.

mod app;
mod rpc;

use app::App;
use crossterm::{
    event::{self, Event, KeyCode, KeyModifiers},
    terminal::{disable_raw_mode, enable_raw_mode, EnterAlternateScreen, LeaveAlternateScreen},
    ExecutableCommand,
};
use ratatui::{backend::CrosstermBackend, Terminal};
use std::io::stdout;
use std::time::Duration;

fn main() {
    let args: Vec<String> = std::env::args().collect();
    let mut addr: Option<String> = None;
    let mut probe = false;
    let mut i = 1;
    while i < args.len() {
        match args[i].as_str() {
            "--addr" => {
                i += 1;
                addr = args.get(i).cloned();
            }
            "--probe" => probe = true,
            other => {
                if addr.is_none() && !other.starts_with('-') {
                    addr = Some(other.to_string());
                }
            }
        }
        i += 1;
    }
    let addr = addr.unwrap_or_else(|| "127.0.0.1:8421".to_string());

    let code = match run(&addr, probe) {
        Ok(()) => 0,
        Err(e) => {
            eprintln!("omni-tui: {e}");
            1
        }
    };
    std::process::exit(code);
}

fn run(addr: &str, probe: bool) -> Result<(), String> {
    let client = rpc::Client::connect(addr)?;
    let init = client.initialize("omni-tui")?;
    let model = init
        .get("model")
        .and_then(|m| m.as_str())
        .unwrap_or("?")
        .to_string();

    if probe {
        // headless verification mode: handshake only, print, exit
        println!("omni-tui probe: connected to {addr}, protocol {} server {} model {}",
            init.get("protocol").and_then(|p| p.as_i64()).unwrap_or(0),
            init.get("server").and_then(|s| s.as_str()).unwrap_or("?"),
            model);
        return Ok(());
    }

    // terminal setup
    enable_raw_mode().map_err(|e| e.to_string())?;
    stdout().execute(EnterAlternateScreen).map_err(|e| e.to_string())?;
    let backend = CrosstermBackend::new(stdout());
    let mut terminal = Terminal::new(backend).map_err(|e| e.to_string())?;

    let result = run_tui(&mut terminal, client, &model, addr);

    // teardown regardless of outcome
    disable_raw_mode().ok();
    stdout().execute(LeaveAlternateScreen).ok();
    result
}

fn run_tui(
    terminal: &mut Terminal<CrosstermBackend<std::io::Stdout>>,
    client: rpc::Client,
    model: &str,
    addr: &str,
) -> Result<(), String> {
    let session_id = app::pick_session(terminal, &client)?;
    // Filter broadcast notifications to this session before any turn begins.
    client.set_active_session(&session_id);
    // Resume opens a saved session on the server (and is harmless for a
    // freshly created one); snapshot alone only works for already-open ids.
    let resumed = client
        .session_resume(&session_id)
        .map_err(|e| format!("resume session {session_id}: {e}"))?;
    let snapshot = resumed.get("snapshot").cloned();
    let mut app = App::new(client, session_id, snapshot, model.to_string());
    let mut history: Vec<String> = Vec::new(); // submitted prompts, oldest first
    let mut history_pos: usize = 0; // 0 = not browsing
    let mut history_draft = String::new(); // in-progress input when Up was pressed
    app.push("▸", &format!("connected to {addr} — session {} ({})", app.session_id, model), true);

    loop {
        app::render(terminal, &mut app).map_err(|e| e.to_string())?;
        app.drain_notifs();

        if event::poll(Duration::from_millis(80)).map_err(|e| e.to_string())? {
            if let Event::Key(k) = event::read().map_err(|e| e.to_string())? {
                // Windows terminals deliver press AND release events; handling
                // both doubled every keystroke. Act on presses only.
                if k.kind != crossterm::event::KeyEventKind::Press {
                    continue;
                }
                match (k.code, k.modifiers) {
                    (KeyCode::Char('c'), KeyModifiers::CONTROL) => {
                        if app.turn_running {
                            let _ = app.client.turn_interrupt(&app.session_id);
                            app.push("▸", "interrupting at the next tool boundary…", true);
                        } else {
                            return Ok(());
                        }
                    }
                    (KeyCode::PageUp, _) => app.page_up(),
                    (KeyCode::PageDown, _) => app.page_down(),
                    (KeyCode::Up, _) => {
                        // recall earlier prompts (when not mid-multiline)
                        if !history.is_empty() {
                            if history_pos == 0 {
                                history_draft = app.input.clone();
                            }
                            history_pos = (history_pos + 1).min(history.len());
                            app.input = history[history.len() - history_pos].clone();
                        }
                    }
                    (KeyCode::Down, _) => {
                        if history_pos > 0 {
                            history_pos -= 1;
                            app.input = if history_pos == 0 {
                                history_draft.clone()
                            } else {
                                history[history.len() - history_pos].clone()
                            };
                        }
                    }
                    // while an approval is pending, y/a/n answer it and
                    // everything else is ignored (Ctrl-C still interrupts)
                    _ if app.approval.is_some() => match k.code {
                        KeyCode::Char('y') => app.respond_approval("allow_once"),
                        KeyCode::Char('a') => app.respond_approval("allow_session"),
                        KeyCode::Char('n') => app.respond_approval("deny"),
                        _ => {}
                    },
                    (KeyCode::Esc, _) => return Ok(()),
                    (KeyCode::Enter, _) => {
                        let text = app.input.trim().to_string();
                        if let Err(e) = app.submit() {
                            app.push("▸", &format!("error: {e}"), true);
                        } else if !text.is_empty() {
                            // record only on successful submit; reset recall position
                            if history.last().map(|h| h.as_str()) != Some(text.as_str()) {
                                history.push(text);
                            }
                            if history.len() > 100 {
                                history.remove(0);
                            }
                            history_pos = 0;
                            history_draft.clear();
                        }
                    }
                    (KeyCode::Backspace, _) => {
                        app.input.pop();
                    }
                    (KeyCode::Char(ch), m) => {
                        if m.is_empty() || m == KeyModifiers::SHIFT {
                            app.input.push(ch);
                        }
                    }
                    _ => {}
                }
            }
        }
    }
}
