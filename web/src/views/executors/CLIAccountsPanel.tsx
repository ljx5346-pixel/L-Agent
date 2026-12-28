/**
 * 单个 CLI 工具（claude/codex）的登录账号条：紧凑展示已保存账号快照、支持一键切换与保存当前账号。
 */
import { useCallback, useEffect, useState } from 'react';
import { cliAccountsDelete, cliAccountsList, cliAccountsSave, cliAccountsSwitch } from '../../api/client';
import { errorText } from '../../api/parse';
import type { CLIAccountItem } from '../../api/types';
import { Button, Dialog, Plus } from '../../components';

export interface CLIAccountsPanelProps {
  /** 工具标识，取 claude 或 codex。 */
  tool: string;
}

export function CLIAccountsPanel({ tool }: CLIAccountsPanelProps) {
  const [items, setItems] = useState<CLIAccountItem[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState('');
  const [adding, setAdding] = useState(false);
  const [label, setLabel] = useState('');
  const [saving, setSaving] = useState(false);
  const [switchingId, setSwitchingId] = useState('');

  const [pendingDelete, setPendingDelete] = useState<CLIAccountItem | null>(null);
  const [deleting, setDeleting] = useState(false);
  const busy = saving || loading || deleting || switchingId !== '';

  const load = useCallback(async () => {
    setLoading(true);
    setError('');
    try {
      const res = await cliAccountsList({ tool });
      setItems(res.items);
    } catch (err) {
      setError(errorText(err));
    } finally {
      setLoading(false);
    }
  }, [tool]);

  useEffect(() => {
    void load();
  }, [load]);

  async function handleDelete() {
    if (!pendingDelete || busy) return;
    setDeleting(true);
    setError('');
    try {
      await cliAccountsDelete({ id: pendingDelete.id });
      await load();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setPendingDelete(null);
      setDeleting(false);
    }
  }

  const handleSave = useCallback(async () => {
    const trimmed = label.trim();
    if (trimmed === '' || saving) {
      return;
    }
    setSaving(true);
    setError('');
    try {
      await cliAccountsSave({ tool, label: trimmed });
      setLabel('');
      setAdding(false);
      await load();
    } catch (err) {
      setError(errorText(err));
    } finally {
      setSaving(false);
    }
  }, [tool, label, saving, load]);

  const handleSwitch = useCallback(
    async (targetId: string) => {
      if (switchingId !== '') {
        return;
      }
      setSwitchingId(targetId);
      setError('');
      try {
        await cliAccountsSwitch({ tool, targetId });
        await load();
      } catch (err) {
        setError(errorText(err));
      } finally {
        setSwitchingId('');
      }
    },
    [tool, switchingId, load],
  );

  return (
    <div className="ma-cli-accounts">
      <div className="ma-cli-accounts__row">
        <span className="ma-cli-accounts__label">账号</span>
        <div className="ma-cli-accounts__chips">
          {items.map((item) => (
            <span key={item.id} className="ma-cli-accounts__entry">
              <button
                type="button"
                className={item.isActive ? 'ma-cli-accounts__chip ma-cli-accounts__chip--active' : 'ma-cli-accounts__chip'}
                disabled={item.isActive || busy || adding}
                title={item.isActive ? '当前生效账号，切换后可删除' : `切换到 ${item.label}`}
                onClick={() => void handleSwitch(item.id)}
              >
                <span className="ma-cli-accounts__dot" aria-hidden="true" />
                <span>{item.label}</span>
                {item.plan && <span className="ma-cli-accounts__plan">{item.plan}</span>}
                {item.isActive && <span>当前</span>}
                {switchingId === item.id && <span className="ma-cli-accounts__status">切换中…</span>}
              </button>
              {!item.isActive && (
                <button
                  type="button"
                  className="ma-cli-accounts__delete"
                  aria-label={`删除 ${item.label}`}
                  disabled={busy || adding}
                  onClick={() => setPendingDelete(item)}
                >
                  删除
                </button>
              )}
            </span>
          ))}
          {!loading && items.length === 0 && !adding && (
            <span className="ma-cli-accounts__empty">暂无已存账号</span>
          )}
        </div>
        {!adding && (
          <button
            type="button"
            className="ma-cli-accounts__add-btn"
            disabled={busy}
            onClick={() => setAdding(true)}
          >
            <Plus size={12} />
            <span>保存当前账号</span>
          </button>
        )}
      </div>

      {adding && (
        <div className="ma-cli-accounts__form">
          <input
            className="ma-cli-accounts__input"
            aria-label={`新账号标签（${tool}）`}
            placeholder="输入账号备注（如 工作账号）"
            autoFocus
            value={label}
            disabled={saving}
            onChange={(event) => setLabel(event.target.value)}
            onKeyDown={(event) => {
              if (event.key === 'Enter') {
                event.preventDefault();
                void handleSave();
              } else if (event.key === 'Escape') {
                setAdding(false);
                setLabel('');
              }
            }}
          />
          <Button
            size="sm"
            variant="primary"
            loading={saving}
            disabled={label.trim() === ''}
            onClick={() => void handleSave()}
          >
            保存
          </Button>
          <Button
            size="sm"
            variant="secondary"
            disabled={saving}
            onClick={() => {
              setAdding(false);
              setLabel('');
            }}
          >
            取消
          </Button>
        </div>
      )}

      <Dialog
        open={pendingDelete !== null}
        title="删除已保存的账号？"
        confirmLabel={deleting ? '删除中…' : '删除'}
        confirmVariant="danger"
        confirmDisabled={busy}
        onConfirm={() => void handleDelete()}
        onCancel={() => { if (!deleting) setPendingDelete(null); }}
      >
        仅删除 L 中的「{pendingDelete?.label}」及其凭证快照，不会注销 {tool} 账号。此操作无法撤销。
      </Dialog>

      {error !== '' && (
        <p className="ma-cli-accounts__error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

export default CLIAccountsPanel;
