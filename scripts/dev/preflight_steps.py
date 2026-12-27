#!/usr/bin/env python3
# Copyright (c) 2026 Raymon Yip (MasterYip).
# SPDX-License-Identifier: MIT
"""Reusable gate helpers, toolchain discovery, and step runners for preflight.py."""
from __future__ import annotations

import glob
import os
import re
import shutil
import subprocess
import sys
import tempfile
import time
from dataclasses import dataclass
from pathlib import Path
from typing import Callable

ROOT = Path(__file__).resolve().parents[2]

MAX_FILE_BYTES = 2 * 1024 * 1024
LARGE_FILE_ALLOWLIST = {
    "assets/infohub-demo.gif",
}
CONFLICT_MARKER_RE = re.compile(r"^(<{7}|>{7})( |$)|^={7}$", re.MULTILINE)
BLOCKED_BASENAMES = {
    ".env",
    "users.local.json",
    "settings.local.json",
    "hub.local.yaml",
    "hub.local.yml",
}
ALLOWED_ENV_NAMES = {".env.example", ".env.template"}
BLOCKED_SUFFIXES = {".db", ".sqlite", ".sqlite3", ".pem", ".key", ".p12", ".pfx", ".jks", ".keystore"}
BLOCKED_DB_SIDE_RE = re.compile(r"\.(?:sqlite3?|db)-", re.IGNORECASE)
TEXT_CONFLICT_SUFFIXES = {
    ".py", ".js", ".mjs", ".cjs", ".css", ".html", ".json", ".go", ".rs",
    ".sh", ".ps1", ".yaml", ".yml", ".toml", ".md", ".txt",
}

TOOL_INSTALL_HINTS = {
    "go": "install Go 1.27+ or add ~/ark-dev/go/bin to PATH",
    "gofmt": "install Go 1.27+ or add ~/ark-dev/go/bin to PATH",
    "node": "install Node.js 20/22+",
    "cargo": "install Rust via rustup and add ~/.cargo/bin to PATH",
    "webkit2gtk": "install libwebkit2gtk-4.1-dev and libgtk-3-dev (Linux desktop builds)",
    "chromium": "install Chromium/Chrome or Playwright Chromium, or set INFOHUB_SMOKE_CHROME",
    "golangci-lint": "go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest",
    "biome": "install @biomejs/biome@1.9.4",
    "ruff": "pip install --user ruff",
    "gitleaks": "install gitleaks (https://github.com/gitleaks/gitleaks/releases)",
    "shellcheck": "apt-get install shellcheck",
    "actionlint": "go install github.com/rhysd/actionlint/cmd/actionlint@latest",
}


@dataclass
class StepResult:
    name: str
    status: str  # PASS | FAIL | WARN | SKIP
    duration_s: float
    detail: str
    command: str = ""


def build_env(extra: dict[str, str] | None = None) -> dict[str, str]:
    env = os.environ.copy()
    path_parts = [p for p in env.get("PATH", "").split(os.pathsep) if p]
    home = Path.home()
    for candidate in (
        home / ".local" / "bin",
        home / ".cargo" / "bin",
        home / "go" / "bin",
        Path("/usr/local/go/bin"),
        home / "ark-dev" / "go" / "bin",
    ):
        c_str = str(candidate)
        if candidate.is_dir() and c_str not in path_parts:
            path_parts.insert(0, c_str)
    env["PATH"] = os.pathsep.join(path_parts)
    if not env.get("GOPATH"):
        default_gopath = home / "ark-dev" / "gopath"
        if default_gopath.exists() or (home / "ark-dev" / "go" / "bin").is_dir():
            env["GOPATH"] = str(default_gopath)
    if extra:
        env.update(extra)
    return env


ENV = build_env()


def which(name: str, env: dict[str, str] | None = None) -> str | None:
    target = env if env is not None else ENV
    return shutil.which(name, path=target.get("PATH"))


def run_cmd(
    cmd: list[str],
    *,
    cwd: Path = ROOT,
    extra_env: dict[str, str] | None = None,
    base_env: dict[str, str] | None = None,
) -> subprocess.CompletedProcess[str]:
    base = base_env if base_env is not None else ENV
    env = base if not extra_env else {**base, **extra_env}
    return subprocess.run(
        cmd,
        cwd=str(cwd),
        env=env,
        capture_output=True,
        text=True,
        encoding="utf-8",
        errors="replace",
    )


def tail(proc: subprocess.CompletedProcess[str], limit: int = 12) -> str:
    lines = [ln for ln in ((proc.stdout or "") + "\n" + (proc.stderr or "")).splitlines() if ln.strip()]
    if not lines:
        return f"exit code {proc.returncode}"
    fail_lines = [ln for ln in lines if ln.startswith(("FAIL\t", "--- FAIL:", "FAIL "))]
    if proc.returncode != 0 and fail_lines:
        return "\n".join(fail_lines[-limit:])
    return "\n".join(lines[-limit:])


def is_blocked_secret_path(rel: str) -> bool:
    name = Path(rel).name.lower()
    if name in ALLOWED_ENV_NAMES:
        return False
    if name in BLOCKED_BASENAMES or name.startswith(".env."):
        return True
    if name.startswith("ark-token") or name.startswith(".ark-token"):
        return True
    if Path(rel).suffix.lower() in BLOCKED_SUFFIXES or BLOCKED_DB_SIDE_RE.search(name):
        return True
    return ".local." in name or name.endswith(".local")


def scan_conflict_markers(files: list[str]) -> list[str]:
    hits: list[str] = []
    for rel in files:
        p = ROOT / rel
        if not p.is_file() or p.suffix.lower() not in TEXT_CONFLICT_SUFFIXES:
            continue
        try:
            text = p.read_text(encoding="utf-8")
        except (OSError, UnicodeDecodeError):
            continue
        for match in CONFLICT_MARKER_RE.finditer(text):
            line_no = text.count("\n", 0, match.start()) + 1
            hits.append(f"{rel}:{line_no}")
    return hits


def has_webkit_dev() -> bool:
    if sys.platform != "linux":
        return True
    pkg = which("pkg-config")
    if not pkg:
        return False
    return run_cmd([pkg, "--exists", "webkit2gtk-4.1"]).returncode == 0


def discover_chromium() -> str | None:
    for key in ("INFOHUB_SMOKE_CHROME", "ARK_SMOKE_CHROME", "CHROME"):
        val = ENV.get(key, "").strip()
        if val and os.path.isfile(val) and os.access(val, os.X_OK):
            return val
    for name in ("chromium", "chromium-browser", "google-chrome", "google-chrome-stable"):
        found = which(name)
        if found:
            return found
    for pattern in (
        os.path.expanduser("~/.cache/ms-playwright/chromium-*/chrome-linux/chrome"),
        os.path.expanduser("~/.cache/ms-playwright/chromium-*/chrome-linux64/chrome"),
        os.path.expanduser("~/.cache/ms-playwright/chromium_headless_shell-*/chrome-linux/headless_shell"),
        os.path.expanduser("~/.cache/google-chrome-for-testing*/*/chrome"),
        os.path.expanduser("~/.cache/google-chrome-for-testing*/*/chrome-headless-shell"),
        os.path.expanduser("~/.cache/google-chrome-for-testing*/**/chrome"),
        os.path.expanduser("~/.local/share/chrome*/**/chrome*"),
    ):
        for candidate in sorted(glob.glob(pattern, recursive=True), reverse=True):
            if os.path.basename(candidate) in ("chrome_crashpad_handler", "chrome-sandbox"):
                continue
            if os.path.isfile(candidate) and os.access(candidate, os.X_OK):
                return candidate
    return None


def go_packages_with_files(*roots: str) -> list[str]:
    found: set[str] = set()
    for rel_root in roots:
        base = ROOT / rel_root
        if not base.is_dir():
            continue
        for p in base.rglob("*.go"):
            if "vendor" in p.parts:
                continue
            found.add("./" + p.parent.relative_to(ROOT).as_posix())
    return sorted(found)


def has_cmd_infohub() -> bool:
    d = ROOT / "cmd/infohub"
    return d.is_dir() and any(d.glob("*.go"))


class Runner:
    def __init__(self, json_mode: bool) -> None:
        self.json_mode = json_mode
        self.results: list[StepResult] = []
        self.stream = sys.stderr if json_mode else sys.stdout

    def log(self, msg: str) -> None:
        print(msg, file=self.stream, flush=True)

    def run_step(self, name: str, fn: Callable[[], tuple[str, str, str]]) -> StepResult:
        t0 = time.monotonic()
        status, detail, command = fn()
        dt = round(time.monotonic() - t0, 3)
        res = StepResult(name=name, status=status, duration_s=dt, detail=detail, command=command)
        self.results.append(res)
        first = detail.splitlines()[0] if detail else ""
        self.log(f"[{status:4s}] {name} ({dt:.2f}s) -- {first}")
        if status in ("FAIL", "WARN") and "\n" in detail:
            for line in detail.splitlines()[1:]:
                self.log(f"       {line}")
        return res

    def run_cmd_step(
        self,
        name: str,
        cmd: list[str],
        *,
        cwd: Path = ROOT,
        extra_env: dict[str, str] | None = None,
        warn_only: bool = False,
        ok_detail: str = "passed",
    ) -> StepResult:
        def _exec() -> tuple[str, str, str]:
            proc = run_cmd(cmd, cwd=cwd, extra_env=extra_env)
            cmd_str = " ".join(cmd)
            if proc.returncode == 0:
                first = next((ln.strip() for ln in proc.stdout.splitlines() if ln.strip()), ok_detail)
                return ("PASS", first, cmd_str)
            return ("WARN" if warn_only else "FAIL", tail(proc), cmd_str)

        return self.run_step(name, _exec)


def record_missing_tool(
    r: Runner,
    step_name: str,
    tool_key: str,
    command: str,
    *,
    strict_tools: bool,
    warn_on_pr: bool = False,
    detail_prefix: str = "",
) -> StepResult:
    status = "FAIL" if strict_tools else ("WARN" if warn_on_pr else "SKIP")
    hint = TOOL_INSTALL_HINTS.get(tool_key, f"install {tool_key} and ensure it is in PATH")
    prefix = detail_prefix or f"{tool_key} not found"
    return r.run_step(step_name, lambda: (status, f"{prefix} -- {hint}", command))


# ---- reusable step helpers --------------------------------------------------

def step_secret_and_size(r: Runner, files: list[str], prefix: str) -> None:
    def _secrets() -> tuple[str, str, str]:
        blocked = [f for f in files if is_blocked_secret_path(f)]
        if blocked:
            return ("FAIL", f"blocked secret/private file(s): {', '.join(blocked[:12])}", "blocklist")
        return ("PASS", f"0 blocked secret/private files ({len(files)} checked)", "blocklist")

    r.run_step(f"{prefix}-secret-blocklist", _secrets)

    def _large() -> tuple[str, str, str]:
        if ENV.get("INFOHUB_ALLOW_LARGE_FILES") == "1":
            return ("SKIP", "INFOHUB_ALLOW_LARGE_FILES=1 set", "size-check")
        oversized = []
        for rel in files:
            if rel in LARGE_FILE_ALLOWLIST:
                continue
            p = ROOT / rel
            if p.is_file() and p.stat().st_size > MAX_FILE_BYTES:
                oversized.append(f"{rel} ({p.stat().st_size / (1024 * 1024):.2f} MiB)")
        if oversized:
            return ("FAIL", f"file(s) exceed 2 MiB: {', '.join(oversized[:10])}", "size-check")
        return ("PASS", f"all {len(files)} file(s) <= 2 MiB", "size-check")

    r.run_step(f"{prefix}-large-files", _large)


def step_conflict_markers(r: Runner, files: list[str], name: str) -> None:
    def _scan() -> tuple[str, str, str]:
        hits = scan_conflict_markers(files)
        if hits:
            return ("FAIL", f"conflict markers found: {', '.join(hits[:12])}", "conflict-scan")
        return ("PASS", f"0 conflict markers in {len(files)} file(s)", "conflict-scan")

    r.run_step(name, _scan)


def step_gofmt(r: Runner, files: list[str] | None = None, *, strict_tools: bool = False) -> None:
    if not which("gofmt"):
        record_missing_tool(r, "gofmt", "gofmt", "gofmt -l", strict_tools=strict_tools)
        return

    def _check() -> tuple[str, str, str]:
        if files is not None:
            targets = [f for f in files if f.endswith(".go") and (ROOT / f).is_file()]
            if not targets:
                return ("SKIP", "no .go files in scope", "gofmt -l")
            cmd = ["gofmt", "-l", *targets]
        else:
            roots = [d for d in ("./cmd", "./internal") if (ROOT / d).is_dir()]
            if not roots:
                return ("SKIP", "no cmd/ or internal/ directories", "gofmt -l")
            cmd = ["gofmt", "-l", *roots]
        proc = run_cmd(cmd)
        if proc.returncode != 0:
            return ("FAIL", tail(proc), " ".join(cmd))
        bad = [ln.strip() for ln in proc.stdout.splitlines() if ln.strip()]
        if bad:
            sample = ", ".join(bad[:8])
            more = f" (+{len(bad) - 8} more)" if len(bad) > 8 else ""
            return ("FAIL", f"{len(bad)} unformatted Go file(s): {sample}{more}", " ".join(cmd))
        return ("PASS", f"0 unformatted Go files ({' '.join(cmd[2:5])})", " ".join(cmd))

    r.run_step("gofmt", _check)


def step_python_syntax(r: Runner, files: list[str]) -> None:
    targets = [
        f for f in files
        if f.startswith("scripts/") and f.endswith(".py") and (ROOT / f).is_file()
    ]
    if not targets:
        r.run_step("python-syntax", lambda: ("SKIP", "no scripts/*.py files in scope", "py_compile"))
        return
    r.run_cmd_step(
        "python-syntax",
        [sys.executable, "-B", "-m", "py_compile", *targets],
        ok_detail=f"{len(targets)} Python script(s) compiled cleanly",
    )


def step_js_tests(r: Runner, *, strict_tools: bool = False) -> None:
    if not which("node"):
        record_missing_tool(r, "js-unit-tests", "node", "node --test tests/js/*.test.mjs", strict_tools=strict_tools)
        return
    tests = sorted(Path(p).relative_to(ROOT).as_posix() for p in glob.glob(str(ROOT / "tests/js/*.test.mjs")))
    if not tests:
        r.run_step("js-unit-tests", lambda: ("SKIP", "no tests/js/*.test.mjs found yet", "node --test"))
        return
    r.run_cmd_step(
        "js-unit-tests",
        ["node", "--test", *tests],
        ok_detail=f"{len(tests)} JS test suite(s) passed",
    )


def step_cargo(
    r: Runner,
    *,
    run_clippy: bool = False,
    run_tests: bool = False,
    strict_tools: bool = False,
) -> None:
    manifest = ROOT / "desktop/src-tauri/Cargo.toml"
    if not manifest.is_file():
        r.run_step("desktop-rust", lambda: ("SKIP", "desktop/src-tauri/Cargo.toml not present", "cargo"))
        return
    if not which("cargo"):
        record_missing_tool(r, "desktop-rust", "cargo", "cargo check", strict_tools=strict_tools)
        return
    if not has_webkit_dev():
        record_missing_tool(
            r,
            "desktop-rust",
            "webkit2gtk",
            "pkg-config --exists webkit2gtk-4.1",
            strict_tools=strict_tools,
            warn_on_pr=True,
            detail_prefix="webkit2gtk-4.1 dev headers missing",
        )
        return

    def _run() -> tuple[str, str, str]:
        checks: list[tuple[str, list[str]]] = [
            ("cargo check", ["cargo", "check", "--manifest-path", "desktop/src-tauri/Cargo.toml"])
        ]
        if run_clippy:
            checks.append(("cargo clippy", ["cargo", "clippy", "--manifest-path", "desktop/src-tauri/Cargo.toml"]))
        if run_tests:
            checks.append(("cargo test --lib", ["cargo", "test", "--lib", "--manifest-path", "desktop/src-tauri/Cargo.toml"]))
        last_cmd = ""
        for _lbl, cmd in checks:
            proc = run_cmd(cmd)
            last_cmd = " ".join(cmd)
            if proc.returncode != 0:
                return ("FAIL", tail(proc), last_cmd)
        return ("PASS", " + ".join(lbl for lbl, _ in checks) + " passed", last_cmd)

    r.run_step("desktop-rust", _run)


def step_go_vet_and_arch(r: Runner, *, strict_tools: bool = False) -> bool:
    if not which("go"):
        record_missing_tool(r, "go-vet", "go", "go vet ./...", strict_tools=strict_tools)
        return False
    pkgs = go_packages_with_files("cmd", "internal")
    if not pkgs:
        r.run_step("go-vet", lambda: ("SKIP", "no Go packages yet under cmd/ or internal/", "go vet"))
        return False
    r.run_cmd_step("go-vet", ["go", "vet", "./..."])
    if (ROOT / "internal/archtest/arch_test.go").is_file():
        r.run_cmd_step("go-archtest", ["go", "test", "-count=1", "./internal/archtest"])
    return True


def step_go_generate_and_build(r: Runner, tmp_dir: Path, *, strict_tools: bool = False) -> Path | None:
    if not which("go"):
        record_missing_tool(r, "go-build", "go", "go build ./cmd/infohub", strict_tools=strict_tools)
        return None
    if (ROOT / "internal/webui").is_dir() and any((ROOT / "internal/webui").glob("*.go")):
        r.run_cmd_step("go-generate-webui", ["go", "generate", "./internal/webui"])
    else:
        r.run_step("go-generate-webui", lambda: ("SKIP", "internal/webui Go generator not present yet", "go generate"))
    if not has_cmd_infohub():
        r.run_step("go-build", lambda: ("SKIP", "cmd/infohub has no Go files yet", "go build ./cmd/infohub"))
        return None
    bin_path = tmp_dir / "infohub"
    res = r.run_cmd_step("go-build", ["go", "build", "-o", str(bin_path), "./cmd/infohub"], ok_detail=f"built {bin_path.name}")
    return bin_path if res.status == "PASS" and bin_path.is_file() else None


def step_windows_cross_compile(r: Runner, tmp_dir: Path, *, strict_tools: bool = True) -> None:
    if not which("go"):
        record_missing_tool(r, "go-build-windows", "go", "GOOS=windows GOARCH=amd64 go build", strict_tools=strict_tools)
        return
    if not has_cmd_infohub():
        status = "FAIL" if strict_tools else "SKIP"
        r.run_step("go-build-windows", lambda: (status, "cmd/infohub has no Go files yet", "go build windows/amd64"))
        return
    out = tmp_dir / "InfoHub-go.exe"
    r.run_cmd_step(
        "go-build-windows",
        ["go", "build", "-ldflags=-s -w", "-o", str(out), "./cmd/infohub"],
        extra_env={"CGO_ENABLED": "0", "GOOS": "windows", "GOARCH": "amd64"},
        ok_detail="zero-CGo windows/amd64 build passed",
    )


def step_browser_smoke(r: Runner, bin_path: Path | None, *, strict_tools: bool) -> None:
    smoke = ROOT / "scripts/dev/smoke_browser_boot.py"
    if not smoke.is_file():
        r.run_step("browser-boot-smoke", lambda: ("SKIP", "smoke_browser_boot.py not present", "smoke_browser_boot.py"))
        return
    if bin_path is None:
        r.run_step("browser-boot-smoke", lambda: ("SKIP", "infohub binary not built", "smoke_browser_boot.py"))
        return
    chrome = discover_chromium()
    if not chrome:
        record_missing_tool(
            r,
            "browser-boot-smoke",
            "chromium",
            "smoke_browser_boot.py --require-browser",
            strict_tools=strict_tools,
            warn_on_pr=True,
            detail_prefix="headless Chromium not found",
        )
        return
    r.run_cmd_step(
        "browser-boot-smoke",
        [sys.executable, "-B", str(smoke.relative_to(ROOT)), "--binary", str(bin_path), "--require-browser"],
        extra_env={"INFOHUB_SMOKE_CHROME": chrome},
    )


def step_public_export_scan(r: Runner) -> None:
    pub = ROOT / "scripts/publish_public.py"
    if not pub.is_file():
        r.run_step(
            "public-export-scan",
            lambda: ("SKIP", "publish_public.py not present (public checkout)", "publish_public.py --scan-only"),
        )
        return
    r.run_cmd_step(
        "public-export-scan",
        [sys.executable, "-B", str(pub.relative_to(ROOT)), "--scan-only"],
    )


def step_public_export_dry_run(r: Runner) -> None:
    pub = ROOT / "scripts/publish_public.py"
    pub_repo = ENV.get("INFOHUB_PUBLIC_REPO", "").strip()
    if not pub.is_file() or not pub_repo:
        r.run_step("public-export-dry-run", lambda: ("SKIP", "INFOHUB_PUBLIC_REPO not configured", "publish_public.py --dry-run"))
        return
    if not (Path(pub_repo) / ".git").exists():
        r.run_step("public-export-dry-run", lambda: ("SKIP", f"{pub_repo} is not a git repo", "publish_public.py --dry-run"))
        return
    r.run_cmd_step(
        "public-export-dry-run",
        [sys.executable, "-B", str(pub.relative_to(ROOT)), "--public", pub_repo, "--dry-run"],
    )


def step_static_linters(r: Runner, base: str | None, *, strict_tools: bool) -> None:
    rev = base or "HEAD~1"
    rev_ok = run_cmd(["git", "rev-parse", "--verify", "--quiet", rev]).returncode == 0

    if which("golangci-lint") and (ROOT / ".golangci.yml").is_file() and go_packages_with_files("cmd", "internal"):
        flag = f"--new-from-rev={rev}" if rev_ok else "--new"
        r.run_cmd_step("golangci-lint", ["golangci-lint", "run", "--config", ".golangci.yml", flag])
    else:
        record_missing_tool(r, "golangci-lint", "golangci-lint", "golangci-lint run", strict_tools=strict_tools)

    js_targets = [d for d in ("web/js", "tests/js") if (ROOT / d).is_dir()]
    if which("biome") and (ROOT / "biome.json").is_file() and js_targets:
        r.run_cmd_step("biome", ["biome", "lint", "--config-path=biome.json", *js_targets])
    else:
        record_missing_tool(r, "biome", "biome", "biome lint", strict_tools=strict_tools)

    py_targets = ["scripts/dev"] + sorted(p.relative_to(ROOT).as_posix() for p in (ROOT / "scripts").glob("*_sidecar.py"))
    py_targets = [p for p in py_targets if (ROOT / p).exists()]
    if which("ruff") and py_targets:
        r.run_cmd_step("ruff", ["ruff", "check", "--select", "E9,F63,F7,F82,W605", *py_targets])
    else:
        record_missing_tool(r, "ruff", "ruff", "ruff check", strict_tools=strict_tools)

    if which("gitleaks"):
        log_opt = f"--log-opts={rev}..HEAD" if rev_ok else "--log-opts=-n 1"
        r.run_cmd_step("gitleaks", ["gitleaks", "git", "--redact", log_opt])
    else:
        record_missing_tool(r, "gitleaks", "gitleaks", "gitleaks git", strict_tools=strict_tools)

    sh_files = sorted(
        p.relative_to(ROOT).as_posix()
        for pat in (".githooks/*", "scripts/dev/*.sh")
        for p in ROOT.glob(pat)
        if p.is_file()
    )
    if sh_files:
        if which("shellcheck"):
            r.run_cmd_step("shellcheck", ["shellcheck", "-S", "error", *sh_files])
        else:
            record_missing_tool(r, "shellcheck", "shellcheck", "shellcheck -S error", strict_tools=strict_tools)

    wf_files = sorted(p.relative_to(ROOT).as_posix() for p in ROOT.glob(".github/workflows/*.yml") if p.is_file())
    if wf_files:
        if which("actionlint"):
            r.run_cmd_step("actionlint", ["actionlint", *wf_files])
        else:
            record_missing_tool(r, "actionlint", "actionlint", "actionlint", strict_tools=strict_tools)
