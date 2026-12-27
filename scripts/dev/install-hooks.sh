#!/usr/bin/env bash
# Copyright (c) 2026 Raymon Yip (MasterYip).
# SPDX-License-Identifier: MIT
# Install local Git hooks for InfoHub quality gates (G0 pre-commit, G1 pre-push, Conventional Commits).
set -euo pipefail

ROOT="$(git rev-parse --show-toplevel 2>/dev/null || pwd)"
cd "$ROOT"

for hook in pre-commit pre-push commit-msg; do
  if [ ! -f ".githooks/$hook" ]; then
    echo "FAIL: missing .githooks/$hook" >&2
    exit 1
  fi
  chmod +x ".githooks/$hook"
done

git config core.hooksPath .githooks
echo "OK: configured core.hooksPath=.githooks (pre-commit, pre-push, commit-msg enabled)."
