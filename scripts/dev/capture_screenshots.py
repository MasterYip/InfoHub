#!/usr/bin/env python3
# Copyright (c) 2026 Raymon Yip (MasterYip).
# SPDX-License-Identifier: MIT
"""Convenience wrapper capturing light/dark x key views x desktop/mobile screenshots."""
from __future__ import annotations

import argparse
import subprocess
import sys
from pathlib import Path

ROOT = Path(__file__).resolve().parents[2]
SMOKE_SCRIPT = ROOT / "scripts/dev/smoke_browser_boot.py"


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="Capture InfoHub UI screenshots via headless Chromium CDP.")
    parser.add_argument("--binary", default="bin/infohub", help="Path to built infohub binary.")
    parser.add_argument("--out", default="artifacts/screenshots", help="Output directory for PNG captures.")
    parser.add_argument("--viewports", default="desktop,mobile", help="Comma-separated viewports.")
    parser.add_argument("--themes", default="light,dark", help="Comma-separated themes.")
    parser.add_argument("--tabs", default="today,explore,groups,live,chat,status,settings", help="Comma-separated tabs.")
    parser.add_argument("--require-browser", action="store_true", help="Fail if Chromium is unavailable.")
    args = parser.parse_args(argv)

    cmd = [
        sys.executable,
        "-B",
        str(SMOKE_SCRIPT),
        "--binary",
        args.binary,
        "--screenshots",
        args.out,
        "--viewports",
        args.viewports,
        "--themes",
        args.themes,
        "--tabs",
        args.tabs,
    ]
    if args.require_browser:
        cmd.append("--require-browser")
    return subprocess.run(cmd, cwd=str(ROOT), check=False).returncode


if __name__ == "__main__":
    raise SystemExit(main())
