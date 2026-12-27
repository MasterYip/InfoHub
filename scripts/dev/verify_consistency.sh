#!/usr/bin/env bash
# Copyright (c) 2026 Raymon Yip (MasterYip).
# SPDX-License-Identifier: MIT
# Thin wrapper delegating consistency checks to scripts/dev/preflight.py.
#   --fast  -> G2 (--deploy)
#   default -> G3 (--pr)
set -euo pipefail

ROOT="$(git rev-parse --show-toplevel 2>/dev/null || pwd)"
cd "$ROOT"

MODE="--pr"
if [ "${1:-}" = "--fast" ]; then
  MODE="--deploy"
  shift
fi

exec python3 -B scripts/dev/preflight.py "$MODE" "$@"
