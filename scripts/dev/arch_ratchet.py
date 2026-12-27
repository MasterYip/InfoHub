#!/usr/bin/env python3
# Copyright (c) 2026 Raymon Yip (MasterYip).
# SPDX-License-Identifier: MIT
"""Architecture ratchet guard for InfoHub.

Enforces monotonically tightening structural limits aligned with ARK Studio:
  1. All new owned source files under cmd/, internal/, web/js/, web/css/,
     desktop/src-tauri/src/, and scripts/dev/ must stay <= 800 lines.
  2. Grandfathered oversized files recorded in scripts/dev/arch_ratchet_baseline.json
     may only shrink, never grow.
  3. Zero new static ES module import cycles under web/js/ (Tarjan SCC).

Usage:
    python3 -B scripts/dev/arch_ratchet.py --check
    python3 -B scripts/dev/arch_ratchet.py --tighten
    python3 -B scripts/dev/arch_ratchet.py --init
"""
from __future__ import annotations

import argparse
import json
import os
import re
import sys
from pathlib import Path

BASELINE_REL = Path("scripts/dev/arch_ratchet_baseline.json")

AREA_SPECS = {
    "go_cmd": {
        "root": "cmd",
        "exts": {".go"},
        "skip_suffixes": ("_test.go",),
        "skip_prefixes": (),
        "max_new_lines": 800,
    },
    "go_internal": {
        "root": "internal",
        "exts": {".go"},
        "skip_suffixes": ("_test.go",),
        "skip_prefixes": ("internal/webui/dist/",),
        "max_new_lines": 800,
    },
    "web_js": {
        "root": "web/js",
        "exts": {".js", ".mjs", ".cjs"},
        "skip_suffixes": (),
        "skip_prefixes": ("web/vendor/",),
        "max_new_lines": 800,
    },
    "web_css": {
        "root": "web/css",
        "exts": {".css"},
        "skip_suffixes": (),
        "skip_prefixes": ("web/vendor/",),
        "max_new_lines": 800,
    },
    "desktop_rust": {
        "root": "desktop/src-tauri/src",
        "exts": {".rs"},
        "skip_suffixes": (),
        "skip_prefixes": (),
        "max_new_lines": 800,
    },
    "scripts_dev": {
        "root": "scripts/dev",
        "exts": {".py", ".sh", ".mjs", ".js"},
        "skip_suffixes": (),
        "skip_prefixes": (),
        "max_new_lines": 800,
    },
}

EXCLUDED_DIRS = {".git", "vendor", "node_modules", "target", "dist", "build", "__pycache__"}
IMPORT_RE = re.compile(r"""(?:import|export)\s+(?:[^'"]*?\s+from\s+)?['"](\.[^'"]+)['"]""")


def repo_root() -> Path:
    return Path(__file__).resolve().parents[2]


def count_lines(path: Path) -> int:
    with path.open("rb") as fh:
        return sum(1 for _ in fh)


def scan_oversized(root: Path) -> dict[str, int]:
    oversized: dict[str, int] = {}
    for spec in AREA_SPECS.values():
        base = root / spec["root"]
        if not base.exists():
            continue
        ceiling = spec["max_new_lines"]
        for dirpath, dirnames, filenames in os.walk(base):
            dirnames[:] = sorted(d for d in dirnames if d not in EXCLUDED_DIRS)
            for fname in sorted(filenames):
                p = Path(dirpath) / fname
                if p.suffix.lower() not in spec["exts"]:
                    continue
                rel = p.relative_to(root).as_posix()
                if any(rel.endswith(suf) for suf in spec["skip_suffixes"]):
                    continue
                if any(rel.startswith(pre) for pre in spec["skip_prefixes"]):
                    continue
                lines = count_lines(p)
                if lines > ceiling:
                    oversized[rel] = lines
    return dict(sorted(oversized.items()))


def scan_web_js_cycles(root: Path) -> list[list[str]]:
    js_root = root / "web/js"
    if not js_root.exists():
        return []
    root_resolved = root.resolve()
    graph: dict[str, list[str]] = {}
    for p in sorted(js_root.rglob("*")):
        if not p.is_file() or p.suffix.lower() not in {".js", ".mjs"}:
            continue
        rel = p.relative_to(root).as_posix()
        try:
            text = p.read_text(encoding="utf-8", errors="ignore")
        except OSError:
            continue
        deps: list[str] = []
        for m in IMPORT_RE.finditer(text):
            raw = m.group(1)
            candidate = (p.parent / raw).resolve()
            if not candidate.is_file():
                for ext in (".js", ".mjs"):
                    alt = (p.parent / (raw + ext)).resolve()
                    if alt.is_file():
                        candidate = alt
                        break
            if candidate.is_file():
                try:
                    trel = candidate.relative_to(root_resolved).as_posix()
                    if trel.startswith("web/js/"):
                        deps.append(trel)
                except ValueError:
                    pass
        graph[rel] = sorted(set(deps))

    index = 0
    stack: list[str] = []
    on_stack: set[str] = set()
    indices: dict[str, int] = {}
    lowlink: dict[str, int] = {}
    sccs: list[list[str]] = []

    def strongconnect(v: str) -> None:
        nonlocal index
        indices[v] = index
        lowlink[v] = index
        index += 1
        stack.append(v)
        on_stack.add(v)
        for w in graph.get(v, ()):
            if w not in indices:
                strongconnect(w)
                lowlink[v] = min(lowlink[v], lowlink[w])
            elif w in on_stack:
                lowlink[v] = min(lowlink[v], indices[w])
        if lowlink[v] == indices[v]:
            comp: list[str] = []
            while True:
                w = stack.pop()
                on_stack.remove(w)
                comp.append(w)
                if w == v:
                    break
            if len(comp) > 1:
                sccs.append(sorted(comp))

    sys.setrecursionlimit(max(4000, len(graph) * 4))
    for node in sorted(graph):
        if node not in indices:
            strongconnect(node)
    return sorted(sccs)


def load_baseline(root: Path) -> dict:
    bp = root / BASELINE_REL
    if not bp.is_file():
        raise FileNotFoundError(f"Missing baseline {bp}; run with --init first.")
    return json.loads(bp.read_text(encoding="utf-8"))


def save_baseline(root: Path, data: dict) -> None:
    bp = root / BASELINE_REL
    bp.write_text(json.dumps(data, ensure_ascii=False, indent=2) + "\n", encoding="utf-8")


def main() -> int:
    parser = argparse.ArgumentParser(description="InfoHub architecture ratchet guard.")
    group = parser.add_mutually_exclusive_group(required=True)
    group.add_argument("--check", action="store_true")
    group.add_argument("--tighten", action="store_true")
    group.add_argument("--init", action="store_true")
    args = parser.parse_args()

    root = repo_root()
    current_over = scan_oversized(root)
    current_sccs = scan_web_js_cycles(root)
    cycle_members = sorted({n for comp in current_sccs for n in comp})

    if args.init:
        data = {
            "max_new_file_lines": 800,
            "oversized_files": current_over,
            "web_js_cycle_members": cycle_members,
        }
        save_baseline(root, data)
        print(
            f"INIT: recorded {len(current_over)} oversized file(s), "
            f"{len(cycle_members)} JS cycle member(s) in {BASELINE_REL.as_posix()}."
        )
        return 0

    baseline = load_baseline(root)
    base_over: dict[str, int] = baseline.get("oversized_files", {})
    base_cycles: set[str] = set(baseline.get("web_js_cycle_members", []))

    if args.tighten:
        new_over: dict[str, int] = {}
        shrunk = 0
        removed = 0
        for path, old_limit in sorted(base_over.items()):
            cur = current_over.get(path)
            if cur is None:
                removed += 1
                continue
            if cur < old_limit:
                shrunk += 1
                new_over[path] = cur
            else:
                new_over[path] = old_limit
        new_cycles = sorted(set(cycle_members) & base_cycles)
        baseline["oversized_files"] = new_over
        baseline["web_js_cycle_members"] = new_cycles
        save_baseline(root, baseline)
        print(
            f"TIGHTENED: {shrunk} lowered, {removed} graduated <=800 lines; "
            f"remaining oversized={len(new_over)}, cycle_members={len(new_cycles)}."
        )
        return 0

    errors: list[str] = []
    for path, lines in current_over.items():
        if path not in base_over:
            errors.append(f"NEW oversized file (>800 lines): {path} ({lines} lines)")
        elif lines > base_over[path]:
            errors.append(f"GROWN oversized file: {path} grew {base_over[path]} -> {lines} (+{lines - base_over[path]})")

    new_cycle_nodes = sorted(set(cycle_members) - base_cycles)
    if new_cycle_nodes:
        errors.append(f"NEW Web JS import cycle members ({len(new_cycle_nodes)}): {', '.join(new_cycle_nodes[:12])}")

    if errors:
        print(f"FAIL: architecture ratchet detected {len(errors)} regression(s):", file=sys.stderr)
        for err in errors:
            print(f"  - {err}", file=sys.stderr)
        return 1

    slack = sum(1 for p, lim in base_over.items() if current_over.get(p, 0) < lim)
    print(
        f"OK: architecture ratchet passed ({len(current_over)} grandfathered >800L file(s), "
        f"{len(cycle_members)} JS cycle member(s); {slack} ready to --tighten)."
    )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
