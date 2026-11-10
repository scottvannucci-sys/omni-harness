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
    let snapshot = client.snapshot(&session_id).ok().map(|v| {
        v.get("snapshot").cloned().unwrap_or(v)
    });
    let mut app = App::new(client, session_id, snapshot, model.to_string());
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
                            let _ = app.client.turn_interrupt();
                            app.push("▸", "interrupting at the next tool boundary…", true);
                        } else {
                            return Ok(());
                        }
                    }
                    (KeyCode::PageUp, _) => app.page_up(),
                    (KeyCode::PageDown, _) => app.page_down(),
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
                        if let Err(e) = app.submit() {
                            app.push("▸", &format!("error: {e}"), true);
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
