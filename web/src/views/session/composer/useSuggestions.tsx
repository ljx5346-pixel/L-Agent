import { useEffect, useId, useLayoutEffect, useRef, useState, type KeyboardEvent, type RefObject } from 'react';
import { rpc } from '../../../api/client';
import { errorText } from '../../../api/parse';
import { RPC_METHODS } from '../../../api/types';
import type { InputBarProps } from './InputBar';

interface Choice {
  name: string;
  description?: string;
  action?: () => void;
}

function matchToken(text: string, end: number) {
  const prefix = text.slice(0, end);
  const slash = /^\s*\/([^\s/]*)$/.exec(prefix);
  const file = /(?:^|[^\w@])@([^\s@"]*)$/.exec(prefix);
  const query = slash?.[1] ?? file?.[1];
  if (query === undefined) return null;
  return { trigger: slash ? '/' as const : '@' as const, query, start: end - query.length - 1, end };
}

export function useSuggestions(
  ref: RefObject<HTMLTextAreaElement | null>,
  { sessionId, value, onChange, onNewSession, onOpenTier, onOpenUsage, onOpenBalances }: InputBarProps,
) {
  const listId = useId();
  const selected = useRef<HTMLButtonElement>(null);
  const caret = useRef<number | null>(null);
  const [token, setToken] = useState<ReturnType<typeof matchToken>>(null);
  const [results, setResults] = useState<Choice[]>([]);
  const [pending, setPending] = useState(false);
  const [error, setError] = useState('');
  const [index, setIndex] = useState(0);
  const trigger = token?.trigger;
  const query = token?.query;

  function update(el: HTMLTextAreaElement) {
    const next = el.selectionStart === el.selectionEnd ? matchToken(el.value, el.selectionStart) : null;
    if (next?.trigger !== trigger || next?.query !== query) {
      setIndex(0);
      setResults([]);
      setError('');
      setPending(!!next);
    }
    setToken(next);
  }

  useEffect(() => setToken(null), [sessionId]);
  useEffect(() => {
    if (!sessionId || !trigger || query === undefined) return;
    const request = new AbortController();
    // 连续输入路径时合并磁盘检索，过期响应不能覆盖当前光标处的候选。
    const timer = window.setTimeout(() => {
      rpc(RPC_METHODS.SessionSuggestions, { id: sessionId, trigger, query }, { signal: request.signal })
        .then((items) => {
          if (request.signal.aborted) return;
          setResults(items);
          setPending(false);
        })
        .catch((err: unknown) => {
          if (request.signal.aborted) return;
          setError(errorText(err));
          setPending(false);
        });
    }, trigger === '@' && query ? 120 : 0);
    return () => {
      clearTimeout(timer);
      request.abort();
    };
  }, [sessionId, trigger, query]);

  const commands: Choice[] = [
    { name: 'new', description: '新建会话', action: onNewSession },
    { name: 'tier', description: '切换档位或模型', action: onOpenTier },
    { name: 'usage', description: '查看任务与用量', action: onOpenUsage },
    { name: 'balances', description: '查看渠道余量', action: onOpenBalances },
  ];
  const keyword = query?.toLowerCase() ?? '';
  const choices = trigger === '/' ? [...results, ...commands.filter((item) =>
    item.action && (item.name + item.description).includes(keyword),
  )] : results;
  if (trigger === '/' && keyword) {
    const rank = ({ name }: Choice) => {
      const lower = name.toLowerCase();
      if (lower === keyword) return 0;
      if (lower.startsWith(keyword)) return 1;
      return lower.includes(keyword) ? 2 : 3;
    };
    choices.sort((a, b) => rank(a) - rank(b));
  }
  const status = pending ? '正在查找…' : error || (choices.length ? '' : '没有匹配项');
  const open = !!token && !!sessionId && value.slice(token.start, token.end) === token.trigger + token.query;

  useLayoutEffect(() => {
    selected.current?.scrollIntoView({ block: 'nearest' });
  }, [index, results]);

  useLayoutEffect(() => {
    if (caret.current !== null) {
      ref.current?.setSelectionRange(caret.current, caret.current);
      caret.current = null;
    }
  }, [value, ref]);

  function accept(item: Choice) {
    if (!token) return;
    const name = trigger === '@' && /\s/.test(item.name) ? '"' + item.name + '"' : item.name;
    const insert = item.action ? '' : token.trigger + name + ' ';
    const before = value.slice(0, token.start) + insert;
    setToken(null);
    caret.current = before.length;
    onChange(before + value.slice(token.end));
    item.action?.();
  }

  function handleKey(event: KeyboardEvent<HTMLTextAreaElement>) {
    if (!open || event.shiftKey || event.nativeEvent.isComposing) return false;
    if (event.key === 'Escape') {
      setToken(null);
    } else if (choices.length && (event.key === 'ArrowDown' || event.key === 'ArrowUp')) {
      const delta = event.key === 'ArrowDown' ? 1 : -1;
      setIndex((index + delta + choices.length) % choices.length);
    } else if (event.key === 'Tab' || event.key === 'Enter') {
      if (pending) return true;
      const item = choices[index];
      if (!item) return false;
      accept(item);
    } else {
      return false;
    }
    return true;
  }

  const menu = open && (
    <div className="ma-composer__suggestions" id={listId} role="listbox" aria-label={trigger === '/' ? '技能与指令' : '工作区文件'}>
      {choices.map((item, i) => (
        <button type="button" key={i} id={listId + i} role="option" aria-selected={i === index}
          ref={i === index ? selected : undefined} tabIndex={-1}
          onMouseDown={(e) => e.preventDefault()} onClick={() => accept(item)} title={item.description || item.name}>
          <span>{trigger}{item.name}</span>
          {trigger === '/' && <small>{item.description}</small>}
          {trigger === '/' && <em>{item.action ? '指令' : '技能'}</em>}
        </button>
      ))}
      {status && <div role="status">{status}</div>}
    </div>
  );
  return { menu, handleKey, update, attrs: {
    'aria-expanded': open,
    'aria-controls': open ? listId : undefined,
    'aria-activedescendant': open && choices[index] ? listId + index : undefined,
    onBlur: () => setToken(null),
  } };
}
