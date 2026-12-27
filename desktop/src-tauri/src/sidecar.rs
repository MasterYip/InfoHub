// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT
//! Lifecycle management for the bundled or sibling Go `infohub` sidecar process.

use std::io::{self, Read, Write};
use std::net::{SocketAddr, TcpListener, TcpStream};
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::thread;
use std::time::{Duration, Instant};

#[cfg(windows)]
const CREATE_NO_WINDOW: u32 = 0x0800_0000;

/// Subcommand flavor supported by the Go `infohub` binary.
#[derive(Debug, Clone, Copy, PartialEq, Eq)]
pub enum SidecarMode {
    /// `infohub run [--config <path>] --port <port>`
    Run,
    /// `infohub --serve --port <port>`
    ServeFlag,
}

/// Configuration for launching and probing the local `infohub` sidecar.
#[derive(Debug, Clone)]
pub struct SidecarConfig {
    pub binary_path: PathBuf,
    pub config_path: Option<PathBuf>,
    pub port: u16,
    pub mode: SidecarMode,
    pub health_timeout: Duration,
    pub poll_interval: Duration,
}

impl SidecarConfig {
    pub fn new(binary_path: PathBuf, config_path: Option<PathBuf>, port: u16) -> Self {
        Self {
            binary_path,
            config_path,
            port,
            mode: SidecarMode::Run,
            health_timeout: Duration::from_secs(15),
            poll_interval: Duration::from_millis(100),
        }
    }
}

/// Running `infohub` sidecar handle; terminates its child process on drop.
pub struct Sidecar {
    child: Option<Child>,
    port: u16,
    base_url: String,
    config_path: Option<PathBuf>,
}

/// Bind an ephemeral loopback port and return it.
pub fn pick_free_port() -> io::Result<u16> {
    let listener = TcpListener::bind(("127.0.0.1", 0))?;
    Ok(listener.local_addr()?.port())
}

/// Return the loopback root URL for the given port.
pub fn app_url(port: u16) -> String {
    format!("http://127.0.0.1:{port}/")
}

/// Return the loopback health check endpoint URL for the given port.
pub fn health_url(port: u16) -> String {
    format!("http://127.0.0.1:{port}/api/health")
}

/// Build the CLI argument vector for launching the Go `infohub` binary.
pub fn build_args(config_path: Option<&Path>, port: u16, mode: SidecarMode) -> Vec<String> {
    let mut args = Vec::new();
    match mode {
        SidecarMode::Run => {
            args.push("run".to_string());
            if let Some(cfg) = config_path {
                args.push("--config".to_string());
                args.push(cfg.to_string_lossy().into_owned());
            }
            args.push("--port".to_string());
            args.push(port.to_string());
        }
        SidecarMode::ServeFlag => {
            args.push("--serve".to_string());
            if let Some(cfg) = config_path {
                args.push("--config".to_string());
                args.push(cfg.to_string_lossy().into_owned());
            }
            args.push("--port".to_string());
            args.push(port.to_string());
        }
    }
    args
}

/// Candidate executable filenames for the Go sidecar on the current OS.
pub fn candidate_binary_names() -> &'static [&'static str] {
    #[cfg(windows)]
    {
        &["infohub.exe", "InfoHub-go.exe", "infohub-x86_64-pc-windows-msvc.exe"]
    }
    #[cfg(not(windows))]
    {
        &["infohub", "infohub-x86_64-unknown-linux-gnu", "infohub-aarch64-apple-darwin"]
    }
}

/// Locate the Go `infohub` binary from explicit path, sibling exe dir, or `PATH`.
pub fn resolve_binary(explicit: Option<&Path>, exe_dir: Option<&Path>) -> Option<PathBuf> {
    if let Some(path) = explicit {
        if path.is_file() {
            return Some(path.to_path_buf());
        }
    }
    if let Some(dir) = exe_dir {
        for name in candidate_binary_names() {
            let candidate = dir.join(name);
            if candidate.is_file() {
                return Some(candidate);
            }
            let nested = dir.join("binaries").join(name);
            if nested.is_file() {
                return Some(nested);
            }
        }
    }
    if let Some(path_var) = std::env::var_os("PATH") {
        for dir in std::env::split_paths(&path_var) {
            for name in candidate_binary_names() {
                let candidate = dir.join(name);
                if candidate.is_file() {
                    return Some(candidate);
                }
            }
        }
    }
    None
}

/// Parse an HTTP response status line and return true iff status code is 200.
pub fn parse_http_status_ok(response: &str) -> bool {
    let first = match response.lines().next() {
        Some(line) => line.trim(),
        None => return false,
    };
    let mut parts = first.split_whitespace();
    let proto = parts.next().unwrap_or("");
    let code = parts.next().unwrap_or("");
    proto.starts_with("HTTP/1.") && code == "200"
}

/// Send one lightweight HTTP request to the loopback server and return the raw UTF-8 response prefix.
fn loopback_request_raw(method: &str, port: u16, path: &str, timeout: Duration) -> Option<String> {
    let addr = SocketAddr::from(([127, 0, 0, 1], port));
    let mut stream = TcpStream::connect_timeout(&addr, timeout).ok()?;
    let _ = stream.set_read_timeout(Some(timeout));
    let _ = stream.set_write_timeout(Some(timeout));
    let req = format!(
        "{method} {path} HTTP/1.1\r\nHost: 127.0.0.1:{port}\r\nConnection: close\r\nContent-Length: 0\r\n\r\n"
    );
    if stream.write_all(req.as_bytes()).is_err() {
        return None;
    }
    let mut buf = [0u8; 1024];
    match stream.read(&mut buf) {
        Ok(n) if n > 0 => Some(String::from_utf8_lossy(&buf[..n]).into_owned()),
        _ => None,
    }
}

/// Send one lightweight HTTP request to the loopback server and return whether it answered 200.
pub fn loopback_request_ok(method: &str, port: u16, path: &str, timeout: Duration) -> bool {
    loopback_request_raw(method, port, path, timeout)
        .map(|resp| parse_http_status_ok(&resp))
        .unwrap_or(false)
}

/// Probe `http://127.0.0.1:<port>/api/health` once.
pub fn check_health_once(port: u16, timeout: Duration) -> bool {
    loopback_request_ok("GET", port, "/api/health", timeout)
}

/// Return true iff `127.0.0.1:<port>/api/health` responds 200 with an InfoHub payload.
pub fn check_infohub_health_once(port: u16, timeout: Duration) -> bool {
    loopback_request_raw("GET", port, "/api/health", timeout)
        .map(|resp| parse_http_status_ok(&resp) && resp.contains("\"infohub\""))
        .unwrap_or(false)
}

/// Choose a loopback port: prefer `preferred` if already serving InfoHub (`attach=true`)
/// or currently free (`attach=false`), otherwise allocate an ephemeral port.
pub fn select_port(preferred: u16) -> (u16, bool) {
    if preferred > 0 {
        if check_infohub_health_once(preferred, Duration::from_millis(250)) {
            return (preferred, true);
        }
        if TcpListener::bind(("127.0.0.1", preferred)).is_ok() {
            return (preferred, false);
        }
    }
    (pick_free_port().unwrap_or(preferred), false)
}

impl Sidecar {
    /// Spawn the sidecar process with no console window on Windows.
    pub fn spawn(cfg: &SidecarConfig) -> io::Result<Self> {
        let mut cmd = Command::new(&cfg.binary_path);
        let args = build_args(cfg.config_path.as_deref(), cfg.port, cfg.mode);
        cmd.args(&args)
            .stdin(Stdio::null())
            .stdout(Stdio::null())
            .stderr(Stdio::inherit());
        if let Some(parent) = cfg.config_path.as_deref().and_then(Path::parent) {
            if let Some(repo_root) = parent.parent() {
                if repo_root.is_dir() {
                    cmd.current_dir(repo_root);
                }
            }
        }
        #[cfg(windows)]
        {
            use std::os::windows::process::CommandExt;
            cmd.creation_flags(CREATE_NO_WINDOW);
        }
        let child = cmd.spawn()?;
        Ok(Self {
            child: Some(child),
            port: cfg.port,
            base_url: app_url(cfg.port),
            config_path: cfg.config_path.clone(),
        })
    }

    /// Spawn and block until `/api/health` answers HTTP 200 or `health_timeout` expires.
    pub fn spawn_and_wait(cfg: &SidecarConfig) -> io::Result<Self> {
        let mut sidecar = Self::spawn(cfg)?;
        if let Err(err) = sidecar.wait_ready(cfg.health_timeout, cfg.poll_interval) {
            sidecar.stop();
            return Err(err);
        }
        Ok(sidecar)
    }

    /// Poll `http://127.0.0.1:<port>/api/health` until ready or early exit.
    pub fn wait_ready(&mut self, timeout: Duration, poll_interval: Duration) -> io::Result<()> {
        let deadline = Instant::now() + timeout;
        let probe_timeout = Duration::from_millis(500);
        while Instant::now() < deadline {
            if let Some(child) = self.child.as_mut() {
                if let Some(status) = child.try_wait()? {
                    return Err(io::Error::new(
                        io::ErrorKind::UnexpectedEof,
                        format!("infohub sidecar exited early with status {status}"),
                    ));
                }
            }
            if check_health_once(self.port, probe_timeout) {
                return Ok(());
            }
            thread::sleep(poll_interval);
        }
        Err(io::Error::new(
            io::ErrorKind::TimedOut,
            format!("infohub sidecar did not pass {} within {:?}", self.health_url(), timeout),
        ))
    }

    pub fn port(&self) -> u16 {
        self.port
    }

    pub fn base_url(&self) -> &str {
        &self.base_url
    }

    pub fn health_url(&self) -> String {
        health_url(self.port)
    }

    pub fn config_path(&self) -> Option<&Path> {
        self.config_path.as_deref()
    }

    /// Gracefully stop the sidecar process, escalating to force-kill after 3s.
    pub fn stop(&mut self) {
        let Some(mut child) = self.child.take() else {
            return;
        };
        #[cfg(unix)]
        {
            let pid = child.id().to_string();
            let _ = Command::new("kill")
                .args(["-TERM", &pid])
                .stdin(Stdio::null())
                .stdout(Stdio::null())
                .stderr(Stdio::null())
                .status();
            let deadline = Instant::now() + Duration::from_secs(3);
            while Instant::now() < deadline {
                if matches!(child.try_wait(), Ok(Some(_))) {
                    return;
                }
                thread::sleep(Duration::from_millis(50));
            }
        }
        let _ = child.kill();
        let _ = child.wait();
    }
}

impl Drop for Sidecar {
    fn drop(&mut self) {
        self.stop();
    }
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::fs;
    use std::time::{SystemTime, UNIX_EPOCH};

    fn unique_temp_dir(label: &str) -> PathBuf {
        let nanos = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .unwrap_or_default()
            .as_nanos();
        let dir = std::env::temp_dir().join(format!("infohub-sidecar-test-{label}-{nanos}"));
        fs::create_dir_all(&dir).expect("create temp dir");
        dir
    }

    #[test]
    fn health_and_app_urls_use_loopback() {
        assert_eq!(app_url(8765), "http://127.0.0.1:8765/");
        assert_eq!(health_url(8765), "http://127.0.0.1:8765/api/health");
        assert_eq!(health_url(19001), "http://127.0.0.1:19001/api/health");
    }

    #[test]
    fn build_args_run_mode_with_and_without_config() {
        assert_eq!(
            build_args(None, 8765, SidecarMode::Run),
            vec!["run", "--port", "8765"]
        );
        assert_eq!(
            build_args(
                Some(Path::new("/tmp/hub.local.yaml")),
                9000,
                SidecarMode::Run
            ),
            vec!["run", "--config", "/tmp/hub.local.yaml", "--port", "9000"]
        );
    }

    #[test]
    fn build_args_serve_flag_mode() {
        assert_eq!(
            build_args(
                Some(Path::new("/tmp/hub.yaml")),
                9100,
                SidecarMode::ServeFlag
            ),
            vec!["--serve", "--config", "/tmp/hub.yaml", "--port", "9100"]
        );
    }

    #[test]
    fn parse_http_status_ok_validates_status_line() {
        assert!(parse_http_status_ok("HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok"));
        assert!(parse_http_status_ok("HTTP/1.0 200 OK\r\n\r\n"));
        assert!(!parse_http_status_ok("HTTP/1.1 503 Service Unavailable\r\n\r\n"));
        assert!(!parse_http_status_ok("HTTP/1.1 2001 Weird\r\n\r\n"));
        assert!(!parse_http_status_ok(""));
        assert!(!parse_http_status_ok("not-http"));
    }

    #[test]
    fn pick_free_port_returns_nonzero_ephemeral_port() {
        let port = pick_free_port().expect("pick free port");
        assert!(port > 0);
    }

    #[test]
    fn resolve_binary_prefers_explicit_then_exe_dir() {
        let dir = unique_temp_dir("resolve");
        let explicit = dir.join("custom-infohub");
        let sibling_name = candidate_binary_names()[0];
        let sibling = dir.join(sibling_name);
        fs::write(&explicit, b"").expect("write explicit");
        fs::write(&sibling, b"").expect("write sibling");

        assert_eq!(
            resolve_binary(Some(&explicit), Some(&dir)),
            Some(explicit.clone())
        );
        let missing = dir.join("does-not-exist");
        assert_eq!(
            resolve_binary(Some(&missing), Some(&dir)),
            Some(sibling.clone())
        );

        let _ = fs::remove_dir_all(&dir);
    }

    #[test]
    fn check_health_once_returns_false_on_closed_port() {
        let port = pick_free_port().expect("pick unused port");
        assert!(!check_health_once(port, Duration::from_millis(100)));
    }

    #[test]
    fn select_port_attaches_to_live_infohub_and_avoids_busy_other() {
        let listener = TcpListener::bind(("127.0.0.1", 0)).expect("bind mock server");
        let port = listener.local_addr().expect("local addr").port();
        let handle = thread::spawn(move || {
            if let Ok((mut sock, _)) = listener.accept() {
                let mut buf = [0u8; 512];
                let _ = sock.read(&mut buf);
                let _ = sock.write_all(
                    b"HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nConnection: close\r\n\r\n{\"ok\":true,\"app\":\"infohub\"}",
                );
            }
        });
        assert_eq!(select_port(port), (port, true));
        let _ = handle.join();

        let busy = TcpListener::bind(("127.0.0.1", 0)).expect("bind busy port");
        let busy_port = busy.local_addr().expect("local addr").port();
        let (picked, attach) = select_port(busy_port);
        assert!(!attach);
        assert_ne!(picked, busy_port);
        assert!(picked > 0);
        drop(busy);
    }
}
