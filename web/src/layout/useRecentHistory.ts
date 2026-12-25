import { useEffect, useRef, useState } from 'react';
import { rpc } from '../api/client';
import { errorText } from '../api/parse';
import { RPC_METHODS, type HistoryCursor, type HistoryItem, type HistorySource, type SessionMeta } from '../api/types';
import { hasSessionContent } from '../views/sessionList';

interface HistoryActions {
  more: () => void;
  refresh: () => void;
  update: (meta: SessionMeta) => void;
}

function historyKey(item: HistoryItem) {
  return item.presetId + ':' + item.id;
}

function mergeHistory(current: HistoryItem[], incoming: HistoryItem[]): HistoryItem[] {
  const items = new Map(current.map((item) => [historyKey(item), item]));
  let changed = false;
  for (const item of incoming) {
    const key = historyKey(item);
    const prev = items.get(key);
    if (prev && prev.updatedAt > item.updatedAt) continue;
    if (prev && prev.updatedAt === item.updatedAt && prev.title === item.title &&
      (prev.presetId !== 'session' || (item.presetId === 'session' && prev.status === item.status))) continue;
    items.set(key, item);
    changed = true;
  }
  return changed ? [...items.values()].sort((a, b) =>
    b.updatedAt - a.updatedAt || (historyKey(a) < historyKey(b) ? 1 : -1)) : current;
}

export function useRecentHistory(workspacePath: string, reloadToken: number) {
  const [source, setSource] = useState('');
  const [sources, setSources] = useState<HistorySource[]>([]);
  const [revision, setRevision] = useState(0);
  useEffect(() => {
    const reset = () => setRevision((value) => value + 1);
    window.addEventListener('terminal-presets-changed', reset);
    return () => window.removeEventListener('terminal-presets-changed', reset);
  }, []);
  const [items, setItems] = useState<HistoryItem[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [hasMore, setHasMore] = useState(false);
  const actions = useRef<HistoryActions | null>(null);
  const key = JSON.stringify([workspacePath, source, revision]);
  const [loadedKey, setLoadedKey] = useState('');

  useEffect(() => {
    setLoadedKey(key);
    setItems([]);
    setHasMore(false);
    setError('');
    if (!workspacePath) return;
    const controller = new AbortController();
    const { signal } = controller;
    let next: HistoryCursor | undefined;
    let newest = 0;
    let loading = false;
    let initialized = false;
    let refreshPending = false;

    async function load(refresh: boolean) {
      if (loading) {
        refreshPending ||= refresh;
        return;
      }
      if (!refresh && initialized && !next) return;
      loading = true;
      setBusy(true);
      // 向上同步与向下翻页使用独立边界，新消息置顶不会移动已加载列表的尾部游标。
      const incremental = refresh && initialized && newest > 0;
      const since = incremental ? newest : undefined;
      let before = incremental ? undefined : next;
      let latest = newest;
      try {
        do {
          const page = await rpc(RPC_METHODS.TerminalHistory, { workspacePath, source, before, since }, { signal });
          if (signal.aborted) return;
          if (page.sources) {
            setSources(page.sources);
            if (source && !page.sources.some((item) => item.id === source)) setSource('');
          }
          setError(page.warnings.join('\n'));
          if (page.items.length) {
            latest = Math.max(latest, page.items[0]!.updatedAt);
            setItems((current) => mergeHistory(current, page.items));
          }
          before = page.next;
        } while (incremental && before);
        if (!incremental) {
          next = before;
          setHasMore(!!next);
        }
        newest = latest;
        initialized = true;
      } catch (err) {
        if (!signal.aborted) setError(errorText(err));
      } finally {
        loading = false;
        if (!signal.aborted) {
          setBusy(false);
          if (refreshPending) {
            refreshPending = false;
            void load(true);
          }
        }
      }
    }

    const refresh = () => void load(true);
    actions.current = {
      refresh,
      more: () => void load(false),
      update(meta) {
        if (meta.workspacePath !== workspacePath || (source && source !== 'session')) return;
        if (!hasSessionContent(meta) && meta.eventCount <= 1) return;
        setItems((current) => mergeHistory(current, [{
          presetId: 'session', id: meta.id, title: meta.title, updatedAt: meta.updatedAt, status: meta.status,
        }]));
      },
    };
    void load(false);
    window.addEventListener('focus', refresh);
    // 外部工具没有 L 的事件推送，前台每半分钟检查增量，后台等窗口重新聚焦。
    const timer = window.setInterval(() => {
      if (document.hasFocus() && source !== 'session') refresh();
    }, 30_000);
    return () => {
      actions.current = null;
      controller.abort();
      window.clearInterval(timer);
      window.removeEventListener('focus', refresh);
    };
  }, [workspacePath, source, key]);

  useEffect(() => {
    if (reloadToken > 0) actions.current?.refresh();
  }, [reloadToken]);

  return {
    key, sources, source, setSource, busy, error, hasMore, items: loadedKey === key ? items : [],
    more: () => actions.current?.more(),
    refresh: () => actions.current?.refresh(),
    actions,
  };
}
