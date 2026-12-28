#!/usr/bin/env python3
# Copyright (c) 2026 Raymon Yip (MasterYip).
# SPDX-License-Identifier: MIT
"""Unified zero-dependency 5-tier quality gate & pre-flight runner for InfoHub.

Tiers (strictly nested: G0 ⊂ G1 ⊂ G2 ⊂ G3 ⊂ G4):
  --staged      G0: Fast (<3s) pre-commit guard on staged files.
  --push        G1: Diff-aware pre-push check routed across affected domains.
  --deploy      G2: Full core build/test pre-deploy gate.
  --pr          G3: Full PR gate (race tests, browser smoke, linters, cargo, export dry-run).
  --release     G4: Release gate (G3 + zero-CGo windows/amd64 cross-compile, strict tools).
  --list-gates  Print the G0-G4 tier matrix and exit 0.

Options:
  --json                 Emit machine-readable JSON report to stdout (logs go to stderr).
  --base <ref>           Override diff base ref for --push mode.
  --files <...>          Override staged file list for --staged mode.
  --strict-tools         Fail on missing optional tools in --pr mode.
  --allow-missing-tools  Downgrade missing tools from FAIL to WARN in --release mode.
"""
from __future__ import annotations

import argparse
import json
import sys
import tempfile
import time
from dataclasses import asdict
from pathlib import Path

try:
    from scripts.dev import preflight_steps as steps
except ImportError:
    import preflight_steps as steps  # type: ignore[no-redef]

ROOT = steps.ROOT
Runner = steps.Runner
_run = steps.run_cmd
_which = steps.which
_tail = steps.tail

GATES_SPEC = [
    {
        "tier": "G0",
        "flag": "--staged",
        "target_time": "<3s",
        "summary": "Pre-commit guard on staged files",
        "checks": [
            "blocked secret/db files (*.db, *.sqlite*, .env, *.local.*, ark-token*, users.local.json)",
            ">2 MiB file size guard & conflict marker scan",
            "MIT SPDX header check on staged owned files",
            "gofmt -l on staged .go files & node --check on staged JS files",
            "arch_ratchet.py --check (800-line ceiling + Tarjan SCC zero JS import cycles)",
            "optional warn-only shellcheck & actionlint on staged files",
        ],
    },
    {
        "tier": "G1",
        "flag": "--push",
        "target_time": "~10-30s",
        "summary": "Diff-aware pre-push check across affected domains (G0 ⊂ G1)",
        "checks": [
            "global invariants: secret/size on changed, conflict markers, SPDX headers, arch_ratchet",
            "standalone publish_public.py --scan-only export safety scan (when present)",
            "go domain: gofmt, go vet, internal/archtest, affected go test -short -race (includes dist freshness & query contract tests when touched)",
            "web domain: node --test tests/js/*.test.mjs (includes I18N_ZH duplicate-key guard & buildUnitQuery contract test)",
            "desktop domain: cargo check (when desktop/ changed and GTK/webkit2gtk available)",
            "python domain: py_compile check on scripts/*.py",
        ],
    },
    {
        "tier": "G2",
        "flag": "--deploy",
        "target_time": "~30-60s",
        "summary": "Full pre-deploy core build & test gate (G1 ⊂ G2)",
        "checks": [
            "all G1 invariants + standalone publish_public.py --scan-only (when present)",
            "full gofmt + go vet + internal/archtest + core Go -race tests (incl. internal/ark & internal/server @ARK contract/502 error tests, internal/webui/webui_test.go dist freshness & BuildUnitFilter contract test)",
            "TestPerfRatchet check",
            "all tests/js/*.test.mjs (incl. tests/js/ark_push.test.mjs, tests/js/i18n.test.mjs duplicate-key guard & tests/contracts/unit_query_cases.json) + scripts Python py_compile",
            "go generate ./internal/webui + go build ./cmd/infohub",
            "cargo check (when desktop/src-tauri and webkit2gtk available)",
        ],
    },
    {
        "tier": "G3",
        "flag": "--pr",
        "target_time": "~2-5m",
        "summary": "Full PR pre-flight verification suite (G2 ⊂ G3)",
        "checks": [
            "everything in G2 + full go test -race ./... (incl. dist freshness & query contract tests)",
            "extended smoke_browser_boot.py headless Chromium check: Graph/Gantt/Search/Filter/unit-menu (warns if absent unless --strict-tools)",
            "cargo clippy & cargo test --lib (when GTK/webkit2gtk available)",
            "static linters: golangci-lint, biome (incl. noUndeclaredVariables), ruff, gitleaks, shellcheck, actionlint",
            "standalone publish_public.py --scan-only (when present) + --dry-run (when INFOHUB_PUBLIC_REPO is configured)",
        ],
    },
    {
        "tier": "G4",
        "flag": "--release",
        "target_time": "~3-8m",
        "summary": "Offline release gate with strict tool enforcement (G3 ⊂ G4)",
        "checks": [
            "everything in G3 (incl. biome noUndeclaredVariables, extended Chromium smoke, export safety scan)",
            "GOOS=windows GOARCH=amd64 CGO_ENABLED=0 zero-CGo cross-compile check",
            "--strict-tools enabled by default (override with --allow-missing-tools)",
        ],
    },
]


def format_gates_list() -> str:
    lines = ["InfoHub 5-Tier Quality Gates (strict nesting: G0 ⊂ G1 ⊂ G2 ⊂ G3 ⊂ G4)", ""]
    for gate in GATES_SPEC:
        lines.append(f"{gate['tier']}  {gate['flag']:<10} [{gate['target_time']:<7}]  {gate['summary']}")
        lines.extend(f"      - {chk}" for chk in gate["checks"])
        lines.append("")
    lines.append("Strictness flags:")
    lines.append("  --strict-tools         Fail on missing optional tools in --pr.")
    lines.append("  --allow-missing-tools  Downgrade missing tools from FAIL to WARN in --release.")
    return "\n".join(lines)


def _git_rev() -> str:
    p = _run(["git", "rev-parse", "--short", "HEAD"])
    return p.stdout.strip() if p.returncode == 0 else "unknown"


def _git_branch() -> str:
    p = _run(["git", "rev-parse", "--abbrev-ref", "HEAD"])
    return p.stdout.strip() if p.returncode == 0 and p.stdout.strip() else "unknown"


def _staged_files() -> list[str]:
    p = _run(["git", "diff", "--cached", "--name-only", "--diff-filter=ACMR"])
    return [ln.strip() for ln in p.stdout.splitlines() if ln.strip()] if p.returncode == 0 else []


def _tracked_owned_files() -> list[str]:
    p = _run(["git", "ls-files"])
    if p.returncode != 0:
        return []
    return [
        ln.strip() for ln in p.stdout.splitlines()
        if ln.strip() and not ln.strip().startswith(("infohub/", "web/vendor/", "internal/webui/dist/"))
    ]


def _detect_push_base(explicit: str | None) -> str | None:
    if explicit:
        return explicit
    for candidate in ("@{u}", "origin/main", "main", "HEAD~1"):
        if _run(["git", "rev-parse", "--verify", "--quiet", candidate]).returncode == 0:
            return candidate
    return None


def _push_changed_files(base: str | None) -> list[str]:
    if base:
        p = _run(["git", "diff", "--name-only", "--diff-filter=ACMR", f"{base}...HEAD"])
        if p.returncode == 0:
            files = [ln.strip() for ln in p.stdout.splitlines() if ln.strip()]
            if files:
                return files
    p = _run(["git", "diff-tree", "--no-commit-id", "--name-only", "-r", "--diff-filter=ACMR", "HEAD"])
    return [ln.strip() for ln in p.stdout.splitlines() if ln.strip()] if p.returncode == 0 else []


def _classify_domains(files: list[str]) -> set[str]:
    domains: set[str] = set()
    for rel in files:
        if rel.startswith(("cmd/", "internal/")) or rel in {"go.mod", "go.sum"}:
            domains.add("go")
        if rel.startswith(("web/", "tests/js/")) or rel == "biome.json":
            domains.add("web")
        if rel.startswith("desktop/"):
            domains.add("desktop")
        if rel.startswith("scripts/") and rel.endswith(".py"):
            domains.add("python")
        if rel.startswith((".github/", ".githooks/")):
            domains.add("ci")
    return domains


def _run_global_invariants(r: Runner, changed_or_tracked: list[str]) -> None:
    steps.step_secret_and_size(r, changed_or_tracked, "invariant")
    steps.step_conflict_markers(r, changed_or_tracked, "conflict-markers")
    r.run_cmd_step("spdx-headers", [sys.executable, "-B", "scripts/dev/apply_license_headers.py", "--check"])
    r.run_cmd_step("arch-ratchet", [sys.executable, "-B", "scripts/dev/arch_ratchet.py", "--check"])


def _owned_python_scripts() -> list[str]:
    scripts = sorted(p.relative_to(ROOT).as_posix() for p in (ROOT / "scripts/dev").glob("*.py"))
    scripts.extend(sorted(p.relative_to(ROOT).as_posix() for p in (ROOT / "scripts").glob("*_sidecar.py")))
    return scripts


def run_staged(r: Runner, files: list[str]) -> set[str]:
    domains = _classify_domains(files)
    existing = [f for f in files if (ROOT / f).is_file()]
    steps.step_secret_and_size(r, files, "staged")
    steps.step_conflict_markers(r, existing, "staged-conflict-markers")

    if existing:
        r.run_cmd_step(
            "staged-spdx-headers",
            [sys.executable, "-B", "scripts/dev/apply_license_headers.py", "--check", "--files", *existing],
        )
    else:
        r.run_step("staged-spdx-headers", lambda: ("SKIP", "no staged files", "apply_license_headers.py"))

    steps.step_gofmt(r, existing)

    js_files = [f for f in existing if f.startswith(("web/js/", "tests/js/")) and f.endswith((".js", ".mjs"))]
    if js_files:
        def _js_syntax() -> tuple[str, str, str]:
            bad = [f"{rel}: {_tail(p, 4)}" for rel in js_files if (p := _run(["node", "--check", rel])).returncode != 0]
            return ("FAIL", "\n".join(bad), "node --check") if bad else ("PASS", f"{len(js_files)} JS file(s) syntax OK", "node --check")

        r.run_step("staged-js-syntax", _js_syntax)
    else:
        r.run_step("staged-js-syntax", lambda: ("SKIP", "no staged web/js or tests/js files", "node --check"))

    r.run_cmd_step("arch-ratchet", [sys.executable, "-B", "scripts/dev/arch_ratchet.py", "--check"])

    staged_shell = [f for f in existing if f.endswith(".sh") or f.startswith(".githooks/")]
    if staged_shell:
        if _which("shellcheck"):
            r.run_cmd_step("shellcheck", ["shellcheck", *staged_shell], warn_only=True)
        else:
            r.run_step("shellcheck", lambda: ("SKIP", "shellcheck not installed (optional)", "shellcheck"))
    staged_wf = [f for f in existing if f.startswith(".github/workflows/") and f.endswith((".yml", ".yaml"))]
    if staged_wf:
        if _which("actionlint"):
            r.run_cmd_step("actionlint", ["actionlint", *staged_wf], warn_only=True)
        else:
            r.run_step("actionlint", lambda: ("SKIP", "actionlint not installed (optional)", "actionlint"))
    return domains


def run_push(r: Runner, base_arg: str | None) -> set[str]:
    base = _detect_push_base(base_arg)
    changed = _push_changed_files(base)
    domains = _classify_domains(changed)
    r.log(f"Diff-aware --push (base={base or 'HEAD'}, changed={len(changed)}, domains={sorted(domains) or ['core']})")
    _run_global_invariants(r, changed or _tracked_owned_files())
    steps.step_public_export_scan(r)

    if "go" in domains:
        steps.step_gofmt(r)
        if steps.step_go_vet_and_arch(r):
            pkgs = sorted({
                "./" + Path(f).parent.as_posix()
                for f in changed
                if f.startswith(("cmd/", "internal/")) and f.endswith(".go") and (ROOT / f).is_file()
            })
            pkgs = [p for p in pkgs if p != "./internal/archtest"]
            if pkgs:
                r.run_cmd_step("go-affected-short-race", ["go", "test", "-short", "-race", *pkgs])

    if "web" in domains:
        steps.step_js_tests(r)
    if "desktop" in domains:
        steps.step_cargo(r, run_clippy=False, run_tests=False)
    if "python" in domains:
        steps.step_python_syntax(r, changed)
    return domains


def run_deploy(r: Runner) -> set[str]:
    domains = {"go", "web", "desktop", "python"}
    _run_global_invariants(r, _tracked_owned_files())
    steps.step_public_export_scan(r)
    steps.step_gofmt(r)
    if steps.step_go_vet_and_arch(r):
        pkgs = [p for p in steps.go_packages_with_files("internal") if p != "./internal/archtest"]
        if pkgs:
            r.run_cmd_step("go-core-race", ["go", "test", "-race", *pkgs])
            r.run_cmd_step("go-perf-ratchet", ["go", "test", "-count=1", "-run", "TestPerfRatchet", *pkgs])
    steps.step_js_tests(r)
    steps.step_python_syntax(r, _owned_python_scripts())
    with tempfile.TemporaryDirectory(prefix="infohub-deploy-") as tmp:
        steps.step_go_generate_and_build(r, Path(tmp))
    steps.step_cargo(r, run_clippy=False, run_tests=False)
    return domains


def run_pr_or_release(
    r: Runner,
    *,
    release: bool,
    strict_tools: bool = False,
    allow_missing_tools: bool = False,
) -> set[str]:
    effective_strict = strict_tools or (release and not allow_missing_tools)
    domains = {"go", "web", "desktop", "python", "ci"}
    _run_global_invariants(r, _tracked_owned_files())
    steps.step_gofmt(r, strict_tools=effective_strict)
    go_ok = steps.step_go_vet_and_arch(r, strict_tools=effective_strict)
    if go_ok:
        r.run_cmd_step("go-test-race-all", ["go", "test", "-race", "./..."])
        pkgs = [p for p in steps.go_packages_with_files("cmd", "internal") if p != "./internal/archtest"]
        if pkgs:
            r.run_cmd_step("go-perf-ratchet", ["go", "test", "-count=1", "-run", "TestPerfRatchet", *pkgs])
    steps.step_js_tests(r, strict_tools=effective_strict)
    steps.step_python_syntax(r, _owned_python_scripts())

    with tempfile.TemporaryDirectory(prefix="infohub-preflight-") as tmp:
        tmp_dir = Path(tmp)
        bin_path = steps.step_go_generate_and_build(r, tmp_dir, strict_tools=effective_strict)
        steps.step_browser_smoke(r, bin_path, strict_tools=effective_strict)
        if release:
            steps.step_windows_cross_compile(r, tmp_dir, strict_tools=effective_strict)

    steps.step_cargo(r, run_clippy=True, run_tests=True, strict_tools=effective_strict)
    steps.step_public_export_scan(r)
    steps.step_public_export_dry_run(r)
    steps.step_static_linters(r, _detect_push_base(None), strict_tools=effective_strict)
    return domains


def build_parser() -> argparse.ArgumentParser:
    parser = argparse.ArgumentParser(description="InfoHub unified 5-tier pre-flight quality gate.")
    mode_grp = parser.add_mutually_exclusive_group(required=True)
    mode_grp.add_argument("--staged", action="store_true", help="G0: Fast (<3s) pre-commit guard.")
    mode_grp.add_argument("--push", action="store_true", help="G1: Diff-aware pre-push check.")
    mode_grp.add_argument("--deploy", action="store_true", help="G2: Core build/test pre-deploy gate.")
    mode_grp.add_argument("--pr", action="store_true", help="G3: Full PR pre-flight suite.")
    mode_grp.add_argument("--release", action="store_true", help="G4: Release gate with Windows cross-compile.")
    mode_grp.add_argument("--list-gates", action="store_true", help="Print G0-G4 matrix and exit 0.")
    parser.add_argument("--json", action="store_true", help="Emit JSON report to stdout (logs to stderr).")
    parser.add_argument("--base", default=None, help="Base git ref for --push diff routing.")
    parser.add_argument("--files", nargs="*", default=None, help="Explicit file list for --staged mode.")
    parser.add_argument("--strict-tools", action="store_true", help="Fail on missing optional tools in --pr.")
    parser.add_argument("--allow-missing-tools", action="store_true", help="Downgrade missing tools to WARN in --release.")
    return parser


def main(argv: list[str] | None = None) -> int:
    parser = build_parser()
    args = parser.parse_args(argv)
    if args.strict_tools and args.allow_missing_tools:
        parser.error("--strict-tools and --allow-missing-tools are mutually exclusive")

    if args.list_gates:
        print(json.dumps(GATES_SPEC, indent=2, ensure_ascii=False) if args.json else format_gates_list())
        return 0

    mode = "staged" if args.staged else "push" if args.push else "deploy" if args.deploy else "pr" if args.pr else "release"
    t0 = time.monotonic()
    runner = Runner(json_mode=args.json)
    runner.log(f"=== InfoHub Preflight ({mode}) ===")

    if args.staged:
        domains = run_staged(runner, args.files if args.files is not None else _staged_files())
    elif args.push:
        domains = run_push(runner, args.base)
    elif args.deploy:
        domains = run_deploy(runner)
    else:
        domains = run_pr_or_release(
            runner,
            release=args.release,
            strict_tools=args.strict_tools,
            allow_missing_tools=args.allow_missing_tools,
        )

    total_s = round(time.monotonic() - t0, 3)
    failed = [s for s in runner.results if s.status == "FAIL"]
    ok = len(failed) == 0
    summary = {
        "mode": mode,
        "ok": ok,
        "exit_code": 0 if ok else 1,
        "git_rev": _git_rev(),
        "branch": _git_branch(),
        "duration_s": total_s,
        "domains": sorted(domains),
        "counts": {
            "pass": sum(1 for s in runner.results if s.status == "PASS"),
            "fail": len(failed),
            "warn": sum(1 for s in runner.results if s.status == "WARN"),
            "skip": sum(1 for s in runner.results if s.status == "SKIP"),
        },
        "steps": [asdict(s) for s in runner.results],
    }
    runner.log(
        f"=== Preflight ({mode}): {'PASS' if ok else 'FAIL'} in {total_s:.2f}s "
        f"(pass={summary['counts']['pass']} fail={summary['counts']['fail']} "
        f"warn={summary['counts']['warn']} skip={summary['counts']['skip']}) ==="
    )
    if args.json:
        print(json.dumps(summary, indent=2, ensure_ascii=False))
    return 0 if ok else 1


if __name__ == "__main__":
    raise SystemExit(main())
