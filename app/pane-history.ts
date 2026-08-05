export type PaneSnapshot = {
  target: string;
  content: string;
  history: boolean;
  scrollOffset: number;
  historySize: number;
  paneHeight: number;
  paneWidth: number;
  atBottom: boolean;
  capturedAt: string;
};

export type PaneHistoryResponse = {
  target: string;
  content: string;
  historySize: number;
  paneHeight: number;
  paneWidth: number;
  capturedAt: string;
};

export type PaneHistoryCache = {
  target: string;
  historyLines: string[];
  liveLines: string[];
  historySize: number;
  paneHeight: number;
  paneWidth: number;
  capturedAt: string;
};

export type PaneHistoryMerge = {
  cache: PaneHistoryCache;
  needsReload: boolean;
};

function contentLines(content: string): string[] {
  const lines = content.split("\n");
  if (lines.at(-1) === "") lines.pop();
  return lines;
}

function fitLiveLines(lines: string[], paneHeight: number): string[] {
  const fitted = lines.slice(0, paneHeight);
  while (fitted.length < paneHeight) fitted.push("");
  return fitted;
}

function capturedAfter(candidate: string, current: string): boolean {
  const candidateTime = Date.parse(candidate);
  const currentTime = Date.parse(current);
  if (Number.isFinite(candidateTime) && Number.isFinite(currentTime)) {
    return candidateTime > currentTime;
  }
  return candidate > current;
}

export function createPaneHistoryCache(
  response: PaneHistoryResponse,
): PaneHistoryCache {
  const lines = contentLines(response.content);
  return {
    target: response.target,
    historyLines: lines.slice(0, response.historySize),
    liveLines: fitLiveLines(
      lines.slice(response.historySize),
      response.paneHeight,
    ),
    historySize: response.historySize,
    paneHeight: response.paneHeight,
    paneWidth: response.paneWidth,
    capturedAt: response.capturedAt,
  };
}

export function mergePaneSnapshot(
  current: PaneHistoryCache,
  snapshot: PaneSnapshot,
): PaneHistoryMerge {
  if (
    snapshot.target !== current.target ||
    !capturedAfter(snapshot.capturedAt, current.capturedAt)
  ) {
    return { cache: current, needsReload: false };
  }
  const addedHistoryRows = snapshot.historySize - current.historySize;
  if (
    snapshot.paneHeight !== current.paneHeight ||
    snapshot.paneWidth !== current.paneWidth ||
    addedHistoryRows < 0 ||
    addedHistoryRows > current.liveLines.length ||
    current.historyLines.length !== current.historySize
  ) {
    return { cache: current, needsReload: true };
  }
  return {
    cache: {
      ...current,
      historyLines: [
        ...current.historyLines,
        ...current.liveLines.slice(0, addedHistoryRows),
      ],
      liveLines: fitLiveLines(
        contentLines(snapshot.content),
        snapshot.paneHeight,
      ),
      historySize: snapshot.historySize,
      capturedAt: snapshot.capturedAt,
    },
    needsReload: false,
  };
}

export function snapshotFromPaneHistory(
  cache: PaneHistoryCache,
  offset: number,
): PaneSnapshot {
  const scrollOffset = Math.min(
    Math.max(0, Math.round(offset)),
    cache.historySize,
  );
  const combined = [...cache.historyLines, ...cache.liveLines];
  const start = cache.historySize - scrollOffset;
  const lines = combined.slice(start, start + cache.paneHeight);
  while (lines.length < cache.paneHeight) lines.push("");
  return {
    target: cache.target,
    content: `${lines.join("\n")}\n`,
    history: scrollOffset > 0,
    scrollOffset,
    historySize: cache.historySize,
    paneHeight: cache.paneHeight,
    paneWidth: cache.paneWidth,
    atBottom: scrollOffset === 0,
    capturedAt: cache.capturedAt,
  };
}
