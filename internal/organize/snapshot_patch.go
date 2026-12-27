// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT

package organize

import (
	"context"
	"time"
)

// PatchUnitScalar applies a clone-on-write update to a single unit record inside
// the cached immutable *Snapshot when only scalar fields changed, avoiding a full
// unit_messages JOIN messages rebuild on every Done/Ignore/Edit click.
// Falls back to Invalidate when the snapshot is missing, dirty, or raced.
func (c *SnapshotCache) PatchUnitScalar(ctx context.Context, uid int64, beforeGen, afterGen uint64, mutate func(*UnitRec)) bool {
	c.buildMu.Lock()
	defer c.buildMu.Unlock()

	cur := c.snap.Load()
	if cur == nil || c.dirty.Load() || cur.WriteGen != beforeGen || afterGen != beforeGen+1 {
		c.dirty.Store(true)
		return false
	}
	dv, dvErr := c.st.DB().DataVersion(ctx)
	if dvErr != nil || dv != cur.DataVersion {
		c.dirty.Store(true)
		return false
	}
	orig, ok := cur.Units[uid]
	if !ok {
		c.dirty.Store(true)
		return false
	}

	patched := *orig
	mutate(&patched)

	nextUnits := make(map[int64]*UnitRec, len(cur.Units))
	for k, v := range cur.Units {
		nextUnits[k] = v
	}
	nextUnits[uid] = &patched

	nextAll := make([]*UnitRec, len(cur.All))
	copy(nextAll, cur.All)
	for i, v := range nextAll {
		if v.ID == uid {
			nextAll[i] = &patched
			break
		}
	}

	nextSnap := *cur
	nextSnap.WriteGen = afterGen
	nextSnap.Units = nextUnits
	nextSnap.All = nextAll
	c.lastCheck.Store(time.Now().UnixNano())
	c.snap.Store(&nextSnap)
	return true
}
