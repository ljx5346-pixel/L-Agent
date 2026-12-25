/**
 * 单个 CLI 工具（claude/codex）的登录账号条：紧凑展示已保存账号快照、支持一键切换与另存当前登录。
 */
import { useCallback, useEffect, useState } from 'react';
import { cliAccountsList, cliAccountsSave, cliAccountsSwitch } from '../../api/client';
import { errorText } from '../../api/parse';
import type { CLIAccountItem } from '../../api/types';
import { Button, Plus } from '../../components';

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
            <button
              key={item.id}
              type="button"
              className={[
                'ma-cli-accounts__chip',
                item.isActive ? 'ma-cli-accounts__chip--active' : '',
              ]
                .filter(Boolean)
                .join(' ')}
              disabled={item.isActive || switchingId !== ''}
              title={item.isActive ? '当前生效账号' : `切换到 ${item.label}`}
              onClick={() => void handleSwitch(item.id)}
            >
              <span className="ma-cli-accounts__dot" aria-hidden="true" />
              <span>{item.label}</span>
              {switchingId === item.id && <span className="ma-cli-accounts__status">切换中…</span>}
            </button>
          ))}
          {!loading && items.length === 0 && !adding && (
            <span className="ma-cli-accounts__empty">暂无已存账号</span>
          )}
        </div>
        {!adding && (
          <button
            type="button"
            className="ma-cli-accounts__add-btn"
            onClick={() => setAdding(true)}
          >
            <Plus size={12} />
            <span>另存当前登录</span>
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

      {error !== '' && (
        <p className="ma-cli-accounts__error" role="alert">
          {error}
        </p>
      )}
    </div>
  );
}

export default CLIAccountsPanel;
