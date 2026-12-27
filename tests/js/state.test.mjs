// Copyright (c) 2026 Raymon Yip (MasterYip). SPDX-License-Identifier: MIT
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { beforeEach, describe, it } from "node:test";

const store = new Map();
globalThis.localStorage = {
  getItem: (k) => (store.has(k) ? store.get(k) : null),
  setItem: (k, v) => store.set(k, String(v)),
  removeItem: (k) => store.delete(k),
  clear: () => store.clear(),
};

const st = await import("../../web/js/state.js");

describe("state & D-0887 panel filters", () => {
  beforeEach(() => {
    store.clear();
    st.state.panelFilters = {};
    st.state.scope = "";
    st.state.serverScope = "mine";
    st.resetExploreFilters();
  });

  it("resolves panel filter precedence: URL > saved > user default > system preset", () => {
    // 1. System preset + user default scope
    st.state.serverScope = "mine";
    const base = st.resolvePanelFilter("today:todo");
    assert.equal(base.activityDays, 7);
    assert.equal(base.dueDays, 7);
    assert.equal(base.effectiveScope, "mine");

    // 2. User default scope updates inherited panels
    st.setScope("all");
    assert.equal(st.getPanelFilter("today:todo").effectiveScope, "all");

    // 3. Saved panel preference overrides user default & system preset
    st.setPanelFilter("today:todo", { activityDays: 14, scopeMode: "mine", kinds: ["todo", "question"] });
    const saved = st.getPanelFilter("today:todo");
    assert.equal(saved.activityDays, 14);
    assert.equal(saved.effectiveScope, "mine");
    assert.deepEqual(saved.kinds, ["todo", "question"]);

    // 4. URL explicit params override saved panel preference
    const withUrl = st.getPanelFilter("today:todo", { activityDays: 30, scopeMode: "all" });
    assert.equal(withUrl.activityDays, 30);
    assert.equal(withUrl.effectiveScope, "all");
  });

  it("persists panel filters to panelFilters.v1 and resets only the target panel", () => {
    st.setPanelFilter("today:todo", { activityDays: 14, pageSize: 100 });
    st.setPanelFilter("today:schedule", { dueDays: 30 });
    const raw = JSON.parse(store.get(st.PANEL_FILTER_KEY));
    assert.equal(raw["today:todo"].activityDays, 14);
    assert.equal(raw["today:schedule"].dueDays, 30);

    st.resetPanelFilter("today:todo");
    assert.equal(st.getPanelFilter("today:todo").activityDays, 7);
    assert.equal(st.getPanelFilter("today:schedule").dueDays, 30);
  });

  it("counts active overrides accurately", () => {
    const def = st.getPanelFilter("today:todo");
    assert.equal(st.countActiveFilters("today:todo", def), 0);
    const modified = st.setPanelFilter("today:todo", { activityDays: 14, includeOverdue: false });
    assert.equal(st.countActiveFilters("today:todo", modified), 2);
  });

  it("builds unit query parameters independently for activity vs due windows", () => {
    const cfg = st.setPanelFilter("today:todo", {
      kinds: ["question"],
      statuses: ["open"],
      activityDays: 14,
      dueDays: 0,
      dueSince: "2026-12-01",
      dueUntil: "2026-12-31",
      includeOverdue: false,
      includeUndated: true,
      scopeMode: "all",
      pageSize: 50,
    });
    const params = st.buildUnitQuery(cfg);
    assert.equal(params.get("kind"), "question");
    assert.equal(params.get("status"), "open");
    assert.equal(params.get("days"), "14");
    assert.equal(params.get("due_since"), "2026-12-01");
    assert.equal(params.get("due_until"), "2026-12-31");
    assert.equal(params.get("include_overdue"), "0");
    assert.equal(params.get("include_undated"), "1");
    assert.equal(params.get("mine"), "0");
    assert.equal(params.get("limit"), "50");

    const emptyKinds = st.buildUnitQuery({ ...cfg, kinds: [] });
    assert.equal(emptyKinds.get("kind"), "__none__");
  });

  it("preserves exploreFilters kindsMode and __none__ sentinel", () => {
    st.state.exploreFilters.kindsMode = "custom";
    st.state.exploreFilters.kinds = [];
    st.saveExploreFilters();
    const qs = new URLSearchParams(st.exploreQuery());
    assert.equal(qs.get("kind"), "__none__");

    st.resetExploreFilters();
    const qs2 = new URLSearchParams(st.exploreQuery());
    assert.equal(qs2.get("kind"), "");
  });

  it("matches shared buildUnitQuery <-> BuildUnitFilter contract fixture", () => {
    const fixture = JSON.parse(
      readFileSync(new URL("../contracts/unit_query_cases.json", import.meta.url), "utf8"),
    );
    assert.ok(Array.isArray(fixture.cases) && fixture.cases.length >= 6);
    for (const tc of fixture.cases) {
      st.state.scope = "";
      st.state.serverScope = tc.serverScope || "mine";
      const params = st.buildUnitQuery(tc.panelCfg, tc.extra);
      const got = Object.fromEntries(params.entries());
      assert.deepEqual(got, tc.expectedQuery, `contract case failed: ${tc.name}`);
    }
  });

  it("round-trips graphControl slider mapping and persists column widths", () => {
    for (const key of ["repulsion", "distance", "gravity", "damping"]) {
      const mapped = st.graphControl(key, 50);
      const back = st.graphControl(key, mapped, true);
      assert.ok(Math.abs(back - 50) < 0.01, `${key}: ${back}`);
    }
    st.saveColWidths("today", 3, [0.8, 1.2, 1.0]);
    assert.deepEqual(st.loadColWidths("today", 3), [0.8, 1.2, 1.0]);
    assert.deepEqual(st.loadColWidths("missing", 2), [1, 1.35]);
  });
});
