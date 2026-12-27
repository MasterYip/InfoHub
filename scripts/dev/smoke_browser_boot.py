#!/usr/bin/env python3
# Copyright (c) 2026 Raymon Yip (MasterYip).
# SPDX-License-Identifier: MIT
"""Stdlib-only headless Chromium CDP smoke gate and screenshot harness for InfoHub.

Launches an ephemeral `infohub` binary with a synthetic seeded SQLite database on a
free loopback port, verifies:
  1. Cold boot at `/` succeeds with 0 JS exceptions, 0 console.error, and 0 failed
     `.js`/`.css` loads.
  2. Tab navigation across today, explore, groups, live, chat, status, settings.
  3. Light/dark theme switching.
  4. Optional `--screenshots <dir>` capture across viewports, themes, and tabs.
"""
from __future__ import annotations

import argparse
import base64
import glob
import json
import os
import shutil
import socket
import sqlite3
import struct
import subprocess
import sys
import tempfile
import time
import urllib.request
from pathlib import Path

DEFAULT_TABS = ("today", "explore", "groups", "live", "chat", "status", "settings")
DEFAULT_THEMES = ("light", "dark")
VIEWPORTS = {
    "desktop": {"width": 1440, "height": 900, "deviceScaleFactor": 1, "mobile": False},
    "mobile": {"width": 390, "height": 844, "deviceScaleFactor": 2, "mobile": True},
}

SEED_SCHEMA = """
CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY, value TEXT);
CREATE TABLE IF NOT EXISTS messages(
  id INTEGER PRIMARY KEY,
  source TEXT NOT NULL, account TEXT NOT NULL DEFAULT '', item_key TEXT NOT NULL,
  channel TEXT, channel_name TEXT, is_group INTEGER DEFAULT 0,
  sender TEXT, sender_name TEXT, sent_at INTEGER, kind TEXT,
  text TEXT, link TEXT, mentions_me INTEGER DEFAULT 0, from_me INTEGER DEFAULT 0,
  flags TEXT, policy TEXT, priority TEXT, labels TEXT, rule TEXT,
  segment_id INTEGER, done INTEGER DEFAULT 0, collected_at INTEGER, quote TEXT,
  UNIQUE(source, account, item_key));
CREATE TABLE IF NOT EXISTS channels(
  source TEXT, account TEXT DEFAULT '', channel TEXT, channel_name TEXT, is_group INTEGER,
  policy TEXT, unread INTEGER, last_at INTEGER, muted INTEGER, chat_mode TEXT,
  PRIMARY KEY(source, account, channel));
CREATE TABLE IF NOT EXISTS segments(
  id INTEGER PRIMARY KEY, source TEXT, account TEXT, channel TEXT, channel_name TEXT, policy TEXT,
  start_at INTEGER, end_at INTEGER, n INTEGER DEFAULT 0, closed INTEGER DEFAULT 0,
  rule_done INTEGER DEFAULT 0, ai_done INTEGER DEFAULT 0, updated_at INTEGER);
CREATE TABLE IF NOT EXISTS events(
  source TEXT, account TEXT DEFAULT '', item_key TEXT, title TEXT, start_at INTEGER, end_at INTEGER,
  location TEXT, link TEXT, PRIMARY KEY(source, account, item_key));
CREATE TABLE IF NOT EXISTS cursors(source TEXT PRIMARY KEY, value INTEGER, updated_at INTEGER);
CREATE TABLE IF NOT EXISTS overrides(
  kind TEXT, source TEXT, value TEXT, label TEXT, created_at INTEGER, PRIMARY KEY(kind, source, value));
CREATE TABLE IF NOT EXISTS sessions(
  token_hash TEXT PRIMARY KEY, user TEXT, created_at INTEGER, expires_at INTEGER, last_seen INTEGER, client TEXT);
CREATE TABLE IF NOT EXISTS polls(
  id INTEGER PRIMARY KEY, layer TEXT, source TEXT, started_at INTEGER, finished_at INTEGER,
  status TEXT, stored INTEGER, detail TEXT, error TEXT);
CREATE TABLE IF NOT EXISTS units(
  id INTEGER PRIMARY KEY, key TEXT UNIQUE,
  kind TEXT, title TEXT, summary TEXT, status TEXT DEFAULT 'open', priority TEXT,
  due_at INTEGER, start_at INTEGER, end_at INTEGER,
  origin TEXT, confidence REAL, created_at INTEGER, updated_at INTEGER, last_activity_at INTEGER,
  reminded_at INTEGER, for_me INTEGER DEFAULT 0, polished INTEGER DEFAULT 0);
CREATE TABLE IF NOT EXISTS unit_tags(unit_id INTEGER, tag TEXT, PRIMARY KEY(unit_id, tag));
CREATE TABLE IF NOT EXISTS unit_links(parent_id INTEGER, child_id INTEGER, relation TEXT DEFAULT 'part_of',
  PRIMARY KEY(parent_id, child_id, relation));
CREATE TABLE IF NOT EXISTS unit_messages(unit_id INTEGER, message_id INTEGER, PRIMARY KEY(unit_id, message_id));
CREATE TABLE IF NOT EXISTS jobs(
  id INTEGER PRIMARY KEY, kind TEXT, ref_id INTEGER, status TEXT DEFAULT 'pending',
  attempts INTEGER DEFAULT 0, not_before INTEGER DEFAULT 0, last_error TEXT,
  created_at INTEGER, updated_at INTEGER, UNIQUE(kind, ref_id));
CREATE TABLE IF NOT EXISTS llm_usage(day TEXT, model TEXT, requests INTEGER, input_tokens INTEGER,
  output_tokens INTEGER, cache_read_tokens INTEGER, cache_write_tokens INTEGER, cost_usd REAL,
  PRIMARY KEY(day, model));
CREATE TABLE IF NOT EXISTS task_schedules(
  id INTEGER PRIMARY KEY, name TEXT NOT NULL, enabled INTEGER DEFAULT 1,
  mode TEXT NOT NULL, daily_time TEXT, interval_minutes INTEGER,
  prompt TEXT NOT NULL, next_run INTEGER, last_run INTEGER,
  last_status TEXT, last_error TEXT, created_at INTEGER, updated_at INTEGER);
CREATE TABLE IF NOT EXISTS agent_tasks(
  id INTEGER PRIMARY KEY, message_id INTEGER NOT NULL UNIQUE, unit_id INTEGER NOT NULL,
  prompt TEXT NOT NULL, workspace TEXT NOT NULL, status TEXT NOT NULL DEFAULT 'pending',
  thread_id TEXT, turn_id TEXT, result TEXT, error TEXT,
  created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS agent_task_context(
  task_id INTEGER PRIMARY KEY, context TEXT NOT NULL, created_at INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS agent_organize_requests(
  message_id INTEGER PRIMARY KEY, segment_id INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS agent_audit(
  id INTEGER PRIMARY KEY, at INTEGER NOT NULL, principal TEXT NOT NULL,
  tool TEXT NOT NULL, target TEXT, changed INTEGER DEFAULT 0);
CREATE TABLE IF NOT EXISTS ark_pushes(
  id INTEGER PRIMARY KEY, ref TEXT NOT NULL UNIQUE, unit_id INTEGER, message_id INTEGER,
  idempotency_key TEXT NOT NULL, status TEXT NOT NULL,
  ark_id TEXT, ark_status TEXT, status_url TEXT, web_url TEXT, duplicate INTEGER DEFAULT 0,
  error TEXT, error_code TEXT, attempts INTEGER DEFAULT 0, next_at INTEGER DEFAULT 0,
  pushed_at INTEGER, created_at INTEGER NOT NULL, updated_at INTEGER NOT NULL, payload TEXT);
"""


class CDP:
    """Minimal stdlib-only Chrome DevTools Protocol WebSocket client."""

    def __init__(self, ws_url: str) -> None:
        _, rest = ws_url.split("ws://", 1)
        hostport, path = rest.split("/", 1)
        host, port = hostport.split(":")
        self.sock = socket.create_connection((host, int(port)), timeout=25)
        key = base64.b64encode(os.urandom(16)).decode()
        req = (
            f"GET /{path} HTTP/1.1\r\nHost: {hostport}\r\nUpgrade: websocket\r\n"
            f"Connection: Upgrade\r\nSec-WebSocket-Key: {key}\r\nSec-WebSocket-Version: 13\r\n\r\n"
        )
        self.sock.sendall(req.encode())
        buf = b""
        while b"\r\n\r\n" not in buf:
            chunk = self.sock.recv(4096)
            if not chunk:
                raise EOFError("CDP handshake closed")
            buf += chunk
        self.extra = buf.split(b"\r\n\r\n", 1)[1]
        self.id = 0
        self.events: list[dict] = []

    def _recv_exact(self, n: int) -> bytes:
        while len(self.extra) < n:
            chunk = self.sock.recv(65536)
            if not chunk:
                raise EOFError("CDP socket closed")
            self.extra += chunk
        out, self.extra = self.extra[:n], self.extra[n:]
        return out

    def recv_frame(self) -> dict | None:
        while True:
            b1, b2 = self._recv_exact(2)
            opcode = b1 & 0x0F
            ln = b2 & 0x7F
            if ln == 126:
                ln = struct.unpack("!H", self._recv_exact(2))[0]
            elif ln == 127:
                ln = struct.unpack("!Q", self._recv_exact(8))[0]
            mask = self._recv_exact(4) if (b2 & 0x80) else None
            payload = self._recv_exact(ln)
            if mask:
                payload = bytes(b ^ mask[i % 4] for i, b in enumerate(payload))
            if opcode == 0x8:
                raise EOFError("CDP close frame")
            if opcode in (0x9, 0xA):
                continue
            return json.loads(payload.decode("utf-8", errors="replace"))

    def send(self, method: str, params: dict | None = None) -> dict:
        self.id += 1
        mid = self.id
        msg = json.dumps({"id": mid, "method": method, "params": params or {}}).encode()
        mask = os.urandom(4)
        hdr = bytearray([0x81])
        n = len(msg)
        if n < 126:
            hdr.append(0x80 | n)
        elif n < 65536:
            hdr.append(0x80 | 126)
            hdr += struct.pack("!H", n)
        else:
            hdr.append(0x80 | 127)
            hdr += struct.pack("!Q", n)
        hdr += mask
        self.sock.sendall(bytes(hdr) + bytes(b ^ mask[i % 4] for i, b in enumerate(msg)))
        while True:
            frame = self.recv_frame()
            if frame and frame.get("id") == mid:
                return frame
            if frame:
                self.events.append(frame)

    def eval(self, expr: str):
        res = self.send("Runtime.evaluate", {"expression": expr, "returnByValue": True, "awaitPromise": True})
        return res.get("result", {}).get("result", {}).get("value")

    def drain(self, sec: float = 0.5) -> None:
        self.sock.settimeout(0.15)
        deadline = time.time() + sec
        while time.time() < deadline:
            try:
                frame = self.recv_frame()
                if frame:
                    self.events.append(frame)
            except socket.timeout:
                pass
        self.sock.settimeout(25)

    def screenshot(self, out_path: Path) -> None:
        out_path.parent.mkdir(parents=True, exist_ok=True)
        resp = self.send("Page.captureScreenshot", {"format": "png", "fromSurface": True})
        data = resp.get("result", {}).get("data")
        if not data:
            raise RuntimeError(f"Page.captureScreenshot returned no data for {out_path}")
        out_path.write_bytes(base64.b64decode(data))

    def close(self) -> None:
        try:
            self.sock.close()
        except OSError:
            pass


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


def find_chromium() -> str | None:
    for key in ("INFOHUB_SMOKE_CHROME", "ARK_SMOKE_CHROME", "CHROME"):
        env_bin = os.environ.get(key, "").strip()
        if env_bin and os.path.isfile(env_bin) and os.access(env_bin, os.X_OK):
            return env_bin
    for name in ("chromium", "chromium-browser", "google-chrome", "google-chrome-stable"):
        found = shutil.which(name)
        if found:
            return found
    for pattern in (
        os.path.expanduser("~/.cache/ms-playwright/chromium-*/chrome-linux/chrome"),
        os.path.expanduser("~/.cache/ms-playwright/chromium-*/chrome-linux64/chrome"),
        os.path.expanduser("~/.cache/ms-playwright/chromium_headless_shell-*/chrome-linux/headless_shell"),
    ):
        for candidate in sorted(glob.glob(pattern), reverse=True):
            if os.path.isfile(candidate) and os.access(candidate, os.X_OK):
                return candidate
    return None


def seed_database(db_path: Path) -> None:
    now = int(time.time())
    db_path.parent.mkdir(parents=True, exist_ok=True)
    con = sqlite3.connect(str(db_path))
    try:
        con.executescript(SEED_SCHEMA)
        con.execute("INSERT OR REPLACE INTO meta(key, value) VALUES('schema_version', '4')")
        con.execute(
            "INSERT INTO channels(source, account, channel, channel_name, is_group, policy, unread, last_at, muted, chat_mode) "
            "VALUES('demo', '', 'grp_eng', 'Engineering Hub', 1, 'watch', 2, ?, 0, 'group')",
            (now - 600,),
        )
        con.execute(
            "INSERT INTO segments(id, source, account, channel, channel_name, policy, start_at, end_at, n, closed, rule_done, ai_done, updated_at) "
            "VALUES(1, 'demo', '', 'grp_eng', 'Engineering Hub', 'watch', ?, ?, 2, 0, 1, 0, ?)",
            (now - 1800, now - 600, now - 600),
        )
        msgs = [
            (1, "demo", "", "m1", "grp_eng", "Engineering Hub", 1, "alice", "Alice", now - 1800, "text",
             "Reminder: submit Q4 design review notes before Friday deadline.", "", 1, 0, "[]", "watch", "P1", "[]", "deadlines", 1, 0, now - 1800, None),
            (2, "demo", "", "m2", "grp_eng", "Engineering Hub", 1, "bob", "Bob", now - 600, "text",
             "Weekly sync moved to Thursday 15:00 in Room 3B.", "", 0, 0, "[]", "watch", "P2", "[]", "meetings", 1, 0, now - 600, None),
        ]
        con.executemany(
            "INSERT INTO messages(id, source, account, item_key, channel, channel_name, is_group, sender, sender_name, "
            "sent_at, kind, text, link, mentions_me, from_me, flags, policy, priority, labels, rule, segment_id, done, collected_at, quote) "
            "VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
            msgs,
        )
        units = [
            (1, "todo:q4-notes", "todo", "Submit Q4 design review notes", "Share final draft with engineering leads.",
             "open", "P1", now + 86400 * 2, None, None, "rule", 0.9, now - 1800, now - 1800, now - 1800, None, 1, 0),
            (2, "event:weekly-sync", "event", "Engineering weekly sync", "Room 3B status check and roadmap review.",
             "open", "P2", now + 86400, now + 86400, now + 86400 + 3600, "rule", 0.9, now - 600, now - 600, now - 600, None, 1, 0),
            (3, "question:cache-ttl", "question", "Confirm cache TTL policy", "Agree on static asset retention window.",
             "open", "P2", None, None, None, "rule", 0.7, now - 7200, now - 7200, now - 7200, None, 0, 0),
        ]
        con.executemany(
            "INSERT INTO units(id, key, kind, title, summary, status, priority, due_at, start_at, end_at, origin, confidence, "
            "created_at, updated_at, last_activity_at, reminded_at, for_me, polished) "
            "VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)",
            units,
        )
        con.executemany("INSERT INTO unit_tags(unit_id, tag) VALUES(?,?)", [(1, "type:deadline"), (1, "source:demo"), (2, "source:demo")])
        con.executemany("INSERT INTO unit_messages(unit_id, message_id) VALUES(?,?)", [(1, 1), (2, 2)])
        con.execute(
            "INSERT INTO polls(layer, source, started_at, finished_at, status, stored, detail, error) "
            "VALUES('sync', 'demo', ?, ?, 'ok', 2, '{}', '')",
            (now - 300, now - 295),
        )
        con.commit()
    finally:
        con.close()


def write_config(cfg_path: Path, db_path: Path, port: int) -> None:
    cfg_path.write_text(
        f"""hub:
  timezone_offset_hours: 8
  poll_minutes: 60
  dashboard:
    bind: 127.0.0.1
    port: {port}
  viewer:
    enabled: false
  auth:
    mode: off
  backup:
    enabled: false
  database: "{db_path.as_posix()}"
sources: {{}}
ai:
  enabled: false
""",
        encoding="utf-8",
    )


def start_server(binary: str, cfg_path: Path, port: int, log_path: Path) -> subprocess.Popen[bytes]:
    with log_path.open("w", encoding="utf-8", errors="replace") as log_fh:
        proc = subprocess.Popen(
            [binary, "run", "--config", str(cfg_path), "--port", str(port)],
            stdout=log_fh,
            stderr=subprocess.STDOUT,
        )
    deadline = time.time() + 15.0
    while time.time() < deadline:
        if proc.poll() is not None:
            output = log_path.read_text(encoding="utf-8", errors="replace") if log_path.is_file() else ""
            raise RuntimeError(f"infohub exited early ({proc.returncode}): {output}")
        try:
            with urllib.request.urlopen(f"http://127.0.0.1:{port}/api/health", timeout=0.5) as resp:
                if resp.status == 200:
                    return proc
        except Exception:
            time.sleep(0.1)
    proc.terminate()
    raise RuntimeError("infohub did not pass /api/health within 15s")


def wait_page_ready(cdp: CDP, timeout_s: float = 20.0) -> None:
    deadline = time.time() + timeout_s
    while time.time() < deadline:
        cdp.drain(0.2)
        ready = cdp.eval("document.readyState === 'complete' && Boolean(document.body && document.body.children.length > 0)")
        if ready:
            return
    raise AssertionError(f"InfoHub page did not become ready within {timeout_s}s")


def switch_tab(cdp: CDP, tab: str) -> None:
    cdp.eval(
        f"""(() => {{
          const t = {json.dumps(tab)};
          const selectors = [
            `[data-tab="${{t}}"]`,
            `[data-view="${{t}}"]`,
            `a[href="#${{t}}"]`,
            `a[href="#/${{t}}"]`,
            `button[data-nav="${{t}}"]`,
          ];
          for (const sel of selectors) {{
            const node = document.querySelector(sel);
            if (node) {{ node.click(); return sel; }}
          }}
          location.hash = `#/${{t}}`;
          return 'hash';
        }})()"""
    )
    cdp.drain(0.35)


def switch_theme(cdp: CDP, theme: str) -> None:
    cdp.eval(
        f"""(() => {{
          const th = {json.dumps(theme)};
          document.documentElement.setAttribute('data-theme', th);
          try {{ localStorage.setItem('infohub.theme', th); }} catch (_e) {{}}
          window.dispatchEvent(new CustomEvent('infohub:theme', {{ detail: th }}));
          return document.documentElement.getAttribute('data-theme');
        }})()"""
    )
    cdp.drain(0.25)


def collect_failures(events: list[dict]) -> list[str]:
    failures: list[str] = []
    for ev in events:
        method = ev.get("method", "")
        params = ev.get("params", {})
        if method == "Runtime.exceptionThrown":
            details = params.get("exceptionDetails", {})
            desc = details.get("exception", {}).get("description") or details.get("text") or str(details)
            failures.append(f"JS exception: {desc[:300]}")
        elif method == "Runtime.consoleAPICalled" and params.get("type") == "error":
            args = " ".join(str(a.get("value") or a.get("description") or "") for a in params.get("args", []))
            failures.append(f"console.error: {args[:300]}")
        elif method == "Network.responseReceived":
            resp = params.get("response", {})
            url = resp.get("url", "")
            status = int(resp.get("status", 0))
            if status >= 400 and (".js" in url or ".css" in url or "/js/" in url or "/css/" in url):
                failures.append(f"HTTP {status} for static asset {url}")
        elif method == "Network.loadingFailed":
            typ = params.get("type", "")
            err = params.get("errorText", "")
            if typ in ("Script", "Stylesheet") and err != "net::ERR_ABORTED":
                failures.append(f"Asset load failed ({typ}): {err}")
    return failures


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="InfoHub headless Chromium CDP smoke gate.")
    parser.add_argument("--binary", default="bin/infohub", help="Path to built Go infohub binary.")
    parser.add_argument("--require-browser", action="store_true", help="Exit 1 if Chromium is missing.")
    parser.add_argument("--screenshots", default="", help="Directory to save PNG screenshots.")
    parser.add_argument("--viewports", default="desktop", help="Comma-separated viewports (desktop,mobile).")
    parser.add_argument("--themes", default="light,dark", help="Comma-separated themes (light,dark).")
    parser.add_argument("--tabs", default=",".join(DEFAULT_TABS), help="Comma-separated tabs to visit.")
    args = parser.parse_args(argv)

    binary = Path(args.binary)
    if not binary.is_file() or not os.access(binary, os.X_OK):
        print(f"SKIP: infohub binary not found at {binary}")
        return 0
    chrome_bin = find_chromium()
    if not chrome_bin:
        if args.require_browser:
            print("FAIL: headless Chromium not found", file=sys.stderr)
            return 1
        print("SKIP: headless Chromium not installed on this host")
        return 0

    tabs = [t.strip() for t in args.tabs.split(",") if t.strip()]
    themes = [t.strip() for t in args.themes.split(",") if t.strip()]
    vps = [v.strip() for v in args.viewports.split(",") if v.strip() in VIEWPORTS]
    if not vps:
        vps = ["desktop"]
    shot_dir = Path(args.screenshots) if args.screenshots else None

    with tempfile.TemporaryDirectory(prefix="infohub-smoke-") as tmp:
        tmp_path = Path(tmp)
        db_path = tmp_path / "data" / "hub.db"
        cfg_path = tmp_path / "hub.local.yaml"
        log_path = tmp_path / "server.log"
        profile_dir = tmp_path / "chrome"
        profile_dir.mkdir(parents=True, exist_ok=True)
        port = free_port()
        cdp_port = free_port()
        seed_database(db_path)
        write_config(cfg_path, db_path, port)

        srv = start_server(str(binary.resolve()), cfg_path, port, log_path)
        chrome = subprocess.Popen(
            [
                chrome_bin,
                "--headless=new",
                "--no-sandbox",
                "--disable-gpu",
                "--enable-unsafe-swiftshader",
                f"--remote-debugging-port={cdp_port}",
                f"--user-data-dir={profile_dir}",
                "about:blank",
            ],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        cdp = None
        captured = 0
        try:
            ws_url = None
            for _ in range(60):
                try:
                    targets = json.loads(urllib.request.urlopen(f"http://127.0.0.1:{cdp_port}/json", timeout=0.5).read())
                    for tgt in targets:
                        if tgt.get("type") == "page":
                            ws_url = tgt["webSocketDebuggerUrl"]
                            break
                    if ws_url:
                        break
                except Exception:
                    time.sleep(0.1)
            if not ws_url:
                raise RuntimeError("Chromium CDP endpoint did not start")

            cdp = CDP(ws_url)
            cdp.send("Runtime.enable")
            cdp.send("Network.enable")
            cdp.send("Page.enable")
            cdp.send("Emulation.setDeviceMetricsOverride", VIEWPORTS[vps[0]])
            cdp.send("Page.navigate", {"url": f"http://127.0.0.1:{port}/"})
            wait_page_ready(cdp)

            for vp in vps:
                cdp.send("Emulation.setDeviceMetricsOverride", VIEWPORTS[vp])
                cdp.drain(0.2)
                for theme in themes:
                    switch_theme(cdp, theme)
                    for tab in tabs:
                        switch_tab(cdp, tab)
                        if shot_dir is not None:
                            cdp.screenshot(shot_dir / f"{vp}-{theme}-{tab}.png")
                            captured += 1

            failures = collect_failures(cdp.events)
            if failures:
                print("FAIL: Browser smoke gate detected errors:", file=sys.stderr)
                for item in failures[:20]:
                    print(f"  - {item}", file=sys.stderr)
                return 1

            shot_msg = f", captured {captured} screenshot(s) in {shot_dir}" if shot_dir else ""
            print(f"OK: Headless Chromium smoke passed ({len(vps)} vp x {len(themes)} theme x {len(tabs)} tab{shot_msg}).")
            return 0
        finally:
            if cdp:
                cdp.close()
            chrome.terminate()
            srv.terminate()
            try:
                chrome.wait(timeout=5)
            except Exception:
                chrome.kill()
            try:
                srv.wait(timeout=10)
            except Exception:
                srv.kill()


if __name__ == "__main__":
    raise SystemExit(main())
