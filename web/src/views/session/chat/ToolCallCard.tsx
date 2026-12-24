import { useEffect, useMemo, useState, type ReactNode } from 'react';
import { asRecord, readArray, readNumber, readString } from '../../../api/parse';
import { CheckCircle2, ChevronDown, ChevronRight, Copy, Loader2, XCircle } from '../../../components';
import { formatDurationLabel, type ToolCallStep } from '../model';
import { CodeCard, DiffBlock, JsonTree } from '../primitives';
import './ToolCallCard.css';

export interface ToolCallCardProps {
  step: ToolCallStep;
  /** 受控展开状态；传入后由父组件决定展开与收起。 */
  open?: boolean;
  onOpenChange?: (open: boolean) => void;
  /** 非受控模式下的初始展开状态。 */
  defaultOpen?: boolean;
  className?: string;
}

const TOOL_KIND_LABELS: Record<string, string> = {
  shell: 'Shell',
  read: 'Read',
  edit: 'Edit',
  write: 'Write',
  search: 'Search',
  todo: 'Todo',
  'read-image': 'Image',
  ask: 'Ask',
  generic: 'Tool',
};

const PATH_KEYS = ['path', 'file_path', 'filePath', 'target_file', 'targetFile', 'filename'] as const;
const COMMAND_KEYS = ['command', 'cmd', 'script'] as const;
const CONTENT_KEYS = ['content', 'text', 'file_content', 'fileContent'] as const;
const OLD_TEXT_KEYS = ['old_string', 'oldString', 'old_text', 'oldText', 'old_str', 'oldStr'] as const;
const NEW_TEXT_KEYS = ['new_string', 'newString', 'new_text', 'newText', 'new_str', 'newStr'] as const;
const QUERY_KEYS = ['query', 'pattern', 'keyword', 'q', 'search'] as const;
const TODO_KEYS = ['todos', 'items', 'tasks', 'plan'] as const;
const EXIT_LINE_RE = /\n?\[exit code: (-?\d+|null)\]\s*$/;
const SIGNAL_LINE_RE = /\n?\[killed by signal: ([^\]\n]+)\]\s*$/;
const EXIT_TEXT_RE = /(?:exit code|exitCode|退出码)\s*[:=]?\s*(-?\d+)/i;

function pickString(record: Record<string, unknown>, keys: readonly string[]): string {
  for (const key of keys) {
    const value = record[key];
    if (typeof value === 'string' && value !== '') {
      return value;
    }
  }
  return '';
}

function firstLine(text: string, max = 96): string {
  const line = text.replace(/\r/g, '').split('\n')[0] ?? '';
  return line.length > max ? `${line.slice(0, max)}…` : line;
}

/** 读取工具步骤的解析后入参对象；解析失败或非对象时为 null。 */
function stepArgs(step: ToolCallStep): Record<string, unknown> | null {
  return asRecord(step.parsedArgs);
}

function stepArgPath(step: ToolCallStep): string {
  const args = stepArgs(step);
  return args === null ? '' : pickString(args, PATH_KEYS);
}

interface ExitStatus {
  exitCode?: number | null;
  signal?: string;
}

/** 从工具结果文本中提取退出码或终止信号，兼容 DSH 结果尾注与 JSON 结果体。 */
function extractExitStatus(resultContent: string): ExitStatus {
  if (resultContent.trim() === '') {
    return {};
  }
  const signalMatch = SIGNAL_LINE_RE.exec(resultContent);
  if (signalMatch?.[1] !== undefined) {
    return { signal: signalMatch[1] };
  }
  const exitLine = EXIT_LINE_RE.exec(resultContent);
  if (exitLine?.[1] !== undefined) {
    return { exitCode: exitLine[1] === 'null' ? null : Number(exitLine[1]) };
  }
  try {
    const parsed: unknown = JSON.parse(resultContent);
    const record = asRecord(parsed);
    if (record !== null) {
      const code = readNumber(record.exitCode) ?? readNumber(record.exit_code);
      if (code !== undefined) {
        return { exitCode: code };
      }
      const signal = readString(record.signal);
      if (signal !== undefined && signal !== '') {
        return { signal };
      }
    }
  } catch {
    // 普通文本结果继续走正则提取
  }
  const textMatch = EXIT_TEXT_RE.exec(resultContent);
  if (textMatch?.[1] !== undefined) {
    return { exitCode: Number(textMatch[1]) };
  }
  return {};
}

function exitBadgeLabel(status: ExitStatus): string {
  if (status.signal !== undefined) {
    return `信号 ${status.signal}`;
  }
  if (status.exitCode === null) {
    return '无退出码';
  }
  return `退出码 ${status.exitCode}`;
}

function isExitFailure(status: ExitStatus): boolean {
  return (
    status.signal !== undefined ||
    status.exitCode === null ||
    (status.exitCode !== undefined && status.exitCode !== 0)
  );
}

interface TodoEntry {
  content: string;
  status: string;
}

function readTodos(value: unknown): TodoEntry[] {
  const list = readArray(value);
  if (list === undefined) {
    return [];
  }
  const entries: TodoEntry[] = [];
  for (const raw of list) {
    const record = asRecord(raw);
    if (record === null) {
      continue;
    }
    const content =
      readString(record.content) ??
      readString(record.title) ??
      readString(record.task) ??
      readString(record.text) ??
      '';
    if (content === '') {
      continue;
    }
    entries.push({ content, status: readString(record.status) ?? readString(record.state) ?? '' });
  }
  return entries;
}

function stepTodos(step: ToolCallStep): TodoEntry[] {
  const args = stepArgs(step);
  if (args === null) {
    return [];
  }
  for (const key of TODO_KEYS) {
    const entries = readTodos(args[key]);
    if (entries.length > 0) {
      return entries;
    }
  }
  return [];
}

function summarizeStep(step: ToolCallStep): string {
  const args = stepArgs(step);
  switch (step.kind) {
    case 'shell': {
      const command = args === null ? '' : pickString(args, COMMAND_KEYS);
      return firstLine(command !== '' ? command : step.argsRaw);
    }
    case 'read':
    case 'edit':
    case 'write':
    case 'read-image': {
      const path = stepArgPath(step);
      return path !== '' ? firstLine(path, 120) : firstLine(step.argsRaw);
    }
    case 'search': {
      if (args === null) {
        return firstLine(step.argsRaw);
      }
      const query = pickString(args, QUERY_KEYS);
      const path = pickString(args, PATH_KEYS);
      return [firstLine(query), firstLine(path, 64)].filter(Boolean).join(' · ') || firstLine(step.argsRaw);
    }
    case 'todo': {
      const entries = stepTodos(step);
      if (entries.length === 0) {
        return firstLine(step.argsRaw);
      }
      const done = entries.filter((entry) => entry.status === 'completed' || entry.status === 'done').length;
      return `待办 ${done}/${entries.length} 已完成`;
    }
    case 'ask': {
      if (args === null) {
        return firstLine(step.argsRaw);
      }
      const question = pickString(args, ['question', 'prompt', 'message']);
      if (question !== '') {
        return firstLine(question);
      }
      const options = readArray(args.options);
      return options !== undefined && options.length > 0 ? `${options.length} 个选项` : firstLine(step.argsRaw);
    }
    default: {
      if (args !== null) {
        for (const value of Object.values(args)) {
          if (typeof value === 'string' && value !== '') {
            return firstLine(value);
          }
        }
      }
      return firstLine(step.argsRaw !== '' ? step.argsRaw : step.resultContent);
    }
  }
}

function copyText(text: string): void {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    void navigator.clipboard.writeText(text).catch(() => undefined);
  }
}

function CopyButton({ text, label = '复制' }: { text: string; label?: string }) {
  const [copied, setCopied] = useState(false);
  useEffect(() => {
    if (!copied) {
      return;
    }
    const timer = window.setTimeout(() => setCopied(false), 1600);
    return () => window.clearTimeout(timer);
  }, [copied]);
  return (
    <button
      type="button"
      className="ma-toolcall__copy"
      title={label}
      aria-label={label}
      onClick={() => {
        copyText(text);
        setCopied(true);
      }}
    >
      {copied ? <CheckCircle2 size={13} /> : <Copy size={13} />}
      <span>{copied ? '已复制' : label}</span>
    </button>
  );
}

function SectionLabel({ children }: { children: ReactNode }) {
  return <div className="ma-toolcall__section-label">{children}</div>;
}

function RawArgsFallback({ step }: { step: ToolCallStep }) {
  if (step.argsRaw.trim() === '') {
    return <div className="ma-toolcall__empty">（无入参）</div>;
  }
  return <JsonTree value={step.argsRaw} />;
}

function ShellDetails({ step, exitStatus }: { step: ToolCallStep; exitStatus: ExitStatus }) {
  const args = stepArgs(step);
  const command = args === null ? step.argsRaw : pickString(args, COMMAND_KEYS) || step.argsRaw;
  const workdir = args === null ? '' : pickString(args, ['workdir', 'cwd', 'directory']);
  return (
    <div className="ma-toolcall__sections">
      <section className="ma-toolcall__section">
        <SectionLabel>入参 · 命令</SectionLabel>
        <div className="ma-toolcall__command">
          {workdir !== '' && <span className="ma-toolcall__workdir">{workdir}</span>}
          <pre>{command}</pre>
          <CopyButton text={command} label="复制命令" />
        </div>
      </section>
      <section className="ma-toolcall__section">
        <SectionLabel>
          出参 · 输出
          {exitStatus.exitCode !== undefined || exitStatus.signal !== undefined ? (
            <span className={`ma-toolcall__exit ma-toolcall__exit--${isExitFailure(exitStatus) ? 'err' : 'ok'}`}>
              {exitBadgeLabel(exitStatus)}
            </span>
          ) : null}
        </SectionLabel>
        {step.resultContent.trim() === '' ? (
          <div className="ma-toolcall__empty">
            {step.status === 'running' ? '命令运行中…' : '（无输出）'}
          </div>
        ) : (
          <pre className={`ma-toolcall__terminal${step.isError ? ' ma-toolcall__terminal--error' : ''}`}>
            {step.resultContent}
          </pre>
        )}
        {step.spilledPath !== '' && (
          <div className="ma-toolcall__spill">完整输出已落盘：{step.spilledPath}</div>
        )}
      </section>
    </div>
  );
}

function FilePathBar({ path, extra }: { path: string; extra?: string }) {
  return (
    <div className="ma-toolcall__pathbar">
      <span className="ma-toolcall__path">{path === '' ? '（未知路径）' : path}</span>
      {extra !== undefined && extra !== '' && <span className="ma-toolcall__path-meta">{extra}</span>}
    </div>
  );
}

function FileMutationDetails({ step }: { step: ToolCallStep }) {
  const args = stepArgs(step);
  const path = stepArgPath(step);
  const content = args === null ? '' : pickString(args, CONTENT_KEYS);
  const oldText = args === null ? '' : pickString(args, OLD_TEXT_KEYS);
  const newText = args === null ? '' : pickString(args, NEW_TEXT_KEYS);
  const patchInput = args === null ? '' : pickString(args, ['input', 'patch']);

  let diffView: ReactNode;
  if (step.kind === 'write') {
    if (content !== '') {
      diffView = <DiffBlock oldText="" newText={content} />;
    } else if (args !== null) {
      diffView = <RawArgsFallback step={step} />;
    } else {
      diffView = <RawArgsFallback step={step} />;
    }
  } else if (step.kind === 'edit') {
    if (patchInput !== '') {
      diffView = <DiffBlock unifiedDiff={patchInput} />;
    } else if (oldText !== '' || newText !== '') {
      diffView = <DiffBlock oldText={oldText} newText={newText} />;
    } else {
      diffView = <RawArgsFallback step={step} />;
    }
  } else {
    diffView = <RawArgsFallback step={step} />;
  }

  return (
    <div className="ma-toolcall__sections">
      <section className="ma-toolcall__section">
        <SectionLabel>入参 · {step.kind === 'write' ? '写入预览' : '修改内容'}</SectionLabel>
        <FilePathBar path={path} />
        <div className="ma-toolcall__diff">{diffView}</div>
      </section>
      <section className="ma-toolcall__section">
        <SectionLabel>出参 · 工具结果</SectionLabel>
        <div className={`ma-toolcall__result-line ma-toolcall__result-line--${step.isError ? 'err' : step.status === 'running' ? 'running' : 'ok'}`}>
          {step.isError ? (
            <XCircle size={13} />
          ) : step.status === 'running' ? (
            <Loader2 size={13} />
          ) : (
            <CheckCircle2 size={13} />
          )}
          <span>{step.status === 'running' ? '执行中…' : step.isError ? '执行失败' : '执行成功'}</span>
        </div>
        {step.resultContent.trim() !== '' && (
          <pre className={`ma-toolcall__output${step.isError ? ' ma-toolcall__output--error' : ''}`}>
            {step.resultContent}
          </pre>
        )}
      </section>
    </div>
  );
}

function ReadDetails({ step }: { step: ToolCallStep }) {
  const args = stepArgs(step);
  const path = stepArgPath(step);
  const offset = args === null ? undefined : readNumber(args.offset) ?? readNumber(args.start_line) ?? readNumber(args.startLine);
  const limit = args === null ? undefined : readNumber(args.limit) ?? readNumber(args.end_line) ?? readNumber(args.endLine);
  const rangeParts: string[] = [];
  if (offset !== undefined) {
    rangeParts.push(`起始行 ${offset}`);
  }
  if (limit !== undefined) {
    rangeParts.push(offset !== undefined ? `共 ${limit} 行` : `截至第 ${limit} 行`);
  }
  const language = detectLanguage(path);
  const text = stripReadEnvelope(step.resultContent);
  return (
    <div className="ma-toolcall__sections">
      <section className="ma-toolcall__section">
        <SectionLabel>入参 · 文件与范围</SectionLabel>
        <FilePathBar path={path} extra={rangeParts.join(' · ')} />
        {path === '' && <RawArgsFallback step={step} />}
      </section>
      <section className="ma-toolcall__section">
        <SectionLabel>出参 · 读取内容</SectionLabel>
        {text.trim() === '' ? (
          <div className="ma-toolcall__empty">
            {step.status === 'running' ? '读取中…' : '（无内容）'}
          </div>
        ) : (
          <CodeCard code={text.replace(/\n$/, '')} language={language} />
        )}
      </section>
    </div>
  );
}

function detectLanguage(path: string): string {
  const dot = path.lastIndexOf('.');
  if (dot < 0) {
    return 'text';
  }
  const ext = path.slice(dot + 1).toLowerCase();
  const map: Record<string, string> = {
    ts: 'typescript',
    tsx: 'typescript',
    js: 'javascript',
    jsx: 'javascript',
    go: 'go',
    py: 'python',
    rs: 'rust',
    json: 'json',
    md: 'markdown',
    css: 'css',
    html: 'html',
    sh: 'bash',
    ps1: 'powershell',
    yml: 'yaml',
    yaml: 'yaml',
  };
  return map[ext] ?? 'text';
}

function stripReadEnvelope(content: string): string {
  const match = /^<path>[^\n]*<\/path>\n<type>file<\/type>\n<content>\n([\s\S]*)\n<\/content>\s*$/u.exec(content);
  return match?.[1] ?? content;
}

interface SearchMatch {
  file: string;
  line: number | null;
  text: string;
}

function parseSearchMatches(content: string): SearchMatch[] {
  const trimmed = content.trim();
  if (trimmed === '') {
    return [];
  }
  try {
    const parsed: unknown = JSON.parse(trimmed);
    const record = asRecord(parsed);
    const list = record !== null
      ? readArray(record.matches) ?? readArray(record.results) ?? readArray(record.files) ?? readArray(record.items)
      : readArray(parsed);
    if (list !== undefined) {
      const out: SearchMatch[] = [];
      for (const raw of list) {
        const item = asRecord(raw);
        if (item === null) {
          continue;
        }
        const nested = readArray(item.matches);
        if (nested !== undefined) {
          const file = readString(item.file) ?? readString(item.path) ?? '';
          for (const rawMatch of nested) {
            const match = asRecord(rawMatch);
            if (match === null) {
              continue;
            }
            out.push({
              file,
              line: readNumber(match.line) ?? readNumber(match.lineNumber) ?? readNumber(match.line_number) ?? null,
              text: readString(match.text) ?? readString(match.lineText) ?? readString(match.content) ?? '',
            });
          }
          continue;
        }
        out.push({
          file: readString(item.file) ?? readString(item.path) ?? '',
          line: readNumber(item.line) ?? readNumber(item.lineNumber) ?? readNumber(item.line_number) ?? null,
          text: readString(item.text) ?? readString(item.lineText) ?? readString(item.content) ?? '',
        });
      }
      if (out.length > 0) {
        return out;
      }
    }
  } catch {
    // 非 JSON 结果按逐行文本解析
  }
  const parts = trimmed.split(/\r?\n/).filter((line) => line.trim() !== '');
  return parts.map((line) => {
    const match = /^(.+?):(\d+):(.*)$/.exec(line) ?? /^(.+?):(\d+)$/.exec(line);
    if (match) {
      return { file: match[1] ?? '', line: Number(match[2] ?? '0') || null, text: match[3] ?? '' };
    }
    return { file: '', line: null, text: line };
  });
}

function SearchDetails({ step }: { step: ToolCallStep }) {
  const args = stepArgs(step);
  const query = args === null ? '' : pickString(args, QUERY_KEYS);
  const path = args === null ? '' : pickString(args, PATH_KEYS);
  const mode = step.toolName || 'search';
  const matches = parseSearchMatches(step.resultContent);
  return (
    <div className="ma-toolcall__sections">
      <section className="ma-toolcall__section">
        <SectionLabel>入参 · 查询条件</SectionLabel>
        <div className="ma-toolcall__search-meta">
          <span className="ma-toolcall__chip">{mode}</span>
          {query !== '' && <span className="ma-toolcall__query">{query}</span>}
          {path !== '' && <span className="ma-toolcall__path-inline">@ {path}</span>}
        </div>
        {query === '' && path === '' && <RawArgsFallback step={step} />}
      </section>
      <section className="ma-toolcall__section">
        <SectionLabel>出参 · 匹配结果（{matches.length}）</SectionLabel>
        {matches.length === 0 ? (
          <div className="ma-toolcall__empty">
            {step.status === 'running' ? '搜索中…' : '（无匹配结果）'}
          </div>
        ) : (
          <ul className="ma-toolcall__matches">
            {matches.map((match, index) => (
              <li key={index} className="ma-toolcall__match">
                {match.file !== '' && <span className="ma-toolcall__match-file">{match.file}</span>}
                {match.line !== null && <span className="ma-toolcall__match-line">:{match.line}</span>}
                {match.text !== '' && <pre className="ma-toolcall__match-text">{match.text}</pre>}
              </li>
            ))}
          </ul>
        )}
      </section>
    </div>
  );
}

function todoStatusLabel(status: string): string {
  if (status === 'completed' || status === 'done') {
    return '已完成';
  }
  if (status === 'in_progress' || status === 'running' || status === 'active') {
    return '进行中';
  }
  return '待处理';
}

function TodoDetails({ step }: { step: ToolCallStep }) {
  const entries = stepTodos(step);
  return (
    <div className="ma-toolcall__sections">
      <section className="ma-toolcall__section">
        <SectionLabel>入参 · 任务列表</SectionLabel>
        {entries.length === 0 ? (
          <RawArgsFallback step={step} />
        ) : (
          <ul className="ma-toolcall__todos">
            {entries.map((entry, index) => {
              const done = entry.status === 'completed' || entry.status === 'done';
              const active = entry.status === 'in_progress' || entry.status === 'running' || entry.status === 'active';
              return (
                <li key={index} className={`ma-toolcall__todo${done ? ' ma-toolcall__todo--done' : ''}${active ? ' ma-toolcall__todo--active' : ''}`}>
                  <span className="ma-toolcall__todo-mark" aria-hidden="true">
                    {done ? <CheckCircle2 size={13} /> : active ? <span className="ma-toolcall__dot" /> : <span className="ma-toolcall__ring" />}
                  </span>
                  <span className="ma-toolcall__todo-text">{entry.content}</span>
                  <span className="ma-toolcall__todo-status">{todoStatusLabel(entry.status)}</span>
                </li>
              );
            })}
          </ul>
        )}
      </section>
      <section className="ma-toolcall__section">
        <SectionLabel>出参 · 工具结果</SectionLabel>
        {step.resultContent.trim() === '' ? (
          <div className="ma-toolcall__empty">
            {step.status === 'running' ? '执行中…' : '（无输出）'}
          </div>
        ) : (
          <pre className={`ma-toolcall__output${step.isError ? ' ma-toolcall__output--error' : ''}`}>
            {step.resultContent}
          </pre>
        )}
      </section>
    </div>
  );
}

function isJsonText(text: string): boolean {
  const trimmed = text.trim();
  if (trimmed === '' || (trimmed.charAt(0) !== '{' && trimmed.charAt(0) !== '[')) {
    return false;
  }
  try {
    JSON.parse(trimmed);
    return true;
  } catch {
    return false;
  }
}

function GenericDetails({ step }: { step: ToolCallStep }) {
  const argsValue = step.parsedArgs !== null ? step.parsedArgs : step.argsRaw;
  const output = step.resultContent;
  return (
    <div className="ma-toolcall__sections">
      <section className="ma-toolcall__section">
        <SectionLabel>入参</SectionLabel>
        {step.argsRaw.trim() === '' && step.parsedArgs === null ? (
          <div className="ma-toolcall__empty">（无入参）</div>
        ) : (
          <JsonTree value={argsValue} />
        )}
      </section>
      <section className="ma-toolcall__section">
        <SectionLabel>
          出参
          {output.trim() !== '' && <CopyButton text={output} label="复制出参" />}
        </SectionLabel>
        {output.trim() === '' ? (
          <div className="ma-toolcall__empty">
            {step.status === 'running' ? '执行中…' : '（无输出）'}
          </div>
        ) : isJsonText(output) ? (
          <JsonTree value={output} />
        ) : (
          <pre className={`ma-toolcall__output${step.isError ? ' ma-toolcall__output--error' : ''}`}>
            {output}
          </pre>
        )}
        {step.spilledPath !== '' && (
          <div className="ma-toolcall__spill">完整输出已落盘：{step.spilledPath}</div>
        )}
      </section>
    </div>
  );
}

/**
 * 单个工具步骤卡片：头部显示状态、类型徽章、摘要、耗时、退出码与落盘标记，
 * 展开后按工具类别渲染专用入参/出参视图，并完整保留原始参数与结果文本。
 */
export function ToolCallCard({
  step,
  open,
  onOpenChange,
  defaultOpen = false,
  className,
}: ToolCallCardProps) {
  const [internalOpen, setInternalOpen] = useState(defaultOpen);
  const [now, setNow] = useState(() => Date.now());
  const expanded = open !== undefined ? open : internalOpen;
  const running = step.status === 'running';

  useEffect(() => {
    if (!running) {
      return;
    }
    setNow(Date.now());
    const timer = window.setInterval(() => setNow(Date.now()), 500);
    return () => window.clearInterval(timer);
  }, [running]);

  const exitStatus = useMemo(
    () => (step.kind === 'shell' ? extractExitStatus(step.resultContent) : {}),
    [step.kind, step.resultContent],
  );
  const summary = useMemo(() => summarizeStep(step), [step]);
  const elapsedMs = running && step.startedAt > 0
    ? Math.max(step.durationMs, now - step.startedAt)
    : step.durationMs;
  const durationLabel = formatDurationLabel(elapsedMs);
  const hasExit = exitStatus.exitCode !== undefined || exitStatus.signal !== undefined;
  const kindLabel = TOOL_KIND_LABELS[step.kind] ?? TOOL_KIND_LABELS.generic ?? 'Tool';

  const toggle = () => {
    const next = !expanded;
    if (open === undefined) {
      setInternalOpen(next);
    }
    onOpenChange?.(next);
  };

  let details: ReactNode;
  switch (step.kind) {
    case 'shell':
      details = <ShellDetails step={step} exitStatus={exitStatus} />;
      break;
    case 'edit':
    case 'write':
      details = <FileMutationDetails step={step} />;
      break;
    case 'read':
    case 'read-image':
      details = <ReadDetails step={step} />;
      break;
    case 'search':
      details = <SearchDetails step={step} />;
      break;
    case 'todo':
      details = <TodoDetails step={step} />;
      break;
    default:
      details = <GenericDetails step={step} />;
      break;
  }

  const classes = [
    'ma-toolcall',
    `ma-toolcall--${step.status}`,
    expanded ? 'ma-toolcall--open' : '',
    className,
  ]
    .filter(Boolean)
    .join(' ');

  return (
    <section className={classes} data-tool={step.toolName} data-kind={step.kind}>
      <button
        type="button"
        className="ma-toolcall__header"
        aria-expanded={expanded}
        onClick={toggle}
      >
        <span className={`ma-toolcall__status-icon ma-toolcall__status-icon--${step.status}`} aria-hidden="true">
          {step.status === 'failed' ? (
            <XCircle size={14} />
          ) : step.status === 'running' ? (
            <span className="ma-toolcall__dot ma-toolcall__dot--running" />
          ) : (
            <CheckCircle2 size={14} />
          )}
        </span>
        <span className="ma-toolcall__name" title={kindLabel + ' · ' + step.toolName}>{step.toolName}</span>
        <span className={`ma-toolcall__summary${running ? ' ma-toolcall__summary--running' : ''}`}>
          {summary === '' ? '（无参数摘要）' : summary}
        </span>
        <span className="ma-toolcall__meta">
          {step.approvalLabel && <span>{step.approvalLabel}</span>}
          {durationLabel !== '' && <span className="ma-toolcall__duration">{durationLabel}</span>}
          {hasExit && (
            <span className={`ma-toolcall__exit ma-toolcall__exit--${isExitFailure(exitStatus) ? 'err' : 'ok'}`}>
              {exitBadgeLabel(exitStatus)}
            </span>
          )}
          {step.spilledPath !== '' && (
            <span className="ma-toolcall__spill-tag" title={step.spilledPath}>已落盘</span>
          )}
          <span className="ma-toolcall__chevron" aria-hidden="true">
            {expanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
          </span>
        </span>
      </button>
      {expanded && (
        <div className="ma-toolcall__body">
          {details}
        </div>
      )}
    </section>
  );
}
