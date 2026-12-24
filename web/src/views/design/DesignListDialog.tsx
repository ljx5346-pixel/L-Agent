/**
 * 本地设计稿列表弹层：列出当前工作区的全部稿件，支持按 design.create 新建当前项目设计稿。
 * 列表严格限定当前工作区，切换项目时清空旧态并丢弃过期响应；未选目录时给出明确引导，不隐式建独立稿。
 */
import { useCallback, useEffect, useRef, useState, type FormEvent } from 'react';
import {
  designCreate,
  designErrorText,
  designList,
  type DesignAdaptMode,
  type DesignFramework,
  type DesignSummary,
} from '../../api/design';
import { Button, ChevronRight, Design, FolderOpen, Input, Loader2, Plus, RefreshCw, Tag, X, XCircle } from '../../components';
import './DesignView.css';

export interface DesignListDialogProps {
  open: boolean;
  /** 当前工作区真实根路径；空串时仅提示打开工作目录，不允许隐式建独立稿。 */
  workspacePath: string;
  /** 选择或新建稿件后由 App 打开/聚焦右侧预览标签。 */
  onOpen: (design: DesignSummary) => void;
  onClose: () => void;
}

function frameworkLabel(framework: string): string {
  switch (framework) {
    case 'react':
      return 'React';
    case 'vue':
      return 'Vue';
    case 'html':
      return 'HTML';
    default:
      return framework;
  }
}

function formatTime(ms: number): string {
  if (!Number.isFinite(ms) || ms <= 0) {
    return '';
  }
  try {
    return new Date(ms).toLocaleString('zh-CN', { hour12: false });
  } catch {
    return '';
  }
}

function languageChoicesFor(framework: DesignFramework): readonly { value: string; label: string }[] {
  switch (framework) {
    case 'react':
      return [
        { value: '', label: '默认（TSX）' },
        { value: 'tsx', label: 'TSX' },
        { value: 'jsx', label: 'JSX' },
      ];
    case 'vue':
      return [
        { value: '', label: '默认（TS）' },
        { value: 'ts', label: 'TypeScript' },
        { value: 'js', label: 'JavaScript' },
      ];
    case 'html':
      return [{ value: 'html', label: 'HTML' }];
  }
}

export function DesignListDialog({ open, workspacePath, onOpen, onClose }: DesignListDialogProps) {
  const [items, setItems] = useState<DesignSummary[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');

  const [createOpen, setCreateOpen] = useState(false);
  const [name, setName] = useState('');
  const [framework, setFramework] = useState<DesignFramework>('react');
  const [language, setLanguage] = useState('');
  const [adaptMode, setAdaptMode] = useState<DesignAdaptMode>('standalone');
  const [creating, setCreating] = useState(false);
  const [createError, setCreateError] = useState('');

  const mountedRef = useRef(true);
  const workspaceRef = useRef(workspacePath);
  const listSeqRef = useRef(0);
  const createSeqRef = useRef(0);
  workspaceRef.current = workspacePath;

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  const hasWorkspace = workspacePath.trim() !== '';

  const load = useCallback(async () => {
    const workspace = workspaceRef.current.trim();
    const seq = ++listSeqRef.current;
    if (workspace === '') {
      setItems([]);
      setLoading(false);
      setError('');
      return;
    }
    setLoading(true);
    setError('');
    try {
      const list = await designList({ workspacePath: workspace });
      if (!mountedRef.current || seq !== listSeqRef.current || workspaceRef.current.trim() !== workspace) {
        return;
      }
      setItems(list);
    } catch (err) {
      if (!mountedRef.current || seq !== listSeqRef.current || workspaceRef.current.trim() !== workspace) {
        return;
      }
      setError(designErrorText(err));
    } finally {
      if (mountedRef.current && seq === listSeqRef.current && workspaceRef.current.trim() === workspace) {
        setLoading(false);
      }
    }
  }, []);

  useEffect(() => {
    // 切换目录或关闭弹窗时立即隔离旧列表并失效在途请求。
    listSeqRef.current += 1;
    createSeqRef.current += 1;
    setItems([]);
    setError('');
    setLoading(false);
    setCreateOpen(false);
    setCreateError('');
    setCreating(false);
    if (!open || workspacePath.trim() === '') {
      return;
    }
    void load();
  }, [open, workspacePath, load]);

  useEffect(() => {
    if (!open) {
      return;
    }
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === 'Escape') {
        event.preventDefault();
        event.stopPropagation();
        onClose();
      }
    };
    window.addEventListener('keydown', onKeyDown, true);
    return () => window.removeEventListener('keydown', onKeyDown, true);
  }, [open, onClose]);

  const handleFrameworkChange = (next: DesignFramework) => {
    setFramework(next);
    setLanguage(next === 'html' ? 'html' : '');
  };

  const handleCreate = async (event?: FormEvent) => {
    event?.preventDefault();
    const workspace = workspaceRef.current.trim();
    if (workspace === '' || creating) {
      return;
    }
    const seq = ++createSeqRef.current;
    setCreating(true);
    setCreateError('');
    try {
      const detail = await designCreate({
        workspacePath: workspace,
        name: name.trim(),
        framework,
        language,
        adaptMode,
      });
      if (!mountedRef.current || seq !== createSeqRef.current || workspaceRef.current.trim() !== workspace) {
        return;
      }
      const created: DesignSummary = {
        id: detail.id,
        name: detail.name,
        workspacePath: detail.workspacePath,
        dir: detail.dir,
        entry: detail.entry,
        revision: detail.revision,
        artifactGeneration: detail.artifactGeneration,
        framework: detail.framework,
        language: detail.language,
        adaptMode: detail.adaptMode,
        updatedAt: detail.updatedAt,
      };
      setItems((prev) => [created, ...prev.filter((item) => item.id !== created.id)]);
      setName('');
      setCreateOpen(false);
      setCreateError('');
      onOpen(created);
    } catch (err) {
      if (!mountedRef.current || seq !== createSeqRef.current || workspaceRef.current.trim() !== workspace) {
        return;
      }
      setCreateError(designErrorText(err));
    } finally {
      if (mountedRef.current && seq === createSeqRef.current && workspaceRef.current.trim() === workspace) {
        setCreating(false);
      }
    }
  };

  if (!open) {
    return null;
  }

  return (
    <div
      className="ma-scrim"
      role="presentation"
      onClick={(event) => {
        if (event.target === event.currentTarget) {
          onClose();
        }
      }}
    >
      <div className="ma-overlay" role="dialog" aria-modal aria-label="本地设计稿">
        <header className="ma-overlay__header">
          <span className="ma-overlay__title-wrap">
            <Design size={15} className="ma-overlay__title-icon" />
            <h3 className="ma-overlay__title">本地设计稿</h3>
          </span>
          <button type="button" className="ma-overlay__close" aria-label="关闭" onClick={onClose}>
            <X size={15} />
          </button>
        </header>
        <div className="ma-overlay__body">
          <div className="ma-design__list-toolbar">
            <FolderOpen size={15} aria-hidden="true" />
            <span className="ma-design__title" title={workspacePath}>
              {hasWorkspace ? workspacePath : '尚未打开工作目录'}
            </span>
            <Button
              size="sm"
              variant={createOpen ? 'secondary' : 'primary'}
              icon={<Plus size={13} />}
              disabled={!hasWorkspace || creating}
              onClick={() => {
                setCreateError('');
                setCreateOpen((prev) => !prev);
              }}
            >
              {createOpen ? '收起新建' : '新建设计稿'}
            </Button>
            <Button
              size="sm"
              variant="secondary"
              icon={<RefreshCw size={13} />}
              loading={loading}
              disabled={!hasWorkspace}
              onClick={() => void load()}
            >
              刷新
            </Button>
          </div>

          {hasWorkspace && createOpen && (
            <form className="ma-design__create-form" onSubmit={(event) => void handleCreate(event)}>
              <div className="ma-design__create-row">
                <Input
                  label="名称"
                  value={name}
                  placeholder="留空按框架自动命名"
                  disabled={creating}
                  onChange={(event) => setName(event.target.value)}
                />
              </div>
              <div className="ma-design__create-grid">
                <label className="ma-design__field">
                  <span className="ma-design__field-label">框架</span>
                  <select
                    className="ma-design__select"
                    aria-label="设计稿框架"
                    value={framework}
                    disabled={creating}
                    onChange={(event) => handleFrameworkChange(event.target.value as DesignFramework)}
                  >
                    <option value="react">React</option>
                    <option value="vue">Vue</option>
                    <option value="html">HTML</option>
                  </select>
                </label>
                <label className="ma-design__field">
                  <span className="ma-design__field-label">语言</span>
                  <select
                    className="ma-design__select"
                    aria-label="设计稿语言"
                    value={language}
                    disabled={creating}
                    onChange={(event) => setLanguage(event.target.value)}
                  >
                    {languageChoicesFor(framework).map((choice) => (
                      <option key={choice.value} value={choice.value}>
                        {choice.label}
                      </option>
                    ))}
                  </select>
                </label>
                <label className="ma-design__field">
                  <span className="ma-design__field-label">模式</span>
                  <select
                    className="ma-design__select"
                    aria-label="适配模式"
                    value={adaptMode}
                    disabled={creating}
                    onChange={(event) => setAdaptMode(event.target.value as DesignAdaptMode)}
                  >
                    <option value="standalone">独立稿</option>
                    <option value="project">项目适配</option>
                  </select>
                </label>
              </div>
              {createError !== '' && (
                <div className="ma-design__notice" role="alert">
                  新建设计稿失败：{createError}
                </div>
              )}
              <div className="ma-design__create-actions">
                <Button
                  size="sm"
                  variant="secondary"
                  disabled={creating}
                  onClick={() => {
                    setCreateError('');
                    setCreateOpen(false);
                  }}
                >
                  取消
                </Button>
                <Button size="sm" type="submit" variant="primary" loading={creating}>
                  {createError !== '' ? '重试创建' : '创建并打开'}
                </Button>
              </div>
            </form>
          )}

          {error !== '' && (
            <div className="ma-design__notice ma-design__notice--row" role="alert">
              <span>读取本地设计稿失败：{error}</span>
              <Button size="sm" variant="secondary" icon={<RefreshCw size={12} />} onClick={() => void load()}>
                重试
              </Button>
            </div>
          )}

          <div className="ma-design__list" role="listbox" aria-label="设计稿列表">
            {!hasWorkspace && (
              <div className="ma-design__state">
                <FolderOpen size={18} />
                <span className="ma-design__state-title">请先打开工作目录</span>
                <span className="ma-design__state-message">
                  本地设计稿按项目工作目录隔离保存，选择项目后即可查看或新建当前项目的设计稿。
                </span>
              </div>
            )}
            {hasWorkspace && loading && items.length === 0 && (
              <div className="ma-design__state" role="status">
                <Loader2 size={18} />
                <span>正在读取本地设计稿…</span>
              </div>
            )}
            {hasWorkspace && !loading && error === '' && items.length === 0 && (
              <div className="ma-design__state">
                <XCircle size={18} />
                <span>当前工作区还没有设计稿</span>
                {!createOpen && (
                  <Button
                    size="sm"
                    variant="secondary"
                    icon={<Plus size={13} />}
                    onClick={() => {
                      setCreateError('');
                      setCreateOpen(true);
                    }}
                  >
                    新建设计稿
                  </Button>
                )}
              </div>
            )}
            {items.map((item) => (
              <button
                key={item.id}
                type="button"
                className="ma-design__list-row"
                role="option"
                aria-selected={false}
                onClick={() => onOpen(item)}
              >
                <span className="ma-design__list-name" title={item.name || item.id}>{item.name || item.id}</span>
                <span className="ma-design__list-sub">
                  <Tag variant="neutral">{frameworkLabel(item.framework)}</Tag>
                  <span>修订 {item.revision}</span>
                  {item.updatedAt > 0 && <span>更新于 {formatTime(item.updatedAt)}</span>}
                </span>
                <ChevronRight size={16} aria-hidden="true" />
              </button>
            ))}
          </div>
        </div>
      </div>
    </div>
  );
}

export default DesignListDialog;
