// Copyright (c) 2026 Raymon Yip (MasterYip).
// SPDX-License-Identifier: MIT

/**
 * Pointer interaction controller aligned with ARK-Studio's graph view:
 * - Right-drag anywhere (node or empty canvas) pans the view.
 * - Right-click without moving opens the node context menu (handles both
 *   Firefox/Linux early contextmenu and Windows post-mouseup contextmenu).
 * - Middle-drag also pans.
 * - Left-drag on a node moves it without permanently pinning it; left-click
 *   within threshold opens the unit. Left-drag on empty canvas still pans.
 */
export function createGraphPointerController({
  view,
  pick,
  toWorld,
  setCursor = () => {},
  onOpenUnit = () => {},
  onShowMenu = () => {},
  onHover = () => {},
  onWakeAlpha = () => {},
  onDragChange = () => {},
} = {}) {
  let drag = null;
  let pan = null;
  let suppressContextMenu = false;

  const setDrag = (next) => {
    drag = next;
    onDragChange(drag?.node || null);
  };

  const restoreCursor = (e) => {
    if (!e) {
      setCursor("grab");
      return;
    }
    const h = pick(toWorld(e));
    setCursor(h ? "pointer" : "grab");
  };

  return {
    get active() {
      return !!(drag || pan);
    },
    get dragNode() {
      return drag?.node || null;
    },
    onMouseDown(e) {
      if (e.button === 2) {
        e.preventDefault?.();
        suppressContextMenu = false;
        setDrag(null);
        pan = {
          right: true,
          middle: false,
          moved: false,
          contextMenuPending: false,
          startX: e.clientX,
          startY: e.clientY,
          ox: view.tx,
          oy: view.ty,
        };
        setCursor("grabbing");
        return;
      }
      if (e.button === 1) {
        e.preventDefault?.();
        setDrag(null);
        pan = {
          right: false,
          middle: true,
          moved: false,
          contextMenuPending: false,
          startX: e.clientX,
          startY: e.clientY,
          ox: view.tx,
          oy: view.ty,
        };
        setCursor("grabbing");
        return;
      }
      if (e.button !== 0) return;
      const w = toWorld(e);
      const n = pick(w);
      if (n) {
        pan = null;
        setDrag({
          node: n,
          moved: false,
          startX: e.clientX,
          startY: e.clientY,
          dx: n.p.x - w.x,
          dy: n.p.y - w.y,
        });
      } else {
        setDrag(null);
        pan = {
          right: false,
          middle: false,
          moved: false,
          contextMenuPending: false,
          startX: e.clientX,
          startY: e.clientY,
          ox: view.tx,
          oy: view.ty,
        };
      }
      setCursor("grabbing");
    },
    onMouseMove(e) {
      if (drag) {
        const dx = e.clientX - drag.startX;
        const dy = e.clientY - drag.startY;
        if (Math.abs(dx) + Math.abs(dy) > 3) drag.moved = true;
        const w = toWorld(e);
        drag.node.p.x = w.x + drag.dx;
        drag.node.p.y = w.y + drag.dy;
        drag.node.p.vx = 0;
        drag.node.p.vy = 0;
        onWakeAlpha(0.3);
        return;
      }
      if (pan) {
        const dx = e.clientX - pan.startX;
        const dy = e.clientY - pan.startY;
        if (Math.abs(dx) + Math.abs(dy) > 3) pan.moved = true;
        view.tx = pan.ox + dx;
        view.ty = pan.oy + dy;
        return;
      }
      const h = pick(toWorld(e));
      onHover(h);
    },
    onMouseUp(e, { cancelled = false } = {}) {
      if (!cancelled && e && e.button !== 0 && e.button !== 1 && e.button !== 2) return;
      if (pan) {
        const cur = pan;
        if (!cancelled && e && e.button === 2 && !cur.right) return;
        if (!cancelled && e && e.button === 1 && !cur.middle) return;
        if (!cancelled && e && e.button === 0 && (cur.right || cur.middle)) return;
        if (!cancelled && e && Math.abs(e.clientX - cur.startX) + Math.abs(e.clientY - cur.startY) > 5) {
          cur.moved = true;
        }
        pan = null;
        restoreCursor(e);
        if (cur.right) {
          suppressContextMenu = cur.moved || cancelled || cur.contextMenuPending;
          if (!cur.moved && !cancelled && cur.contextMenuPending && e) {
            const n = pick(toWorld(e));
            if (n) onShowMenu(e, n);
          }
          return;
        }
        if (!cur.moved && !cancelled && !cur.middle && e) {
          const n = pick(toWorld(e));
          if (n) onOpenUnit(n.id, { x: e.clientX, y: e.clientY });
        }
        return;
      }
      if (drag) {
        if (!cancelled && e && e.button !== 0) return;
        const cur = drag;
        if (!cancelled && e && Math.abs(e.clientX - cur.startX) + Math.abs(e.clientY - cur.startY) > 5) {
          cur.moved = true;
        }
        setDrag(null);
        restoreCursor(e);
        if (!cur.moved && !cancelled && e) {
          onOpenUnit(cur.node.id, { x: e.clientX, y: e.clientY });
        }
      }
    },
    onContextMenu(e) {
      e.preventDefault?.();
      if (pan?.right) {
        pan.contextMenuPending = true;
        return;
      }
      if (suppressContextMenu && (e.button === 2 || e.button === undefined)) {
        suppressContextMenu = false;
        return;
      }
      const n = pick(toWorld(e));
      if (n) onShowMenu(e, n);
    },
    onMouseLeave() {
      if (!drag && !pan) onHover(null);
    },
    rebindNode(byId) {
      if (drag) {
        const next = byId.get(drag.node.id);
        setDrag(next ? { ...drag, node: next } : null);
      }
    },
    cancel() {
      if (pan?.right) suppressContextMenu = true;
      pan = null;
      setDrag(null);
      setCursor("grab");
      onHover(null);
    },
  };
}
