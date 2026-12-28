# InfoHub Quality Gates (G0-G4)

InfoHub adopts a strictly nested 5-tier quality gate system modeled on ARK Studio's
`F-0302` gate ledger:

```text
G0 (--staged)  ⊂  G1 (--push)  ⊂  G2 (--deploy)  ⊂  G3 (--pr)  ⊂  G4 (--release)
```

All tiers are driven by the zero-dependency Python stdlib runner
[preflight.py](../scripts/dev/preflight.py) (with helpers in
[preflight_steps.py](../scripts/dev/preflight_steps.py)).

## Quick Start

```bash
# Install local Git hooks (core.hooksPath=.githooks)
bash scripts/dev/install-hooks.sh

# Inspect the tier matrix
python3 -B scripts/dev/preflight.py --list-gates

# Run individual tiers
python3 -B scripts/dev/preflight.py --staged
python3 -B scripts/dev/preflight.py --push
bash scripts/dev/verify_consistency.sh --fast   # G2 (--deploy)
bash scripts/dev/verify_consistency.sh          # G3 (--pr)
python3 -B scripts/dev/preflight.py --release
```

Machine-readable JSON output is available on every tier via `--json` (progress
logs go to stderr, JSON summary goes to stdout).

## Tier Matrix

| Tier | Flag | Target | Entrypoint | Checks |
| --- | --- | --- | --- | --- |
| G0 | `--staged` | `<3s` | `.githooks/pre-commit` | Secret/DB blocklist (`*.db`, `*.sqlite*`, `.env`, `*.local.*`, `ark-token*`, `users.local.json`), `>2 MiB` file guard, conflict markers, MIT SPDX headers, `gofmt -l`, staged JS `node --check`, `arch_ratchet.py --check`, warn-only `shellcheck` / `actionlint`. |
| G1 | `--push` | `~10-30s` | `.githooks/pre-push` | Global invariants (secret/size on changed, conflict markers, SPDX, `arch_ratchet.py --check`), standalone `publish_public.py --scan-only` export safety scan (skipped in public checkouts), plus diff-aware domain routing: Go (`gofmt`, `go vet`, `internal/archtest`, affected `go test -short -race`, incl. `internal/webui/webui_test.go` dist freshness & `BuildUnitFilter` contract tests when touched), Web (`node --test tests/js/*.test.mjs`, incl. `I18N_ZH` dup-key guard & `buildUnitQuery` contract test), Desktop (`cargo check` when GTK/webkit2gtk available), Python (`py_compile` on `scripts/*.py`). |
| G2 | `--deploy` | `~30-60s` | `verify_consistency.sh --fast` | All G1 invariants + standalone `publish_public.py --scan-only` (when present) + full `gofmt`, `go vet`, `internal/archtest`, core `-race` tests (incl. `internal/ark` & `internal/server` `@ARK` API contract / upstream `401→502` / settings token semantics, `internal/webui/webui_test.go` dist freshness & `BuildUnitFilter` contract test), `TestPerfRatchet`, all `tests/js/*.test.mjs` (incl. `tests/js/ark_push.test.mjs`, `tests/js/i18n.test.mjs` duplicate-key guard & `tests/contracts/unit_query_cases.json`), `scripts/` Python syntax check, `go generate ./internal/webui`, `go build ./cmd/infohub`, `cargo check` (when available). |
| G3 | `--pr` | `~2-5m` | `verify_consistency.sh` / CI | All G2 checks + full `go test -race ./...`, extended `smoke_browser_boot.py` headless Chromium smoke covering Graph/Gantt/Search/Filter/unit-menu (WARN if absent unless `--strict-tools`), `cargo clippy` + `cargo test --lib` (when GTK available), static linters (`golangci-lint`, `biome` incl. `noUndeclaredVariables`, `ruff`, `gitleaks`, `shellcheck`, `actionlint`), standalone `publish_public.py --scan-only` (when present) + `--dry-run` (when `INFOHUB_PUBLIC_REPO` is configured). |
| G4 | `--release` | `~3-8m` | Release workflow | All G3 checks (incl. `biome` `noUndeclaredVariables`, extended Chromium smoke, export safety scan) + `GOOS=windows GOARCH=amd64 CGO_ENABLED=0` zero-CGo cross-compile check. Missing tools **FAIL** by default unless `--allow-missing-tools` is passed. |

## Strictness Flags

- `--strict-tools`: Fail (instead of SKIP/WARN) when optional tools are missing in `--pr`.
- `--allow-missing-tools`: Downgrade missing tools from FAIL to WARN in `--release`.
- `--base <ref>`: Override diff base reference in `--push`.
- `--files <...>`: Override staged file list in `--staged`.

`--strict-tools` and `--allow-missing-tools` are mutually exclusive.

## Tool Environment Auto-Discovery

`preflight_steps.py` automatically prepends these directories to `PATH` when they
exist:

- `~/.local/bin`
- `~/.cargo/bin`
- `~/go/bin`
- `/usr/local/go/bin`
- `~/ark-dev/go/bin`

If `GOPATH` is unset and `~/ark-dev/gopath` or `~/ark-dev/go/bin` exists, `GOPATH`
defaults to `~/ark-dev/gopath`.

Chromium auto-discovery checks `INFOHUB_SMOKE_CHROME`, `ARK_SMOKE_CHROME`, `CHROME`,
`PATH` (`chromium`, `chromium-browser`, `google-chrome`, `google-chrome-stable`),
`~/.cache/ms-playwright/chromium*`, `~/.cache/google-chrome-for-testing*`, and
`~/.local/share/chrome*`.

## Local Tool Installation (No Sudo)

Install optional G3/G4 tools into `~/.local/bin` and `~/ark-dev` without root:

```bash
mkdir -p ~/.local/bin ~/ark-dev

# Go linters -> ~/ark-dev/gopath/bin (or symlink/copy into ~/.local/bin)
GOBIN=~/.local/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@latest
GOBIN=~/.local/bin go install github.com/rhysd/actionlint/cmd/actionlint@latest

# Ruff (Python syntax/undef checks) -> ~/.local/bin
uv tool install ruff || pip install --user ruff

# Biome 1.9.4 (JS lint incl. noUndeclaredVariables) -> ~/.local/bin
curl -fsSL https://github.com/biomejs/biome/releases/download/cli%2Fv1.9.4/biome-linux-x64 \
  -o ~/.local/bin/biome && chmod +x ~/.local/bin/biome

# Gitleaks & ShellCheck (pin desired release versions) -> ~/.local/bin
GITLEAKS_VER=8.24.2
curl -fsSL "https://github.com/gitleaks/gitleaks/releases/download/v${GITLEAKS_VER}/gitleaks_${GITLEAKS_VER}_linux_x64.tar.gz" \
  | tar -xz -C ~/.local/bin gitleaks
SHELLCHECK_VER=0.10.0
curl -fsSL "https://github.com/koalaman/shellcheck/releases/download/v${SHELLCHECK_VER}/shellcheck-v${SHELLCHECK_VER}.linux.x86_64.tar.xz" \
  | tar -xJ --strip-components=1 -C ~/.local/bin "shellcheck-v${SHELLCHECK_VER}/shellcheck"

# Headless Chrome for Testing -> ~/.cache/google-chrome-for-testing-headless (auto-discovered)
# Or install Playwright Chromium: npx --yes playwright install chromium
# Or extract chrome-headless-shell-linux64.zip into ~/.cache/google-chrome-for-testing/
```

## Architecture Ratchet & Baseline

[arch_ratchet.py](../scripts/dev/arch_ratchet.py) enforces two monotonically
tightening structural invariants tracked in
[arch_ratchet_baseline.json](../scripts/dev/arch_ratchet_baseline.json):

1. **800-line ceiling** on all new source files under `cmd/`, `internal/`
   (excluding `*_test.go` and `internal/webui/dist/`), `web/js/`, `web/css/`,
   `desktop/src-tauri/src/`, and `scripts/dev/`.
2. **Zero new static ES module import cycles** under `web/js/` (Tarjan SCC).

Commands:

```bash
python3 -B scripts/dev/arch_ratchet.py --check
python3 -B scripts/dev/arch_ratchet.py --tighten
python3 -B scripts/dev/arch_ratchet.py --init
```

## License Header Scope & Exclusions

[apply_license_headers.py](../scripts/dev/apply_license_headers.py) enforces:

- `Copyright (c) 2026 Raymon Yip (MasterYip).`
- `SPDX-License-Identifier: MIT`

**Owned paths:** `cmd/`, `internal/`, `web/`, `desktop/src-tauri/`, `scripts/dev/`,
`tests/js/`, optional private `scripts/*_sidecar.py`, and `.githooks/{pre-commit,pre-push,commit-msg}`.

**Exclusions:** `vendor/`, `web/vendor/`, `infohub/` (grandfathered legacy Python),
`internal/webui/dist/`, `desktop/src-tauri/target/`, `desktop/src-tauri/gen/`,
`node_modules/`, `dist/`, `build/`, `__pycache__/`, and files marked generated
(`Code generated`, `DO NOT EDIT.`, `Generated by`, `Generated from`).

All design token CSS files (`web/css/color-tokens.css`, `web/css/style-presets.css`,
`web/css/style-tokens.css`) are native InfoHub MIT-licensed files (rewritten per D-0890).

## Private-Only & Non-Published Files

- Optional private source sidecar wrappers (`scripts/*_sidecar.py`) wrap local-only
  readers without modifying shared core packages. They are excluded from public
  exports alongside private source directories.
- `scripts/publish_public.py --scan-only` runs automatically in G1-G4 when present
  (assembling `HEAD`, applying excludes/scrubs/overrides, and scanning for private
  literals in a temp dir with no public repo checkout required). Inside public
  checkouts where `scripts/publish_public.py` is absent, the step records `SKIP` cleanly.
- `bin/` (local Go binaries) and `desktop/src-tauri/target/` (Rust/Tauri build
  output) are excluded from public exports in `scripts/publish_public.py`.
- Private source directories and personal configs (`config/*.local.*`, `data/*.db*`,
  `ark-token*`) are never committed or published.

## Commit Message Policy

`.githooks/commit-msg` validates Conventional Commits (`<type>(<scope>): <summary>`).
It is warning-only by default; set `INFOHUB_STRICT_COMMIT_MSG=1` to reject
non-conforming subjects.

## Headless Browser Smoke & Screenshots

```bash
# Smoke test only (stdlib-only CDP, zero external Python deps)
python3 -B scripts/dev/smoke_browser_boot.py --binary bin/infohub

# Capture light/dark x key views x desktop/mobile screenshots
python3 -B scripts/dev/capture_screenshots.py --binary bin/infohub --out artifacts/screenshots
```

## Regression Gate Ledger (P12)

Defects caught in testing or independent review receive regression tests wired
into the G0-G4 suites (security and auth checks run in G2 `go-core-race`, G3
`go-test-race-all`, and G4):

| Ref | Defect | Regression Test | Gate Tier | Notes |
| --- | --- | --- | --- | --- |
| `F-0343` P1-1 | Read bearer token bypassed ordinary write POST routes and organize queue scope checks | `internal/server/security_test.go`: `TestBearerScopeMatrix`, `TestInvalidAndScopedBearerWhenAuthOptional` | G1 (diff), G2, G3, G4 | Verifies all 21 ordinary POST routes + write tool return `403 forbidden` with `details.required="write"`; `/api/agent/next` and `/api/agent/submit` require `organize`; invalid Bearer returns `401` even when auth is optional. |
| `F-0343` P1-2 | Anonymous read-only viewer allowed non-loopback `hub.viewer.bind` (and silently ignored bind errors) | `internal/server/security_test.go`: `TestIsLoopbackBind`, `TestViewerRefusesNonLoopbackAndGuardsHost`, `TestViewerListenErrorPropagates` | G1 (diff), G2, G3, G4 | Refuses `0.0.0.0`, `::`, `[::]`, empty string, and non-loopback hosts unconditionally at `server.New` and `ListenAndServe`; enforces strict loopback `Host` header check on viewer; propagates listener bind errors. |
| `F-0343` P1-3 | `TestReadLatencyUnder10msOn2000Units` flaked under `-race` (`10.35ms` vs `10ms`) | `internal/organize/organize_test.go`, `race_off_test.go`, `race_on_test.go` | G1 (diff), G2, G3, G4 | Keeps strict `10ms` ceiling for non-race runs and applies a `100ms` regression ceiling under `-race`; full warm HTTP p50/p95 budgets remain enforced non-race by `TestPerfRatchet` in G2-G4. |
| `T-1041` bonus | `GET /api/agent/v1/tools` returned `500` because `ToolDef.Handler` lacked `json:"-"` | `internal/server/security_test.go`: `TestBearerScopeMatrix` | G1 (diff), G2, G3, G4 | Caught immediately while adding the read-token GET regression suite; fixed by adding `json:"-"` on `apps.ToolDef.Handler`. |
| `F-0349` P1-1/P1-2/P2-1 | Graph drag permanently pinned nodes; Gantt CSS used `--bg2`/`--lane`/`--line-soft` instead of `--input-bg` + `color-mix`; `#app-brand` excluded from desktop drag | `tests/js/graph_layout.test.mjs`: `F-0349 parity regressions` | G1 (diff), G2, G3, G4 | Restores drag-frame-only locking, original Gantt surface/grid tokens, and `#app-brand` drag/dblclick maximize (>3px threshold preserves Home click). |
| `T-1050` search-icon overlap | `input:not([type=...]):not(...):not(...)` base reset had `(0,3,1)` specificity and overrode `.search-wrap .search-input` (`(0,2,0)`), `.tag-editor-row input`, `.fp-dates input`, and `.login-field input` | `tests/js/views_contract.test.mjs`: `base input reset specificity` | G1 (diff), G2, G3, G4 | Wraps base `:not(...)` chain in `:where(...)` (`(0,0,1)` specificity) so topbar search pill padding/radius/bg and component input overrides apply cleanly. |
| `T-1050` graph right-drag | Graph view only panned on left-drag on empty canvas, diverging from ARK-Studio's right-drag pan interaction | `tests/js/graph_layout.test.mjs`: `ARK-aligned graph right-click drag pan` | G1 (diff), G2, G3, G4 | Adds `createGraphPointerController`: right-drag anywhere (and middle-drag) pans; suppresses context menu after drag; handles Linux early and Windows late contextmenu order; preserves left-drag node movement without permanent pin. |
| `T-1050` graph edges missing | `renderGraph`'s `applyData` kept a stale `if (drag)` reference after moving `drag` into `createGraphPointerController`, throwing `ReferenceError: drag is not defined` before populating `edges` | `tests/js/graph_layout.test.mjs`: `renderGraph populates edges and draws edge lines without ReferenceError` | G1 (diff), G2, G3, G4 | Adds `pointer.rebindNode(byId)` and verifies `renderGraph` + canvas draw calls render `edges`, `countEl`, and light-theme edge stroke `rgba(15,23,42,.16)` cleanly. |
| `T-1050` Today Done/Ignore latency | `handleUnitPost` called `a.invalidate()` and synchronously ran `GetUnit`, forcing a full 160K-message snapshot rebuild on every Done/Ignore click while the card waited before disappearing | `internal/organize/organize_test.go`: `TestUpdateUnitScalarPatchesSnapshotWithoutRebuild` | G1 (diff), G2, G3, G4 | Adds clone-on-write `SnapshotCache.PatchUnitScalar` for scalar `UpdateUnit` changes, `?minimal=1` fast response on `POST /api/unit/{id}`, and instant optimistic hiding with error rollback in `unit-card.js`. |
| `T-1050` menu expand edge clip | Expanding `"Push to ARK..."` note box inside `.unit-menu` (or `"Custom"` dates inside `.fp-popover`) grew height/width after open-time clamping, clipping off the viewport edge | `tests/js/views_contract.test.mjs`: `unit-menu viewport clamping on expand` | G1 (diff), G2, G3, G4 | Exports `clampFixedRect`, re-clamps `.unit-menu` via `onLayoutChange` + `ResizeObserver` (with `preventScroll: true` focus), and repositions `.fp-popover` when custom dates expand. |
| `T-1050` button & font scale | `.btn.primary` shared `.primary-btn` sizing after `.btn.sm`, making `Send` taller/bolder than `Cancel` (`btn ghost sm`) | `tests/js/views_contract.test.mjs`: `button scale & ARK typography alignment` | G1 (diff), G2, G3, G4 | Makes `.btn.primary` a color-only variant and declares `.btn.sm` after color variants; aligns `.btn` / `.primary-btn` / `.ghost-btn` font family, size, and weight with ARK-Studio. |
| `T-1050` scheduler deadline | Scheduled AI tasks ran with hardcoded `context.WithTimeout(ctx, 120*time.Second)` and LLM HTTP clients defaulted to `180s` timeout, failing long prompts with `context deadline exceeded` | `internal/apps/apps_test.go`: `TestSchedulerRunsWithoutDeadline` | G1 (diff), G2, G3, G4 | Removes the 120s deadline in `scheduler.go` and defaults `chat.go` / `providers.go` HTTP client timeout to `0` (still honoring explicit positive `timeout_seconds` config). |
| `T-1050` status layout & run log | Status view scrolled the outer page alongside inner lanes, `.run .t` timestamps wrapped to two lines, and spend KPI showed raw floating-point digits | `tests/js/views_contract.test.mjs`: `status viewport layout & run log styling` | G1 (diff), G2, G3, G4 | Locks `.status-page` to viewport height with independent lane scroll, aligns `.run` columns with `max-content`/`nowrap` timestamps & uniform status badges, and formats USD values cleanly via `formatUsd`. |
| `F-0351` full-pages UX audit | Parallel audit found Gantt `overflow: hidden` breaking sticky headers, Search `teach` sending `value: undefined`, `buildUnitQuery` multi-status mismatch, Groups `can_refresh` & `teach`/`organize-now` account scoping, Settings 120s wipe & decimal budget/select clipping, Chat fixed height/streaming bugs, Filter popover teleport, and outer scrollbar `28px` math | `internal/organize/filter_test.go`, `internal/server/server_test.go`, `tests/js/views_contract.test.mjs`: `F-0351 full-pages UX audit regressions` | G1 (diff), G2, G3, G4 | Lands Lanes A-D + `views.css` + `i18n.js` fixes across all views and shared components. |
| `D-0900` Today filter dedup | Inline `typeChips` (`todayHide` → `hide_*`) and `Activity in` (`recentDays`) duplicated and desynced with the `Filter` popover (`panelFilters.v1`) | `tests/js/views_contract.test.mjs`: `D-0900 Today single-source-of-truth panel filters` | G1 (diff), G2, G3, G4 | Converges Today lanes onto `panelFilters.v1`, adds `1d` window to `filter-popover.js`, and renders a compact summary strip with Reset only when overrides are active. |
| `T-1055` CI shellcheck | Shell scripts and hook files triggered `shellcheck` errors under strict G3/CI runs | `shellcheck -S error` via `preflight.py` / CI | G0 (warn), G3, G4 | Fixes shellcheck findings across tracked scripts and `.githooks/` so G3/CI shell checks stay clean. |
| `T-1055` extended Chromium smoke | Boot-only smoke check missed interactive regressions across primary views and menus | `scripts/dev/smoke_browser_boot.py` (extended Chromium checks) | G3, G4 | Hardens Chromium discovery (`google-chrome-for-testing*`, `~/.local/share/chrome*`) and exercises Graph, Gantt, Search, Filter, and unit-menu flows. |
| `T-1055` undeclared JS vars | Stale variable references (such as removed controller bindings) bypassed syntax-only checks | `biome lint` (`correctness.noUndeclaredVariables`) in `biome.json` | G3, G4 | Catches undeclared globals/variables across `web/js` and `tests/js` before merge. |
| `T-1055` `I18N_ZH` dup keys | Duplicate object keys in translation maps silently shadowed earlier entries | `tests/js/i18n.test.mjs` | G1 (diff), G2, G3, G4 | Guards against duplicate keys in `I18N_ZH` alongside runtime JS unit tests. |
| `T-1055` `dist` freshness | Embedded `internal/webui/dist` assets could drift stale relative to `web/` source changes | `internal/webui/webui_test.go` | G1 (diff), G2, G3, G4 | Verifies embedded `internal/webui/dist` stays in sync with `web/` sources under Go tests. |
| `T-1055` query filter contract | JS `buildUnitQuery` and Go `BuildUnitFilter` could drift silently on filter serialization/parsing | `tests/contracts/unit_query_cases.json` (shared JS + Go contract tests) | G1 (diff), G2, G3, G4 | Exercises shared query-filter cases in both `tests/js/*.test.mjs` and Go tests to lock parity. |
| `T-1055` export scan shift-left | Public-export safety scanning only ran in G3/G4 when `INFOHUB_PUBLIC_REPO` was configured | `scripts/publish_public.py --scan-only` (`step_public_export_scan`) | G1, G2, G3, G4 | Runs standalone export + scrub + safety scan in a temp dir on every G1-G4 run when `publish_public.py` exists; skips cleanly in public checkouts. |
| `T-1111` 6-param filter contract | `buildUnitQuery` emitted `activity_since/until`, `due_since/until`, `include_overdue/undated`, which `BuildUnitFilter` silently ignored | `tests/contracts/unit_query_cases.json` + `internal/organize/filter_test.go`: `TestBuildUnitFilterSharedContract`, `TestBuildUnitFilterDateBoundsAndOverdueUndated` | G1 (diff), G2, G3, G4 | Adds `BuildUnitFilterInLocation`, `IncludeOverdue`/`IncludeUndated`, overdue-rescue parity with `today.js`, partial-bound guards, and UTC vs UTC+8 coverage. |
| `T-1111` `/api/tags` filter parity | `handleTags` only checked `tags`/`kind`/`status`/`q`, ignoring `statuses` and date/overdue/undated/mine filters | `internal/server/server_test.go`: `TestTagsFilterParityAndMultiStatus` | G1 (diff), G2, G3, G4 | Aligns `/api/tags` filter activation with `/api/units` and `/api/graph` while leaving parameterless `/api/tags` and `days`-only fast paths untouched. |
| `F-0344` P2 malformed Bearer header | `hasBearerHeader` matched `"bearer "` only, letting `Authorization: Bearer`, `Bearer   `, or `Bearer\t<tok>` fall through to full-scope anonymous `local` in optional-auth mode | `internal/server/security_test.go`: `TestInvalidAndScopedBearerWhenAuthOptional` | G1 (diff), G2, G3, G4 | Uses `strings.Fields` scheme check matching `auth.Manager.CheckBearer` and verifies `401` on malformed Bearer headers while leaving non-Bearer schemes untouched. |
| `F-0410` P1-1 Windows DPAPI token storage | Go `TokenStore` defaulted to `PlainProtector` on Windows instead of DPAPI encryption matching Python `win32crypt`; concurrent save/load triggered NTFS `os.Rename` `Access is denied` | `internal/ark/token_test.go`, `internal/ark/token_windows_test.go`: `TestTokenStoreProtectorDispatchAndPlainFallback`, `TestTokenStoreNilProtectorUsesDefault`, `TestTokenStoreErrorMessagesDoNotLeakSecret`, `TestTokenStoreConcurrentSaveAndLoad`, `TestDPAPIProtectorRoundTripOverwriteAndMigration`, `TestDPAPIProtectorCrossInterop` | G1 (diff), G2, G3, G4 (incl. zero-CGo Windows build) | Pure-Go `crypt32.dll` `DPAPIProtector` (`CRYPTPROTECT_UI_FORBIDDEN=0x1`, description `"Info Hub ARK inbox token"`), legacy `"plain"` read compatibility, `sync.RWMutex` + atomic `CreateTemp`/rename overwrite (fixes Windows NTFS race), secret-free error messages, and SFTR Python↔Go DPAPI interop self-test. |
| `F-0410` P1-2/P1-3/P2 + `F-0422` P2 `@ARK` parity | `@ARK` lacked `GatherContext`, AI/rule unit creation, `organize_ready` wait & `UrgentPending` wakeup, `Original:` source links, UTF-8/non-string error handling, config hot reload, `task_context` live SQL/`RecordUsage`/blank-brief checks, `ark.token` i18n, and path-free token errors | `internal/ark/batch3_regression_test.go`, `internal/organize/task_context_b3_test.go`, `internal/ark/token_windows_test.go` | G1 (diff), G2, G3, G4 | Adds `mention_context.go` (`organizeReady`, `GatherContext`, `llmForm`, `deterministicMentionTitle`, `contextLines`), `UrgentPending` 3s loop with 60s error backoff, `Config.ReloadIfChanged`, `Original:`/`Original @ARK message:` safe HTTP(S) links, live SQL `ContextCandidates`, `RecordUsage` error propagation, whitespace brief rejection, `TokenStore`/`routes_write` path-free errors, and Python DPAPI input format assertion. |
| `F-0423` P1 corrupt `settings.local.json` reload | `ReadSettings` swallowed read/JSON errors as `{}`, causing `ReloadIfChanged` to revert overrides (re-enabling `ark.mentions`) and cache the broken signature; `SaveSettings`/`ReloadIfChanged` also lacked serialization | `internal/ark/batch3_regression_test.go`: `TestBatch3CorruptAndUnreadableSettingsPreserveOverridesAndRecover` + Codex `TestReviewSettingsReload` | G1 (diff), G2, G3, G4 | Adds `readSettingsStrict()` distinguishing `ErrNotExist` from read/parse failures, serializes `SaveSettings` & `ReloadIfChanged` via `fileMu`, uses `CreateTemp` atomic write in `SaveSettings`, preserves previous config & signatures on error, and strengthens payload assertions (`due_at`, `source_ref`, `source_url`, 64 KiB cap, fixed kind map, `meta.related_units`). |
