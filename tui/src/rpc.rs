//! rpc.rs — the omni JSON-RPC client: newline-delimited frames over TCP,
//! a reader thread routing replies to callers and notifications to the app.
//! Mirrors internal/ipc/client.go (the Go reference implementation).

use serde_json::{json, Value};
use std::collections::HashMap;
use std::io::{BufRead, BufReader, Write};
use std::net::TcpStream;
use std::sync::mpsc::{channel, Receiver, Sender};
use std::sync::{Arc, Mutex};

pub const PROTOCOL_VERSION: i64 = 1;

/// Server→client notifications, decoded.
#[derive(Debug, Clone)]
pub enum Notif {
    Delta { text: String },
    /// Reasoning stream is received but hidden by the v0.3 UI.
    Reasoning {
        #[allow(dead_code)]
        text: String,
    },
    ToolStart { name: String, args_preview: String },
    ToolDone { name: String, result_preview: String, duration_ms: i64 },
    Compacted { evicted: i64, kept: i64 },
    TurnComplete { reason: String, error: Option<String> },
    ApprovalRequest { tool: String, summary: String, pending: bool },
    /// Step telemetry (v1.0): tok/s EMA + context estimate vs window.
    Usage { context_tokens: i64, window_tokens: i64, out_tokens: i64, tok_per_sec: f64 },
    /// Unified diff of a file change, before it is applied (v1.1).
    DiffPreview { path: String, diff: String, truncated: bool },
    /// Streaming background-job output (v1.1).
    JobOutput { job_id: String, chunk: String },
    Unknown(String),
}

pub struct Client {
    writer: Mutex<TcpStream>,
    next_id: Mutex<i64>,
    pending: Arc<Mutex<HashMap<String, Sender<Result<Value, String>>>>>,
    /// When set, notifications tagged with another session are discarded, so
    /// concurrent GUI tabs/workers cannot leak tool rows or clear our state.
    active_session: Arc<Mutex<Option<String>>>,
    pub notifs: Receiver<Notif>,
}

impl Client {
    /// Connect and start the reader thread.
    pub fn connect(addr: &str) -> Result<Client, String> {
        let stream = TcpStream::connect(addr).map_err(|e| format!("connect {addr}: {e}"))?;
        let writer = stream.try_clone().map_err(|e| format!("clone stream: {e}"))?;
        let (notif_tx, notif_rx) = channel();
        let pending: Arc<Mutex<HashMap<String, Sender<Result<Value, String>>>>> =
            Arc::new(Mutex::new(HashMap::new()));
        let active_session: Arc<Mutex<Option<String>>> = Arc::new(Mutex::new(None));

        let reader_pending = Arc::clone(&pending);
        let reader_active = Arc::clone(&active_session);
        std::thread::spawn(move || {
            let mut reader = BufReader::new(stream);
            let mut line = String::new();
            loop {
                line.clear();
                match reader.read_line(&mut line) {
                    Ok(0) | Err(_) => {
                        // connection closed: fail every pending call
                        let mut map = reader_pending.lock().unwrap();
                        for (_, tx) in map.drain() {
                            let _ = tx.send(Err("connection closed".into()));
                        }
                        return;
                    }
                    Ok(_) => {}
                }
                let trimmed = line.trim();
                if trimmed.is_empty() {
                    continue;
                }
                let v: Value = match serde_json::from_str(trimmed) {
                    Ok(v) => v,
                    Err(_) => continue,
                };
                let method = v.get("method").and_then(|m| m.as_str()).map(String::from);
                let id = v.get("id").cloned().filter(|i| !i.is_null());
                match (method, id) {
                    (Some(m), None) => {
                        let params = v.get("params").cloned().unwrap_or(Value::Null);
                        if let Ok(guard) = reader_active.lock() {
                            if let Some(active) = guard.as_deref() {
                                // Rendered turn/tool/approval/usage events are
                                // session-scoped. Background job output is
                                // emitted workspace-wide (session-less) by the
                                // server today, so keep relaying that one.
                                let tagged = params
                                    .get("sessionId")
                                    .and_then(|s| s.as_str())
                                    .map(|s| s == active)
                                    .unwrap_or(false);
                                let workspace_job = m == "job.output"
                                    && params.get("sessionId").and_then(|s| s.as_str()).unwrap_or("").is_empty();
                                if !tagged && !workspace_job {
                                    continue;
                                }
                            }
                        }
                        let _ = notif_tx.send(decode_notif(&m, &params));
                    }
                    (_, Some(id)) => {
                        let key = id.to_string();
                        let reply = if let Some(err) = v.get("error") {
                            let msg = err
                                .get("message")
                                .and_then(|m| m.as_str())
                                .unwrap_or("rpc error")
                                .to_string();
                            Err(msg)
                        } else {
                            Ok(v.get("result").cloned().unwrap_or(Value::Null))
                        };
                        let tx = reader_pending.lock().unwrap().remove(&key);
                        if let Some(tx) = tx {
                            let _ = tx.send(reply);
                        }
                    }
                    (None, None) => {}
                }
            }
        });

        Ok(Client {
            writer: Mutex::new(writer),
            next_id: Mutex::new(0),
            pending,
            active_session,
            notifs: notif_rx,
        })
    }

    /// Restrict incoming notifications to one session. Call before submitting.
    pub fn set_active_session(&self, session_id: &str) {
        if let Ok(mut guard) = self.active_session.lock() {
            *guard = Some(session_id.to_string());
        }
    }

    /// One blocking request→reply round trip.
    pub fn call(&self, method: &str, params: Value) -> Result<Value, String> {
        let id = {
            let mut n = self.next_id.lock().unwrap();
            *n += 1;
            *n
        };
        let key = id.to_string();
        let (tx, rx) = channel();
        self.pending.lock().unwrap().insert(key.clone(), tx);

        let frame = json!({"jsonrpc": "2.0", "id": id, "method": method, "params": params});
        {
            let mut w = self.writer.lock().unwrap();
            if let Err(e) = writeln!(w, "{frame}") {
                self.pending.lock().unwrap().remove(&key);
                return Err(format!("write failed: {e}"));
            }
            let _ = w.flush();
        }
        rx.recv().map_err(|_| "reader thread died".to_string())?
    }

    pub fn initialize(&self, client: &str) -> Result<Value, String> {
        let mut params = json!({"protocol": PROTOCOL_VERSION, "client": client});
        if let Some(token) = load_token() {
            params["token"] = Value::String(token);
        }
        self.call(
            "initialize",
            params,
        )
    }

    pub fn session_list(&self) -> Result<Vec<(String, String)>, String> {
        let v = self.call("session.list", json!({}))?;
        let mut out = Vec::new();
        if let Some(list) = v.get("sessions").and_then(|s| s.as_array()) {
            for s in list {
                let id = s.get("id").and_then(|x| x.as_str()).unwrap_or("").to_string();
                let task = s
                    .get("firstTask")
                    .and_then(|x| x.as_str())
                    .unwrap_or("")
                    .to_string();
                out.push((id, task));
            }
        }
        Ok(out)
    }

    pub fn session_new(&self) -> Result<String, String> {
        let v = self.call("session.new", json!({}))?;
        Ok(v.get("sessionId")
            .and_then(|x| x.as_str())
            .unwrap_or("")
            .to_string())
    }

    /// Reconnect path: resume a saved session on a fresh connection (the
    /// server then broadcasts the running turn's stream to this client).
    pub fn session_resume(&self, id: &str) -> Result<Value, String> {
        self.call("session.resume", json!({"sessionId": id}))
    }

    pub fn turn_submit(&self, session_id: &str, text: &str, key: &str) -> Result<(), String> {
        self.call(
            "turn.submit",
            json!({"sessionId": session_id, "text": text, "idempotencyKey": key}),
        )
        .map(|_| ())
    }

    pub fn turn_interrupt(&self, session_id: &str) -> Result<bool, String> {
        let v = self.call("turn.interrupt", json!({"sessionId": session_id}))?;
        Ok(v.as_bool().unwrap_or(false))
    }

    /// Answer a pending approval request (allow_once | allow_session | deny).
    pub fn approval_respond(&self, decision: &str, session_id: &str) -> Result<bool, String> {
        let v = self.call("approval.respond", json!({"decision": decision, "sessionId": session_id}))?;
        Ok(v.get("delivered").and_then(|d| d.as_bool()).unwrap_or(false))
    }

}

/// Raw TCP carries the same random token as HTTP. Prefer an explicit
/// OMNI_TOKEN, otherwise read the owner-only file printed by `omni serve`.
fn load_token() -> Option<String> {
    if let Ok(t) = std::env::var("OMNI_TOKEN") {
        let t = t.trim().to_string();
        if !t.is_empty() {
            return Some(t);
        }
    }
    let home = std::env::var("USERPROFILE")
        .or_else(|_| std::env::var("HOME"))
        .ok()?;
    let mut path = std::path::PathBuf::from(home);
    path.push(".omni-harness");
    path.push("http-token");
    let t = std::fs::read_to_string(path).ok()?;
    let t = t.trim().to_string();
    (!t.is_empty()).then_some(t)
}

fn decode_notif(method: &str, params: &Value) -> Notif {
    let s = |k: &str| {
        params
            .get(k)
            .and_then(|v| v.as_str())
            .unwrap_or("")
            .to_string()
    };
    let n = |k: &str| params.get(k).and_then(|v| v.as_i64()).unwrap_or(0);
    match method {
        "stream.delta" => Notif::Delta { text: s("text") },
        "stream.reasoning" => Notif::Reasoning { text: s("text") },
        "tool.event" => {
            let phase = params.get("phase").and_then(|v| v.as_str()).unwrap_or("");
            if phase == "start" {
                Notif::ToolStart { name: s("name"), args_preview: s("argsPreview") }
            } else if phase == "preview" {
                Notif::DiffPreview {
                    path: s("path"),
                    diff: s("diff"),
                    truncated: params.get("truncated").and_then(|v| v.as_bool()).unwrap_or(false),
                }
            } else {
                Notif::ToolDone {
                    name: s("name"),
                    result_preview: s("resultPreview"),
                    duration_ms: n("durationMs"),
                }
            }
        }
        "compacted" => Notif::Compacted { evicted: n("evicted"), kept: n("kept") },
        "turn.complete" => Notif::TurnComplete {
            reason: s("reason"),
            error: params.get("error").and_then(|v| v.as_str()).map(String::from),
        },
        "approval.request" => Notif::ApprovalRequest {
            tool: s("tool"),
            summary: s("summary"),
            pending: params.get("status").and_then(|v| v.as_str()) == Some("pending"),
        },
        "usage" => Notif::Usage {
            context_tokens: n("contextTokens"),
            window_tokens: n("windowTokens"),
            out_tokens: n("outTokens"),
            tok_per_sec: params.get("tokPerSec").and_then(|v| v.as_f64()).unwrap_or(0.0),
        },
        "job.output" => Notif::JobOutput { job_id: s("jobId"), chunk: s("chunk") },
        other => Notif::Unknown(other.to_string()),
    }
}

// ---- tests against a fake in-process server ----

#[cfg(test)]
mod tests {
    use super::*;
    use std::io::{BufRead, BufReader, Write};
    use std::net::TcpListener;

    /// Fake omni server: looping request handler — handshake (with mismatch
    /// errors staying on the connection), then scripted turn notifications.
    fn fake_server() -> String {
        let ln = TcpListener::bind("127.0.0.1:0").unwrap();
        let addr = ln.local_addr().unwrap().to_string();
        std::thread::spawn(move || {
            let (conn, _) = ln.accept().unwrap();
            let mut w = conn.try_clone().unwrap();
            let mut r = BufReader::new(conn);
            let mut line = String::new();
            loop {
                line.clear();
                if r.read_line(&mut line).unwrap_or(0) == 0 {
                    return;
                }
                let req: Value = match serde_json::from_str(line.trim()) {
                    Ok(v) => v,
                    Err(_) => continue,
                };
                let id = req["id"].clone();
                match req["method"].as_str().unwrap_or("") {
                    "initialize" => {
                        if req["params"]["protocol"].as_i64() == Some(PROTOCOL_VERSION) {
                            writeln!(w, "{}",
                                json!({"jsonrpc":"2.0","id":id,"result":{"protocol":1,"server":"fake","model":"m"}})
                            ).unwrap();
                        } else {
                            writeln!(w, "{}",
                                json!({"jsonrpc":"2.0","id":id,"error":{"code":-32000,"message":"protocol mismatch"}})
                            ).unwrap();
                        }
                    }
                    "turn.submit" => {
                        writeln!(w, "{}", json!({"jsonrpc":"2.0","id":id,"result":{"accepted":true}})).unwrap();
                        writeln!(w, "{}", json!({"jsonrpc":"2.0","method":"tool.event","params":{"phase":"start","name":"read_file","argsPreview":"{\"path\":\"x\"}"}})).unwrap();
                        writeln!(w, "{}", json!({"jsonrpc":"2.0","method":"stream.delta","params":{"text":"hel"}})).unwrap();
                        writeln!(w, "{}", json!({"jsonrpc":"2.0","method":"stream.delta","params":{"text":"lo"}})).unwrap();
                        writeln!(w, "{}", json!({"jsonrpc":"2.0","method":"turn.complete","params":{"reason":"done","tokensIn":10,"tokensOut":3,"durationMs":42}})).unwrap();
                    }
                    _ => {
                        writeln!(w, "{}",
                            json!({"jsonrpc":"2.0","id":id,"error":{"code":-32601,"message":"unknown"}})
                        ).unwrap();
                    }
                }
            }
        });
        addr
    }

    #[test]
    fn handshake_call_and_notifications() {
        let addr = fake_server();
        let c = Client::connect(&addr).unwrap();

        let init = c.initialize("tui-test").unwrap();
        assert_eq!(init["server"], "fake");
        assert_eq!(init["model"], "m");

        // protocol mismatch surfaces as Err without killing the connection
        let bad = c.call("initialize", json!({"protocol": 999, "client": "tui-test"}));
        assert!(bad.is_err());
        assert!(c.initialize("tui-test").is_ok());

        c.turn_submit("s1", "go", "k1").unwrap();

        let mut saw_start = false;
        let mut text = String::new();
        let mut complete = None;
        let deadline = std::time::Instant::now() + std::time::Duration::from_secs(5);
        while complete.is_none() {
            assert!(std::time::Instant::now() < deadline, "timed out");
            match c.notifs.recv_timeout(std::time::Duration::from_millis(500)) {
                Ok(Notif::ToolStart { name, .. }) => {
                    assert_eq!(name, "read_file");
                    saw_start = true;
                }
                Ok(Notif::Delta { text: t }) => text.push_str(&t),
                Ok(Notif::TurnComplete { reason, .. }) => complete = Some(reason),
                Ok(_) => {}
                Err(_) => {}
            }
        }
        assert!(saw_start);
        assert_eq!(text, "hello");
        assert_eq!(complete.unwrap(), "done");
    }
}
