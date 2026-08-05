import {
  FormEvent,
  KeyboardEvent,
  PointerEvent,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import ReactMarkdown from "react-markdown";
import remarkGfm from "remark-gfm";
import {
  createPaneHistoryCache,
  mergePaneSnapshot,
  snapshotFromPaneHistory,
  type PaneHistoryCache,
  type PaneHistoryResponse,
  type PaneSnapshot as Snapshot,
} from "./pane-history";
import styles from "./mux-console.module.css";

type Session = {
  target: string;
  name: string;
  createdAt: number;
  attached: boolean;
  attachedCount?: number;
  windowCount: number;
  managed: boolean;
  paneCount: number;
  paneId: string | null;
  directory: string | null;
  currentCommand: string | null;
  startCommand: string | null;
  dead: boolean;
};

type DirectoryEntry = {
  name: string;
  path: string;
};

type DirectoryListing = {
  path: string;
  parent: string | null;
  roots: string[];
  directories: DirectoryEntry[];
};

type MarkdownReference = {
  label: string;
  path: string;
  line: number | null;
};

type MarkdownDocument = {
  content: string;
  path: string;
};

type MarkdownResponse = {
  content: string;
  path?: string;
  resolvedPath?: string;
};

type TerminalContentPart = {
  key: string;
  text: string;
  reference: MarkdownReference | null;
};

type LaunchMode = "new" | "resume";
type CodexModel = "gpt-5.6-sol" | "gpt-5.6-terra" | "gpt-5.6-luna";
type ReasoningEffort = "low" | "medium" | "high" | "xhigh" | "max" | "ultra";
type BackendState = "checking" | "online" | "offline";
type ViewportPosition = {
  target: string | null;
  offset: number;
};
type TerminalMetrics = {
  height: number;
  lineHeight: number;
};

const DEFAULT_TERMINAL_LINE_HEIGHT = 18;
const TERMINAL_SCROLL_DEBOUNCE_MS = 90;
const MIN_TERMINAL_HEIGHT = 280;
const MAX_CACHED_PANES = 8;

const CODEX_MODELS: ReadonlyArray<{
  value: CodexModel;
  label: string;
  efforts: ReadonlyArray<ReasoningEffort>;
}> = [
  {
    value: "gpt-5.6-sol",
    label: "GPT-5.6 Sol",
    efforts: ["low", "medium", "high", "xhigh", "max", "ultra"],
  },
  {
    value: "gpt-5.6-terra",
    label: "GPT-5.6 Terra",
    efforts: ["low", "medium", "high", "xhigh", "max", "ultra"],
  },
  {
    value: "gpt-5.6-luna",
    label: "GPT-5.6 Luna",
    efforts: ["low", "medium", "high", "xhigh", "max"],
  },
];

const REASONING_LABELS: Record<ReasoningEffort, string> = {
  low: "Low",
  medium: "Medium",
  high: "High",
  xhigh: "XHigh",
  max: "Max",
  ultra: "Ultra",
};

const API_BASE = (
  import.meta.env.VITE_MUX_API_URL ??
  import.meta.env.NEXT_PUBLIC_MUX_API_URL ??
  ""
).replace(/\/$/, "");

const KEY_ACTIONS = [
  { key: "ENTER", label: "Enter", compact: false },
  { key: "ESC", label: "Esc", compact: false },
  { key: "TAB", label: "Tab", compact: false },
  { key: "ARROW_UP", label: "↑", compact: true },
  { key: "ARROW_DOWN", label: "↓", compact: true },
  { key: "ARROW_LEFT", label: "←", compact: true },
  { key: "ARROW_RIGHT", label: "→", compact: true },
  { key: "CTRL_C", label: "Ctrl C", compact: false },
] as const;

const MARKDOWN_PATH_PATTERN =
  /`[^`\n]+?\.(?:md|markdown)(?::\d+|#L\d+)?`|"[^"\n]+?\.(?:md|markdown)(?::\d+|#L\d+)?"|'[^'\n]+?\.(?:md|markdown)(?::\d+|#L\d+)?'|(?<![\w:/])(?:~\/|\/|\.\.?\/)?(?:[^\s"'`<>(){}[\]/]+\/)*[^\s"'`<>(){}[\]/]+\.(?:md|markdown)(?::\d+|#L\d+)?/gi;

function stripAnsi(value: string): string {
  /* eslint-disable no-control-regex -- ANSI terminal sequences require control bytes. */
  return value
    .replace(/\u001b\][^\u0007]*(?:\u0007|\u001b\\)/g, "")
    .replace(/\u001b[P^_][\s\S]*?\u001b\\/g, "")
    .replace(/\u001b\[[0-?]*[ -/]*[@-~]/g, "")
    .replace(/\u009b[0-?]*[ -/]*[@-~]/g, "")
    .replace(/\u001b[@-_]/g, "")
    .replace(/\r/g, "");
  /* eslint-enable no-control-regex */
}

function basename(value: string | null): string {
  if (!value) return "unknown";
  const normalized = value.replace(/\/+$/, "");
  return normalized.split("/").at(-1) || "/";
}

function compactPath(value: string | null): string {
  if (!value) return "路径不可用";
  const homePrefix = "/Users/";
  if (value.startsWith(homePrefix)) {
    const parts = value.slice(homePrefix.length).split("/");
    if (parts.length > 1) return `~/${parts.slice(1).join("/")}`;
  }
  return value;
}

function formatStartedAt(epochSeconds: number): string {
  if (!epochSeconds) return "刚刚";
  return new Intl.DateTimeFormat("zh-CN", {
    hour: "2-digit",
    minute: "2-digit",
  }).format(new Date(epochSeconds * 1000));
}

function clamp(value: number, minimum: number, maximum: number): number {
  return Math.min(Math.max(value, minimum), maximum);
}

function maximumTerminalHeight(): number {
  if (typeof window === "undefined") return 760;
  return Math.max(360, Math.min(900, Math.round(window.innerHeight * 0.82)));
}

function parseMarkdownReference(label: string): MarkdownReference {
  const wrapper = label[0];
  let candidate =
    (wrapper === "`" || wrapper === '"' || wrapper === "'") &&
    label.at(-1) === wrapper
      ? label.slice(1, -1)
      : label;
  const lineMatch = candidate.match(/(?::(\d+)|#L(\d+))$/i);
  const line = lineMatch
    ? Number.parseInt(lineMatch[1] ?? lineMatch[2], 10)
    : null;

  if (lineMatch) {
    candidate = candidate.slice(0, -lineMatch[0].length);
  }

  return {
    label,
    path: candidate,
    line,
  };
}

function parseTerminalContent(value: string): TerminalContentPart[] {
  const output: TerminalContentPart[] = [];
  let cursor = 0;

  for (const match of value.matchAll(MARKDOWN_PATH_PATTERN)) {
    const index = match.index;
    const label = match[0];
    const precedingToken =
      value.slice(0, index).match(/[^\s]*$/)?.[0] ?? "";
    if (precedingToken.includes("://")) continue;

    const reference = parseMarkdownReference(label);
    if (reference.path.includes("://")) continue;

    if (index > cursor) {
      output.push({
        key: `text-${cursor}`,
        text: value.slice(cursor, index),
        reference: null,
      });
    }

    output.push({
      key: `markdown-${index}-${label}`,
      text: label,
      reference,
    });
    cursor = index + label.length;
  }

  if (cursor < value.length) {
    output.push({
      key: `text-${cursor}`,
      text: value.slice(cursor),
      reference: null,
    });
  }
  return output;
}

async function requestJson<T>(path: string, init?: RequestInit): Promise<T> {
  let response: Response;
  try {
    response = await fetch(`${API_BASE}${path}`, {
      ...init,
      headers: {
        Accept: "application/json",
        ...(init?.body ? { "Content-Type": "application/json" } : {}),
        ...init?.headers,
      },
      cache: "no-store",
    });
  } catch (caught) {
    if (caught instanceof DOMException && caught.name === "AbortError") {
      throw caught;
    }
    throw new Error("无法连接本机控制服务");
  }

  const payload = await response.json().catch(() => null);
  if (!response.ok) {
    const message =
      payload?.error?.message ??
      payload?.message ??
      `请求失败（${response.status}）`;
    throw new Error(message);
  }
  return payload as T;
}

export default function MuxConsole() {
  const [backendState, setBackendState] =
    useState<BackendState>("checking");
  const [sessions, setSessions] = useState<Session[]>([]);
  const [selectedTarget, setSelectedTarget] = useState<string | null>(null);
  const [snapshot, setSnapshot] = useState<Snapshot | null>(null);
  const [paneHistories, setPaneHistories] = useState<
    Map<string, PaneHistoryCache>
  >(new Map());
  const [viewportPosition, setViewportPosition] =
    useState<ViewportPosition>({ target: null, offset: 0 });
  const [terminalMetrics, setTerminalMetrics] =
    useState<TerminalMetrics>({
      height: 0,
      lineHeight: DEFAULT_TERMINAL_LINE_HEIGHT,
    });
  const [terminalHeight, setTerminalHeight] = useState<number | null>(null);
  const [resizingTerminal, setResizingTerminal] = useState(false);
  const [directory, setDirectory] = useState("");
  const [directoryListing, setDirectoryListing] =
    useState<DirectoryListing | null>(null);
  const [directoryInput, setDirectoryInput] = useState("");
  const [directoryPickerOpen, setDirectoryPickerOpen] = useState(false);
  const [launchMode, setLaunchMode] = useState<LaunchMode>("new");
  const [launchModel, setLaunchModel] =
    useState<CodexModel>("gpt-5.6-sol");
  const [reasoningEffort, setReasoningEffort] =
    useState<ReasoningEffort>("ultra");
  const [yolo, setYolo] = useState(false);
  const [fast, setFast] = useState(false);
  const [prompt, setPrompt] = useState("");
  const [launching, setLaunching] = useState(false);
  const [sending, setSending] = useState(false);
  const [loadingDirectory, setLoadingDirectory] = useState(false);
  const [notice, setNotice] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [markdownOpen, setMarkdownOpen] = useState(false);
  const [markdownTarget, setMarkdownTarget] = useState<string | null>(null);
  const [markdownReference, setMarkdownReference] =
    useState<MarkdownReference | null>(null);
  const [markdownDocument, setMarkdownDocument] =
    useState<MarkdownDocument | null>(null);
  const [markdownLoading, setMarkdownLoading] = useState(false);
  const [markdownError, setMarkdownError] = useState<string | null>(null);
  const terminalFrameRef = useRef<HTMLDivElement>(null);
  const terminalRef = useRef<HTMLDivElement>(null);
  const viewportPositionRef = useRef<ViewportPosition>({
    target: null,
    offset: 0,
  });
  const scrollDebounceRef = useRef<number | null>(null);
  const wheelDeltaRef = useRef(0);
  const touchScrollRef = useRef<{
    startY: number;
    startOffset: number;
  } | null>(null);
  const resizeRequestRef = useRef(0);
  const resizeDragRef = useRef<{
    pointerId: number;
    startY: number;
    startHeight: number;
  } | null>(null);
  const markdownRequestRef = useRef(0);
  const paneHistoriesRef = useRef<Map<string, PaneHistoryCache>>(new Map());

  const selectedSession =
    sessions.find((session) => session.target === selectedTarget) ?? null;
  const liveSnapshot =
    snapshot?.target === selectedTarget ? snapshot : null;
  const scrollOffset =
    viewportPosition.target === selectedTarget
      ? viewportPosition.offset
      : 0;
  const cachedPaneHistory = selectedTarget
    ? paneHistories.get(selectedTarget) ?? null
    : null;
  const visibleSnapshot = useMemo(() => {
    if (cachedPaneHistory && (!liveSnapshot || scrollOffset > 0)) {
      return snapshotFromPaneHistory(cachedPaneHistory, scrollOffset);
    }
    return liveSnapshot;
  }, [cachedPaneHistory, liveSnapshot, scrollOffset]);
  const terminalContent = useMemo(
    () => stripAnsi(visibleSnapshot?.content ?? ""),
    [visibleSnapshot?.content],
  );
  const markdownVisible =
    markdownOpen && markdownTarget === selectedTarget && !!selectedTarget;

  const closeMarkdownPreview = useCallback(() => {
    markdownRequestRef.current += 1;
    setMarkdownOpen(false);
    setMarkdownLoading(false);
  }, []);

  const openMarkdownPreview = useCallback(
    async (reference: MarkdownReference) => {
      if (!selectedTarget) return;

      const target = selectedTarget;
      const requestId = markdownRequestRef.current + 1;
      markdownRequestRef.current = requestId;
      setMarkdownTarget(target);
      setMarkdownReference(reference);
      setMarkdownDocument(null);
      setMarkdownError(null);
      setMarkdownLoading(true);
      setMarkdownOpen(true);

      try {
        const result = await requestJson<MarkdownResponse>(
          `/api/tmux/sessions/${encodeURIComponent(
            target,
          )}/markdown?path=${encodeURIComponent(reference.path)}`,
        );
        if (markdownRequestRef.current !== requestId) return;

        setMarkdownDocument({
          content: result.content,
          path: result.path ?? result.resolvedPath ?? reference.path,
        });
      } catch (caught) {
        if (markdownRequestRef.current !== requestId) return;
        setMarkdownError(
          caught instanceof Error ? caught.message : "Markdown 读取失败",
        );
      } finally {
        if (markdownRequestRef.current === requestId) {
          setMarkdownLoading(false);
        }
      }
    },
    [selectedTarget],
  );

  const terminalContentParts = useMemo(
    () => parseTerminalContent(terminalContent),
    [terminalContent],
  );

  const requestViewport = useCallback(
    (target: string, offset: number) => {
      const next = {
        target,
        offset: Math.max(0, Math.round(offset)),
      };
      viewportPositionRef.current = next;
      setViewportPosition(next);
    },
    [],
  );

  const scrollViewportTo = useCallback(
    (offset: number) => {
      if (!selectedTarget) return;
      const historySize = visibleSnapshot?.historySize ?? 0;
      const nextOffset = clamp(Math.round(offset), 0, historySize);
      if (scrollDebounceRef.current !== null) {
        window.clearTimeout(scrollDebounceRef.current);
        scrollDebounceRef.current = null;
      }
      requestViewport(selectedTarget, nextOffset);
    },
    [requestViewport, selectedTarget, visibleSnapshot?.historySize],
  );

  const queueViewportOffset = useCallback(
    (target: string, offset: number, historySize: number) => {
      const nextOffset = clamp(Math.round(offset), 0, historySize);
      viewportPositionRef.current = {
        target,
        offset: nextOffset,
      };
      if (scrollDebounceRef.current !== null) {
        window.clearTimeout(scrollDebounceRef.current);
      }
      scrollDebounceRef.current = window.setTimeout(() => {
        scrollDebounceRef.current = null;
        requestViewport(target, nextOffset);
      }, TERMINAL_SCROLL_DEBOUNCE_MS);
    },
    [requestViewport],
  );

  const returnToLive = useCallback(() => {
    if (!selectedTarget) return;
    scrollViewportTo(0);
  }, [scrollViewportTo, selectedTarget]);

  const loadSessions = useCallback(async (quiet = false, signal?: AbortSignal) => {
    try {
      const result = await requestJson<{ sessions: Session[] }>(
        "/api/tmux/sessions",
        { signal },
      );
      setSessions(result.sessions);
      const availableTargets = new Set(
        result.sessions.map((session) => session.target),
      );
      const retainedHistories = new Map(paneHistoriesRef.current);
      let historiesChanged = false;
      for (const target of retainedHistories.keys()) {
        if (!availableTargets.has(target)) {
          retainedHistories.delete(target);
          historiesChanged = true;
        }
      }
      if (historiesChanged) {
        paneHistoriesRef.current = retainedHistories;
        setPaneHistories(retainedHistories);
      }
      setBackendState("online");
      setError((current) =>
        current === "无法连接本机控制服务" ? null : current,
      );
      setSelectedTarget((current) => {
        if (
          current &&
          result.sessions.some((session) => session.target === current)
        ) {
          return current;
        }
        return result.sessions[0]?.target ?? null;
      });
    } catch (caught) {
      if (caught instanceof DOMException && caught.name === "AbortError") {
        return;
      }
      setBackendState("offline");
      if (!quiet) {
        setError(
          caught instanceof Error ? caught.message : "无法读取 tmux sessions",
        );
      }
    }
  }, []);

  const loadDirectory = useCallback(async (path?: string) => {
    setLoadingDirectory(true);
    setError(null);
    try {
      const query = path ? `?path=${encodeURIComponent(path)}` : "";
      const listing = await requestJson<DirectoryListing>(
        `/api/directories${query}`,
      );
      setDirectoryListing(listing);
      setDirectoryInput(listing.path);
      setDirectory((current) => current || listing.path);
      setBackendState("online");
    } catch (caught) {
      setError(
        caught instanceof Error ? caught.message : "无法读取这个目录",
      );
    } finally {
      setLoadingDirectory(false);
    }
  }, []);

  useEffect(() => {
    let disposed = false;
    let timer: number | null = null;
    let controller: AbortController | null = null;
    const pollSessions = async () => {
      controller = new AbortController();
      await loadSessions(true, controller.signal);
      if (!disposed) {
        timer = window.setTimeout(pollSessions, 2_000);
      }
    };
    const initial = window.setTimeout(() => {
      void loadSessions();
      void loadDirectory();
    }, 0);
    timer = window.setTimeout(pollSessions, 2_000);
    return () => {
      disposed = true;
      controller?.abort();
      window.clearTimeout(initial);
      if (timer !== null) window.clearTimeout(timer);
    };
  }, [loadDirectory, loadSessions]);

  useEffect(() => {
    if (!selectedTarget) return;

    let disposed = false;
    let timer: number | null = null;
    const controller = new AbortController();
    const target = selectedTarget;

    if (viewportPositionRef.current.target !== target) {
      const initialPosition = { target, offset: 0 };
      viewportPositionRef.current = initialPosition;
      setViewportPosition(initialPosition);
    }

    const storeHistory = (history: PaneHistoryCache) => {
      const next = new Map(paneHistoriesRef.current);
      next.delete(target);
      next.set(target, history);
      while (next.size > MAX_CACHED_PANES) {
        const oldestTarget = next.keys().next().value;
        if (oldestTarget === undefined) break;
        next.delete(oldestTarget);
      }
      paneHistoriesRef.current = next;
      setPaneHistories(next);
    };

    const loadHistory = async () => {
      const response = await requestJson<PaneHistoryResponse>(
        `/api/tmux/sessions/${encodeURIComponent(target)}/history`,
        { signal: controller.signal },
      );
      if (disposed) return null;
      const history = createPaneHistoryCache(response);
      storeHistory(history);
      setSnapshot(snapshotFromPaneHistory(history, 0));
      setBackendState("online");
      return history;
    };

    const poll = async () => {
      try {
        const nextSnapshot = await requestJson<Snapshot>(
          `/api/tmux/sessions/${encodeURIComponent(
            target,
          )}/snapshot`,
          { signal: controller.signal },
        );
        if (!disposed) {
          const currentHistory = paneHistoriesRef.current.get(target);
          if (currentHistory) {
            const merged = mergePaneSnapshot(
              currentHistory,
              nextSnapshot,
            );
            if (merged.needsReload) {
              await loadHistory();
            } else if (merged.cache !== currentHistory) {
              storeHistory(merged.cache);
              setSnapshot(nextSnapshot);
            } else {
              setSnapshot(nextSnapshot);
            }
          } else {
            setSnapshot(nextSnapshot);
          }
          setBackendState("online");
        }
      } catch (caught) {
        if (caught instanceof DOMException && caught.name === "AbortError") {
          return;
        }
        if (!disposed) {
          const message =
            caught instanceof Error ? caught.message : "终端画面读取失败";
          if (message.includes("not found")) {
            void loadSessions(true);
          } else {
            setError(message);
          }
        }
      } finally {
        if (!disposed) {
          const visible = document.visibilityState === "visible";
          timer = window.setTimeout(
            poll,
            visible ? 500 : 1_500,
          );
        }
      }
    };

    const start = async () => {
      const cached = paneHistoriesRef.current.get(target);
      if (cached) {
        setSnapshot(snapshotFromPaneHistory(cached, 0));
      } else {
        try {
          await loadHistory();
        } catch (caught) {
          if (caught instanceof DOMException && caught.name === "AbortError") {
            return;
          }
          if (!disposed) {
            setError(
              caught instanceof Error
                ? caught.message
                : "无法读取 pane 历史",
            );
          }
        }
      }
      if (!disposed) void poll();
    };

    void start();
    return () => {
      disposed = true;
      controller.abort();
      if (timer !== null) window.clearTimeout(timer);
    };
  }, [loadSessions, selectedTarget]);

  useEffect(() => {
    const terminal = terminalRef.current;
    if (!terminal) return;

    const updateMetrics = () => {
      const screen = terminal.querySelector("pre");
      const computed = screen ? window.getComputedStyle(screen) : null;
      const measuredLineHeight = computed
        ? Number.parseFloat(computed.lineHeight)
        : DEFAULT_TERMINAL_LINE_HEIGHT;
      const next = {
        height: terminal.clientHeight,
        lineHeight:
          Number.isFinite(measuredLineHeight) && measuredLineHeight > 0
            ? measuredLineHeight
            : DEFAULT_TERMINAL_LINE_HEIGHT,
      };

      setTerminalMetrics((current) =>
        Math.abs(current.height - next.height) < 0.5 &&
        Math.abs(current.lineHeight - next.lineHeight) < 0.05
          ? current
          : next,
      );
    };

    updateMetrics();
    const observer = new ResizeObserver(updateMetrics);
    observer.observe(terminal);
    window.addEventListener("resize", updateMetrics);
    return () => {
      observer.disconnect();
      window.removeEventListener("resize", updateMetrics);
    };
  }, [selectedTarget, visibleSnapshot?.target]);

  useEffect(() => {
    const terminal = terminalRef.current;
    const historySize = visibleSnapshot?.historySize;
    if (!terminal || !selectedTarget || historySize === undefined) return;

    const handleWheel = (event: globalThis.WheelEvent) => {
      if (
        event.shiftKey ||
        Math.abs(event.deltaX) > Math.abs(event.deltaY)
      ) {
        return;
      }
      event.preventDefault();

      const pixels =
        event.deltaMode === 1
          ? event.deltaY * terminalMetrics.lineHeight
          : event.deltaMode === 2
            ? event.deltaY * Math.max(terminalMetrics.height, 1)
            : event.deltaY;
      wheelDeltaRef.current += pixels;
      const rowDelta = Math.trunc(
        wheelDeltaRef.current /
          Math.max(terminalMetrics.lineHeight, 1),
      );
      if (rowDelta === 0) return;
      wheelDeltaRef.current -=
        rowDelta * Math.max(terminalMetrics.lineHeight, 1);

      const currentOffset =
        viewportPositionRef.current.target === selectedTarget
          ? viewportPositionRef.current.offset
          : scrollOffset;
      queueViewportOffset(
        selectedTarget,
        currentOffset - rowDelta,
        historySize,
      );
    };

    const handleTouchStart = (event: globalThis.TouchEvent) => {
      if (event.touches.length !== 1) return;
      touchScrollRef.current = {
        startY: event.touches[0].clientY,
        startOffset:
          viewportPositionRef.current.target === selectedTarget
            ? viewportPositionRef.current.offset
            : scrollOffset,
      };
    };

    const handleTouchMove = (event: globalThis.TouchEvent) => {
      const gesture = touchScrollRef.current;
      if (!gesture || event.touches.length !== 1) return;
      event.preventDefault();
      const draggedRows = Math.round(
        (event.touches[0].clientY - gesture.startY) /
          Math.max(terminalMetrics.lineHeight, 1),
      );
      queueViewportOffset(
        selectedTarget,
        gesture.startOffset + draggedRows,
        historySize,
      );
    };

    const handleTouchEnd = () => {
      touchScrollRef.current = null;
    };

    terminal.addEventListener("wheel", handleWheel, { passive: false });
    terminal.addEventListener("touchstart", handleTouchStart, {
      passive: true,
    });
    terminal.addEventListener("touchmove", handleTouchMove, {
      passive: false,
    });
    terminal.addEventListener("touchend", handleTouchEnd);
    terminal.addEventListener("touchcancel", handleTouchEnd);

    return () => {
      terminal.removeEventListener("wheel", handleWheel);
      terminal.removeEventListener("touchstart", handleTouchStart);
      terminal.removeEventListener("touchmove", handleTouchMove);
      terminal.removeEventListener("touchend", handleTouchEnd);
      terminal.removeEventListener("touchcancel", handleTouchEnd);
    };
  }, [
    queueViewportOffset,
    scrollOffset,
    selectedTarget,
    terminalMetrics.height,
    terminalMetrics.lineHeight,
    visibleSnapshot?.historySize,
  ]);

  useEffect(
    () => () => {
      if (scrollDebounceRef.current !== null) {
        window.clearTimeout(scrollDebounceRef.current);
      }
    },
    [],
  );

  useEffect(() => {
    if (!notice) return;
    const timer = window.setTimeout(() => setNotice(null), 2_500);
    return () => window.clearTimeout(timer);
  }, [notice]);

  useEffect(() => {
    if (!directoryPickerOpen) return;
    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";

    const closeOnEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key === "Escape") setDirectoryPickerOpen(false);
    };
    window.addEventListener("keydown", closeOnEscape);
    return () => {
      document.body.style.overflow = previousOverflow;
      window.removeEventListener("keydown", closeOnEscape);
    };
  }, [directoryPickerOpen]);

  useEffect(() => {
    if (!markdownVisible) return;
    const previousOverflow = document.body.style.overflow;
    document.body.style.overflow = "hidden";

    const closeOnEscape = (event: globalThis.KeyboardEvent) => {
      if (event.key === "Escape") closeMarkdownPreview();
    };
    window.addEventListener("keydown", closeOnEscape);
    return () => {
      document.body.style.overflow = previousOverflow;
      window.removeEventListener("keydown", closeOnEscape);
    };
  }, [closeMarkdownPreview, markdownVisible]);

  async function launchCodex() {
    if (!directory) {
      setDirectoryPickerOpen(true);
      return;
    }
    setLaunching(true);
    setError(null);
    try {
      const created = await requestJson<{
        target: string;
        directory: string;
      }>("/api/tmux/sessions", {
        method: "POST",
        body: JSON.stringify(
          launchMode === "new"
            ? {
                directory,
                mode: launchMode,
                model: launchModel,
                reasoningEffort,
                yolo,
                fast,
              }
            : { directory, mode: launchMode },
        ),
      });
      await loadSessions(true);
      closeMarkdownPreview();
      viewportPositionRef.current = {
        target: created.target,
        offset: 0,
      };
      setViewportPosition({
        target: created.target,
        offset: 0,
      });
      setSelectedTarget(created.target);
      setNotice(
        launchMode === "resume"
          ? "已打开 Codex 恢复选择器"
          : "Codex 已启动",
      );
    } catch (caught) {
      setError(caught instanceof Error ? caught.message : "启动 Codex 失败");
    } finally {
      setLaunching(false);
    }
  }

  async function sendPrompt(event?: FormEvent) {
    event?.preventDefault();
    if (!selectedTarget || !prompt.trim() || sending) return;

    const text = prompt;
    returnToLive();
    setSending(true);
    setError(null);
    try {
      await requestJson(
        `/api/tmux/sessions/${encodeURIComponent(selectedTarget)}/prompt`,
        {
          method: "POST",
          body: JSON.stringify({ text, submit: true }),
        },
      );
      setPrompt("");
      setNotice("Prompt 已发送");
    } catch (caught) {
      setError(caught instanceof Error ? caught.message : "Prompt 发送失败");
    } finally {
      setSending(false);
    }
  }

  async function sendKey(key: string) {
    if (!selectedTarget) return;
    if (key === "ENTER") returnToLive();
    setError(null);
    try {
      await requestJson(
        `/api/tmux/sessions/${encodeURIComponent(selectedTarget)}/keys`,
        {
          method: "POST",
          body: JSON.stringify({ key }),
        },
      );
    } catch (caught) {
      setError(caught instanceof Error ? caught.message : "按键发送失败");
    }
  }

  async function closeSession() {
    if (!selectedSession) return;
    if (
      !window.confirm(
        `确定终止 ${selectedSession.name}？其中运行的 Codex 也会退出。`,
      )
    ) {
      return;
    }

    setError(null);
    try {
      await requestJson(
        `/api/tmux/sessions/${encodeURIComponent(selectedSession.target)}`,
        { method: "DELETE" },
      );
      setNotice("tmux session 已终止");
      setSelectedTarget(null);
      setSnapshot(null);
      const nextHistories = new Map(paneHistoriesRef.current);
      nextHistories.delete(selectedSession.target);
      paneHistoriesRef.current = nextHistories;
      setPaneHistories(nextHistories);
      viewportPositionRef.current = { target: null, offset: 0 };
      setViewportPosition({ target: null, offset: 0 });
      await loadSessions(true);
    } catch (caught) {
      setError(
        caught instanceof Error ? caught.message : "无法终止 tmux session",
      );
    }
  }

  function handlePromptKeyDown(event: KeyboardEvent<HTMLTextAreaElement>) {
    if ((event.metaKey || event.ctrlKey) && event.key === "Enter") {
      event.preventDefault();
      void sendPrompt();
    }
  }

  function scrollTerminal(
    direction: "up" | "down" | "top" | "bottom",
  ) {
    if (!visibleSnapshot) return;
    const pageRows = Math.max(1, visibleSnapshot.paneHeight - 1);
    const currentOffset =
      viewportPositionRef.current.target === selectedTarget
        ? viewportPositionRef.current.offset
        : scrollOffset;
    const nextOffset =
      direction === "top"
        ? visibleSnapshot.historySize
        : direction === "bottom"
          ? 0
          : direction === "up"
            ? currentOffset + pageRows
            : currentOffset - pageRows;
    scrollViewportTo(nextOffset);
  }

  function handleTerminalKeyDown(event: KeyboardEvent<HTMLDivElement>) {
    if (event.target !== event.currentTarget) return;

    if (!event.ctrlKey && !event.metaKey && !event.altKey) {
      const historyNavigation = {
        PageUp: "up",
        PageDown: "down",
        Home: "top",
        End: "bottom",
      } as const;
      const direction =
        historyNavigation[event.key as keyof typeof historyNavigation];
      if (direction) {
        event.preventDefault();
        scrollTerminal(direction);
        return;
      }
    }

    const mapping: Record<string, string> = {
      Enter: "ENTER",
      Escape: "ESC",
      Tab: "TAB",
      ArrowUp: "ARROW_UP",
      ArrowDown: "ARROW_DOWN",
      ArrowLeft: "ARROW_LEFT",
      ArrowRight: "ARROW_RIGHT",
    };
    const key =
      event.ctrlKey && event.key.toLowerCase() === "c"
        ? "CTRL_C"
        : mapping[event.key];
    if (!key) return;
    event.preventDefault();
    void sendKey(key);
  }

  function measureTerminalGrid(): {
    columns: number;
    rows: number;
  } | null {
    const terminal = terminalRef.current;
    const screen = terminal?.querySelector("pre");
    if (!terminal || !screen) return null;

    const computed = window.getComputedStyle(screen);
    const probe = document.createElement("span");
    probe.textContent = "0000000000";
    probe.style.position = "fixed";
    probe.style.visibility = "hidden";
    probe.style.pointerEvents = "none";
    probe.style.whiteSpace = "pre";
    probe.style.fontFamily = computed.fontFamily;
    probe.style.fontSize = computed.fontSize;
    probe.style.fontStyle = computed.fontStyle;
    probe.style.fontWeight = computed.fontWeight;
    probe.style.letterSpacing = computed.letterSpacing;
    document.body.append(probe);
    const characterWidth = probe.getBoundingClientRect().width / 10;
    probe.remove();

    const lineHeight = Number.parseFloat(computed.lineHeight);
    const horizontalPadding =
      Number.parseFloat(computed.paddingLeft) +
      Number.parseFloat(computed.paddingRight);
    const verticalPadding =
      Number.parseFloat(computed.paddingTop) +
      Number.parseFloat(computed.paddingBottom);

    if (
      !Number.isFinite(characterWidth) ||
      characterWidth <= 0 ||
      !Number.isFinite(lineHeight) ||
      lineHeight <= 0
    ) {
      return null;
    }

    return {
      columns: clamp(
        Math.floor(
          Math.max(0, terminal.clientWidth - horizontalPadding) /
            characterWidth,
        ),
        40,
        300,
      ),
      rows: clamp(
        Math.floor(
          Math.max(0, terminal.clientHeight - verticalPadding) /
            lineHeight,
        ),
        10,
        120,
      ),
    };
  }

  async function syncTerminalSize() {
    if (!selectedTarget) return;
    const dimensions = measureTerminalGrid();
    if (!dimensions) return;

    const target = selectedTarget;
    const requestId = resizeRequestRef.current + 1;
    resizeRequestRef.current = requestId;
    returnToLive();
    setError(null);

    try {
      await requestJson(
        `/api/tmux/sessions/${encodeURIComponent(target)}/resize`,
        {
          method: "POST",
          body: JSON.stringify(dimensions),
        },
      );
      if (resizeRequestRef.current === requestId) {
        setNotice(
          `终端已调整为 ${dimensions.columns} × ${dimensions.rows}`,
        );
      }
    } catch (caught) {
      if (resizeRequestRef.current === requestId) {
        setError(
          caught instanceof Error ? caught.message : "终端尺寸调整失败",
        );
      }
    }
  }

  function beginTerminalResize(event: PointerEvent<HTMLButtonElement>) {
    const frame = terminalFrameRef.current;
    if (!frame) return;
    event.preventDefault();
    event.currentTarget.setPointerCapture(event.pointerId);
    resizeDragRef.current = {
      pointerId: event.pointerId,
      startY: event.clientY,
      startHeight: frame.getBoundingClientRect().height,
    };
    setResizingTerminal(true);
  }

  function moveTerminalResize(event: PointerEvent<HTMLButtonElement>) {
    const drag = resizeDragRef.current;
    if (!drag || drag.pointerId !== event.pointerId) return;
    const nextHeight = clamp(
      drag.startHeight + event.clientY - drag.startY,
      MIN_TERMINAL_HEIGHT,
      maximumTerminalHeight(),
    );
    setTerminalHeight(Math.round(nextHeight));
  }

  function finishTerminalResize(event: PointerEvent<HTMLButtonElement>) {
    const drag = resizeDragRef.current;
    if (!drag || drag.pointerId !== event.pointerId) return;
    resizeDragRef.current = null;
    setResizingTerminal(false);
    if (event.currentTarget.hasPointerCapture(event.pointerId)) {
      event.currentTarget.releasePointerCapture(event.pointerId);
    }
    window.requestAnimationFrame(() => void syncTerminalSize());
  }

  function resizeTerminalFromKeyboard(
    event: KeyboardEvent<HTMLButtonElement>,
  ) {
    if (event.key !== "ArrowUp" && event.key !== "ArrowDown") return;
    event.preventDefault();
    const frame = terminalFrameRef.current;
    if (!frame) return;
    const delta = event.key === "ArrowUp" ? -32 : 32;
    setTerminalHeight(
      clamp(
        Math.round(frame.getBoundingClientRect().height + delta),
        MIN_TERMINAL_HEIGHT,
        maximumTerminalHeight(),
      ),
    );
    window.requestAnimationFrame(() => void syncTerminalSize());
  }

  async function navigateDirectory(path: string) {
    await loadDirectory(path);
  }

  function chooseCurrentDirectory() {
    if (!directoryListing) return;
    setDirectory(directoryListing.path);
    setDirectoryPickerOpen(false);
  }

  return (
    <main className={styles.shell}>
      <div className={styles.ambientGlow} aria-hidden="true" />

      <header className={styles.topbar}>
        <div className={styles.brand}>
          <div className={styles.brandMark} aria-hidden="true">
            <span>›</span>
            <span>_</span>
          </div>
          <div>
            <strong>Mux Agent</strong>
            <span>Codex over tmux</span>
          </div>
        </div>

        <div className={styles.connectionPill}>
          <span
            className={`${styles.connectionDot} ${styles[backendState]}`}
            aria-hidden="true"
          />
          {backendState === "online"
            ? "本机服务在线"
            : backendState === "checking"
              ? "正在连接"
              : "本机服务离线"}
        </div>
      </header>

      <div className={styles.workspace}>
        <aside className={styles.sidebar}>
          <section className={styles.launchPanel}>
            <div className={styles.sectionHeading}>
              <div>
                <span className={styles.eyebrow}>LAUNCH</span>
                <h2>启动 Codex</h2>
              </div>
              <span className={styles.stepBadge}>01</span>
            </div>

            <button
              className={styles.directoryButton}
              type="button"
              onClick={() => setDirectoryPickerOpen(true)}
            >
              <span className={styles.folderGlyph} aria-hidden="true">
                ▱
              </span>
              <span>
                <small>工作目录</small>
                <strong title={directory || "选择目录"}>
                  {directory ? basename(directory) : "选择目录"}
                </strong>
                <em>{directory ? compactPath(directory) : "尚未选择"}</em>
              </span>
              <span className={styles.chevron} aria-hidden="true">
                ›
              </span>
            </button>

            <div className={styles.modeSwitch} aria-label="Codex 启动方式">
              <button
                type="button"
                className={launchMode === "new" ? styles.modeActive : ""}
                onClick={() => setLaunchMode("new")}
              >
                新会话
              </button>
              <button
                type="button"
                className={launchMode === "resume" ? styles.modeActive : ""}
                onClick={() => setLaunchMode("resume")}
              >
                Resume
              </button>
            </div>

            {launchMode === "new" && (
              <div className={styles.launchOptions}>
                <div className={styles.launchSelectGrid}>
                  <label className={styles.optionField}>
                    <span>模型</span>
                    <select
                      value={launchModel}
                      onChange={(event) => {
                        const model = event.target.value as CodexModel;
                        const supported =
                          CODEX_MODELS.find((option) => option.value === model)
                            ?.efforts ?? [];
                        setLaunchModel(model);
                        if (!supported.includes(reasoningEffort)) {
                          setReasoningEffort("max");
                        }
                      }}
                    >
                      {CODEX_MODELS.map((model) => (
                        <option key={model.value} value={model.value}>
                          {model.label}
                        </option>
                      ))}
                    </select>
                  </label>
                  <label className={styles.optionField}>
                    <span>推理强度</span>
                    <select
                      value={reasoningEffort}
                      onChange={(event) =>
                        setReasoningEffort(
                          event.target.value as ReasoningEffort,
                        )
                      }
                    >
                      {CODEX_MODELS.find(
                        (model) => model.value === launchModel,
                      )?.efforts.map((effort) => (
                        <option key={effort} value={effort}>
                          {REASONING_LABELS[effort]}
                        </option>
                      ))}
                    </select>
                  </label>
                </div>

                <div className={styles.launchFlags}>
                  <label
                    className={`${styles.launchFlag} ${
                      yolo ? styles.launchFlagActive : ""
                    }`}
                  >
                    <input
                      type="checkbox"
                      checked={yolo}
                      onChange={(event) => setYolo(event.target.checked)}
                    />
                    <span className={styles.toggleTrack} aria-hidden="true">
                      <i />
                    </span>
                    <span>
                      <strong>YOLO</strong>
                      <small>无审批与沙箱</small>
                    </span>
                  </label>
                  <label
                    className={`${styles.launchFlag} ${
                      fast ? styles.launchFlagActive : ""
                    }`}
                  >
                    <input
                      type="checkbox"
                      checked={fast}
                      onChange={(event) => setFast(event.target.checked)}
                    />
                    <span className={styles.toggleTrack} aria-hidden="true">
                      <i />
                    </span>
                    <span>
                      <strong>FAST</strong>
                      <small>1.5× 速度</small>
                    </span>
                  </label>
                </div>
              </div>
            )}

            <button
              className={styles.launchButton}
              type="button"
              disabled={launching || backendState === "offline"}
              onClick={() => void launchCodex()}
            >
              <span>{launching ? "正在启动…" : "启动到 tmux"}</span>
              <span aria-hidden="true">↗</span>
            </button>
          </section>

          <section className={styles.sessionPanel}>
            <div className={styles.sessionHeader}>
              <div>
                <span className={styles.eyebrow}>TMUX</span>
                <h2>运行中</h2>
              </div>
              <button
                className={styles.refreshButton}
                type="button"
                title="刷新 sessions"
                aria-label="刷新 sessions"
                onClick={() => void loadSessions()}
              >
                ↻
              </button>
            </div>

            <div className={styles.sessionCount}>
              <span>{sessions.length}</span>
              <small>sessions discovered</small>
            </div>

            <div className={styles.sessionList}>
              {sessions.length === 0 ? (
                <div className={styles.emptySessions}>
                  <span>⌁</span>
                  <p>还没有运行中的 tmux session</p>
                </div>
              ) : (
                sessions.map((session) => (
                  <button
                    type="button"
                    key={session.target}
                    className={`${styles.sessionItem} ${
                      selectedTarget === session.target
                        ? styles.sessionSelected
                        : ""
                    }`}
                    onClick={() => {
                      closeMarkdownPreview();
                      viewportPositionRef.current = {
                        target: session.target,
                        offset: 0,
                      };
                      setViewportPosition({
                        target: session.target,
                        offset: 0,
                      });
                      setSelectedTarget(session.target);
                    }}
                  >
                    <span
                      className={`${styles.sessionStatus} ${
                        session.dead ? styles.sessionDead : ""
                      }`}
                      aria-hidden="true"
                    />
                    <span className={styles.sessionMeta}>
                      <strong>{basename(session.directory)}</strong>
                      <small title={session.name}>{session.name}</small>
                      <em title={session.directory ?? undefined}>
                        {compactPath(session.directory)}
                      </em>
                    </span>
                    <span className={styles.sessionTime}>
                      {formatStartedAt(session.createdAt)}
                    </span>
                  </button>
                ))
              )}
            </div>
          </section>
        </aside>

        <section className={styles.consolePane}>
          {selectedSession ? (
            <>
              <div className={styles.consoleHeader}>
                <div className={styles.consoleIdentity}>
                  <span className={styles.liveIndicator} aria-hidden="true" />
                  <div>
                    <div className={styles.consoleTitleRow}>
                      <h1>{basename(selectedSession.directory)}</h1>
                      <span>{selectedSession.managed ? "managed" : "tmux"}</span>
                    </div>
                    <p title={selectedSession.directory ?? undefined}>
                      {compactPath(selectedSession.directory)}
                    </p>
                  </div>
                </div>

                <div className={styles.consoleActions}>
                  <button
                    type="button"
                    className={
                      scrollOffset > 0 ? styles.actionActive : ""
                    }
                    disabled={
                      !visibleSnapshot ||
                      visibleSnapshot.historySize === 0
                    }
                    onClick={() =>
                      scrollTerminal(
                        scrollOffset > 0 ? "bottom" : "up",
                      )
                    }
                  >
                    {scrollOffset > 0 ? "返回实时" : "回看上一屏"}
                  </button>
                  <button
                    type="button"
                    className={styles.dangerButton}
                    onClick={() => void closeSession()}
                  >
                    终止
                  </button>
                </div>
              </div>

              {error && (
                <div className={styles.errorBanner} role="alert">
                  <span>!</span>
                  <p>{error}</p>
                  <button
                    type="button"
                    aria-label="关闭错误"
                    onClick={() => setError(null)}
                  >
                    ×
                  </button>
                </div>
              )}

              <div
                ref={terminalFrameRef}
                className={`${styles.terminalFrame} ${
                  resizingTerminal ? styles.terminalFrameResizing : ""
                }`}
                style={
                  terminalHeight === null
                    ? undefined
                    : {
                        height: `${terminalHeight}px`,
                        flex: "0 0 auto",
                      }
                }
              >
                <div className={styles.terminalToolbar}>
                  <div className={styles.windowDots} aria-hidden="true">
                    <i />
                    <i />
                    <i />
                  </div>
                  <span>{selectedSession.name}</span>
                  <div className={styles.captureState}>
                    <i aria-hidden="true" />
                    {scrollOffset > 0
                      ? `↑ ${scrollOffset.toLocaleString()}`
                      : "live viewport"}
                  </div>
                </div>
                <div className={styles.historyBar}>
                  <div className={styles.historySummary}>
                    <i aria-hidden="true" />
                    <span>
                      {scrollOffset > 0 ? "历史窗口" : "实时窗口"}
                    </span>
                    <strong>
                      {scrollOffset > 0
                        ? `距实时 ${scrollOffset.toLocaleString()} 行`
                        : `${(
                            visibleSnapshot?.historySize ?? 0
                          ).toLocaleString()} 行可回溯`}
                    </strong>
                    {visibleSnapshot && (
                      <em>
                        {visibleSnapshot.paneWidth} ×{" "}
                        {visibleSnapshot.paneHeight}
                      </em>
                    )}
                  </div>
                  <div
                    className={styles.historyControls}
                    aria-label="终端窗口翻页"
                  >
                    <button
                      type="button"
                      disabled={
                        !visibleSnapshot ||
                        scrollOffset >= visibleSnapshot.historySize
                      }
                      onClick={() => scrollTerminal("up")}
                    >
                      上一屏
                    </button>
                    <button
                      type="button"
                      disabled={scrollOffset === 0}
                      onClick={() => scrollTerminal("down")}
                    >
                      下一屏
                    </button>
                    <button
                      type="button"
                      disabled={scrollOffset === 0}
                      onClick={() => scrollTerminal("bottom")}
                    >
                      回到实时
                    </button>
                  </div>
                </div>
                <div
                  ref={terminalRef}
                  className={styles.terminal}
                  tabIndex={0}
                  role="application"
                  aria-label={`${selectedSession.name} 终端窗口，支持滚轮、触摸、Page Up 和 Page Down 回看；聚焦后可使用方向键、Enter、Esc 和 Ctrl-C`}
                  onKeyDown={handleTerminalKeyDown}
                >
                  {visibleSnapshot ? (
                    <pre
                      className={`${styles.terminalScreen} ${
                        scrollOffset === 0
                          ? styles.terminalScreenLive
                          : ""
                      }`}
                      style={
                        terminalMetrics.height > 0
                          ? {
                              height: `${terminalMetrics.height}px`,
                            }
                          : undefined
                      }
                    >
                      <span className={styles.terminalScreenContent}>
                        {terminalContent
                          ? terminalContentParts.map((part) =>
                              part.reference ? (
                                <button
                                  className={styles.markdownPathLink}
                                  type="button"
                                  key={part.key}
                                  title={`预览 ${part.reference.path}${
                                    part.reference.line
                                      ? `（第 ${part.reference.line} 行）`
                                      : ""
                                  }`}
                                  onClick={() =>
                                    void openMarkdownPreview(
                                      part.reference!,
                                    )
                                  }
                                >
                                  {part.text}
                                </button>
                              ) : (
                                part.text
                              ),
                            )
                          : " "}
                      </span>
                    </pre>
                  ) : (
                    <div className={styles.terminalLoading}>
                      <span />
                      正在读取 tmux pane…
                    </div>
                  )}
                </div>
                <button
                  type="button"
                  className={styles.terminalResizeHandle}
                  role="separator"
                  aria-label="拖动调整终端高度；也可以使用上下方向键"
                  aria-orientation="horizontal"
                  aria-valuemin={MIN_TERMINAL_HEIGHT}
                  aria-valuemax={maximumTerminalHeight()}
                  aria-valuenow={
                    terminalHeight ??
                    Math.max(
                      MIN_TERMINAL_HEIGHT,
                      Math.round(terminalMetrics.height),
                    )
                  }
                  onPointerDown={beginTerminalResize}
                  onPointerMove={moveTerminalResize}
                  onPointerUp={finishTerminalResize}
                  onPointerCancel={finishTerminalResize}
                  onKeyDown={resizeTerminalFromKeyboard}
                >
                  <span aria-hidden="true" />
                  <em>拖动调整高度</em>
                </button>
              </div>

              <div className={styles.inputDock}>
                <div className={styles.keyStrip} aria-label="终端快捷键">
                  {KEY_ACTIONS.map((action) => (
                    <button
                      key={action.key}
                      type="button"
                      className={action.compact ? styles.compactKey : ""}
                      onClick={() => void sendKey(action.key)}
                    >
                      {action.label}
                    </button>
                  ))}
                  <span>聚焦终端后也可直接使用这些按键</span>
                </div>

                <form className={styles.promptForm} onSubmit={sendPrompt}>
                  <div className={styles.promptIcon} aria-hidden="true">
                    ›
                  </div>
                  <textarea
                    value={prompt}
                    rows={2}
                    placeholder="输入给 Codex 的 prompt…"
                    aria-label="Codex prompt"
                    onChange={(event) => setPrompt(event.target.value)}
                    onKeyDown={handlePromptKeyDown}
                  />
                  <div className={styles.promptSubmit}>
                    <span>⌘ ↵</span>
                    <button
                      type="submit"
                      disabled={sending || !prompt.trim()}
                    >
                      {sending ? "发送中" : "发送"}
                      <b aria-hidden="true">↑</b>
                    </button>
                  </div>
                </form>
              </div>
            </>
          ) : (
            <div className={styles.emptyConsole}>
              {error && (
                <div className={styles.errorBanner} role="alert">
                  <span>!</span>
                  <p>{error}</p>
                </div>
              )}
              <div className={styles.emptyMark} aria-hidden="true">
                <span>›</span>_
              </div>
              <span className={styles.eyebrow}>NO ACTIVE TARGET</span>
              <h1>选择一个 tmux session</h1>
              <p>
                从左侧选择已有窗口，或者指定目录启动一个新的 Codex。
                页面关闭后，tmux 中的任务仍会继续运行。
              </p>
              <button
                type="button"
                onClick={() => setDirectoryPickerOpen(true)}
              >
                选择目录并启动
              </button>
            </div>
          )}
        </section>
      </div>

      {notice && (
        <div className={styles.toast} role="status">
          <span>✓</span>
          {notice}
        </div>
      )}

      {directoryPickerOpen && (
        <div
          className={styles.modalBackdrop}
          role="presentation"
          onMouseDown={(event) => {
            if (event.target === event.currentTarget) {
              setDirectoryPickerOpen(false);
            }
          }}
        >
          <section
            className={styles.directoryModal}
            role="dialog"
            aria-modal="true"
            aria-labelledby="directory-picker-title"
          >
            <header>
              <div>
                <span className={styles.eyebrow}>WORKING DIRECTORY</span>
                <h2 id="directory-picker-title">选择工作目录</h2>
              </div>
              <button
                type="button"
                aria-label="关闭目录选择"
                onClick={() => setDirectoryPickerOpen(false)}
              >
                ×
              </button>
            </header>

            <form
              className={styles.pathForm}
              onSubmit={(event) => {
                event.preventDefault();
                void navigateDirectory(directoryInput);
              }}
            >
              <span aria-hidden="true">⌁</span>
              <input
                value={directoryInput}
                aria-label="目录绝对路径"
                onChange={(event) => setDirectoryInput(event.target.value)}
              />
              <button type="submit" disabled={loadingDirectory}>
                前往
              </button>
            </form>

            {directoryListing?.roots && (
              <div className={styles.rootList}>
                {directoryListing.roots.map((root) => (
                  <button
                    type="button"
                    key={root}
                    onClick={() => void navigateDirectory(root)}
                  >
                    {compactPath(root)}
                  </button>
                ))}
              </div>
            )}

            <div className={styles.directoryList}>
              {loadingDirectory ? (
                <div className={styles.directoryLoading}>
                  <span />
                  正在读取目录…
                </div>
              ) : (
                <>
                  {directoryListing?.parent && (
                    <button
                      type="button"
                      className={styles.directoryRow}
                      onClick={() =>
                        void navigateDirectory(directoryListing.parent!)
                      }
                    >
                      <span className={styles.folderGlyph}>↰</span>
                      <span>
                        <strong>上一级</strong>
                        <small>{compactPath(directoryListing.parent)}</small>
                      </span>
                      <em>打开</em>
                    </button>
                  )}
                  {directoryListing?.directories.map((entry) => (
                    <button
                      type="button"
                      className={styles.directoryRow}
                      key={entry.path}
                      onClick={() => void navigateDirectory(entry.path)}
                    >
                      <span className={styles.folderGlyph}>▱</span>
                      <span>
                        <strong>{entry.name}</strong>
                        <small>{compactPath(entry.path)}</small>
                      </span>
                      <em>打开</em>
                    </button>
                  ))}
                  {directoryListing?.directories.length === 0 && (
                    <div className={styles.noDirectories}>
                      这个目录中没有可进入的子目录
                    </div>
                  )}
                </>
              )}
            </div>

            <footer>
              <div>
                <small>当前目录</small>
                <strong title={directoryListing?.path}>
                  {compactPath(directoryListing?.path ?? null)}
                </strong>
              </div>
              <button
                type="button"
                disabled={!directoryListing || loadingDirectory}
                onClick={chooseCurrentDirectory}
              >
                选择此目录
              </button>
            </footer>
          </section>
        </div>
      )}

      {markdownVisible && markdownReference && (
        <div
          className={styles.markdownBackdrop}
          role="presentation"
          onMouseDown={(event) => {
            if (event.target === event.currentTarget) closeMarkdownPreview();
          }}
        >
          <aside
            className={styles.markdownDrawer}
            role="dialog"
            aria-modal="true"
            aria-labelledby="markdown-preview-title"
          >
            <header className={styles.markdownHeader}>
              <div>
                <span className={styles.eyebrow}>MARKDOWN PREVIEW</span>
                <h2 id="markdown-preview-title">
                  {basename(markdownDocument?.path ?? markdownReference.path)}
                </h2>
              </div>
              <button
                type="button"
                aria-label="关闭 Markdown 预览"
                onClick={closeMarkdownPreview}
              >
                ×
              </button>
            </header>

            <div className={styles.markdownSource}>
              <div>
                <span
                  className={`${styles.markdownStatusDot} ${
                    markdownError ? styles.markdownStatusError : ""
                  }`}
                  aria-hidden="true"
                />
                <strong>
                  {markdownLoading
                    ? "正在读取"
                    : markdownError
                      ? "读取失败"
                      : "已加载"}
                </strong>
              </div>
              <code title={markdownDocument?.path ?? markdownReference.path}>
                {markdownDocument?.path ?? markdownReference.path}
              </code>
              {markdownReference.line && (
                <span>第 {markdownReference.line} 行</span>
              )}
            </div>

            <div className={styles.markdownViewport}>
              {markdownLoading ? (
                <div className={styles.markdownLoading} role="status">
                  <span aria-hidden="true" />
                  <strong>正在生成预览</strong>
                  <p>从当前 tmux session 的工作目录读取 Markdown…</p>
                </div>
              ) : markdownError ? (
                <div className={styles.markdownFailure} role="alert">
                  <span aria-hidden="true">!</span>
                  <strong>无法打开这个文件</strong>
                  <p>{markdownError}</p>
                  <button
                    type="button"
                    onClick={() => void openMarkdownPreview(markdownReference)}
                  >
                    重新尝试
                  </button>
                </div>
              ) : markdownDocument ? (
                markdownDocument.content.trim() ? (
                  <article className={styles.markdownContent}>
                    <ReactMarkdown
                      remarkPlugins={[remarkGfm]}
                      skipHtml
                      components={{
                        a: ({ children, href }) => (
                          <a href={href} target="_blank" rel="noreferrer">
                            {children}
                          </a>
                        ),
                      }}
                    >
                      {markdownDocument.content}
                    </ReactMarkdown>
                  </article>
                ) : (
                  <div className={styles.markdownEmpty}>
                    <span aria-hidden="true">◇</span>
                    <strong>空的 Markdown 文件</strong>
                    <p>文件读取成功，但当前没有可预览的内容。</p>
                  </div>
                )
              ) : null}
            </div>
          </aside>
        </div>
      )}
    </main>
  );
}
