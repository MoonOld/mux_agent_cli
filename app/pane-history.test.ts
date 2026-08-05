import assert from "node:assert/strict";
import test from "node:test";

import {
  createPaneHistoryCache,
  mergePaneSnapshot,
  snapshotFromPaneHistory,
  type PaneSnapshot,
} from "./pane-history.ts";

function liveSnapshot(overrides: Partial<PaneSnapshot> = {}): PaneSnapshot {
  return {
    target: "codex-test",
    content: "screen-3\nscreen-4\nscreen-5\nscreen-6\n",
    history: false,
    scrollOffset: 0,
    historySize: 4,
    paneHeight: 4,
    paneWidth: 80,
    atBottom: true,
    capturedAt: "2026-08-06T01:00:01Z",
    ...overrides,
  };
}

test("merges a partial-screen update without duplicating retained rows", () => {
  const cache = createPaneHistoryCache({
    target: "codex-test",
    content: "history-1\nhistory-2\nscreen-1\nscreen-2\nscreen-3\nscreen-4\n",
    historySize: 2,
    paneHeight: 4,
    paneWidth: 80,
    capturedAt: "2026-08-06T01:00:00Z",
  });

  const merged = mergePaneSnapshot(cache, liveSnapshot());
  assert.equal(merged.needsReload, false);
  assert.deepEqual(merged.cache.historyLines, [
    "history-1",
    "history-2",
    "screen-1",
    "screen-2",
  ]);
  assert.deepEqual(merged.cache.liveLines, [
    "screen-3",
    "screen-4",
    "screen-5",
    "screen-6",
  ]);
  assert.equal(
    snapshotFromPaneHistory(merged.cache, 2).content,
    "screen-1\nscreen-2\nscreen-3\nscreen-4\n",
  );
});

test("zero new history rows replaces only the live screen", () => {
  const cache = createPaneHistoryCache({
    target: "codex-test",
    content: "history-1\nhistory-2\nscreen-1\nscreen-2\nscreen-3\nscreen-4\n",
    historySize: 2,
    paneHeight: 4,
    paneWidth: 80,
    capturedAt: "2026-08-06T01:00:00Z",
  });
  const merged = mergePaneSnapshot(
    cache,
    liveSnapshot({
      historySize: 2,
      content: "screen-1 changed\nscreen-2\nscreen-3\nscreen-4\n",
    }),
  );

  assert.deepEqual(merged.cache.historyLines, ["history-1", "history-2"]);
  assert.equal(merged.cache.liveLines[0], "screen-1 changed");
});

test("requests a reload for gaps, shrinkage, or pane resize", () => {
  const cache = createPaneHistoryCache({
    target: "codex-test",
    content: "history-1\nscreen-1\nscreen-2\n",
    historySize: 1,
    paneHeight: 2,
    paneWidth: 80,
    capturedAt: "2026-08-06T01:00:00Z",
  });

  assert.equal(
    mergePaneSnapshot(cache, liveSnapshot({ historySize: 9 })).needsReload,
    true,
  );
  assert.equal(
    mergePaneSnapshot(cache, liveSnapshot({ historySize: 0 })).needsReload,
    true,
  );
  assert.equal(
    mergePaneSnapshot(cache, liveSnapshot({ paneHeight: 3 })).needsReload,
    true,
  );
});

test("ignores a delayed snapshot older than the full-history capture", () => {
  const cache = createPaneHistoryCache({
    target: "codex-test",
    content: "history-1\nscreen-1\nscreen-2\n",
    historySize: 1,
    paneHeight: 2,
    paneWidth: 80,
    capturedAt: "2026-08-06T01:00:02Z",
  });
  const merged = mergePaneSnapshot(
    cache,
    liveSnapshot({ capturedAt: "2026-08-06T01:00:01Z" }),
  );

  assert.equal(merged.cache, cache);
  assert.equal(merged.needsReload, false);
});
