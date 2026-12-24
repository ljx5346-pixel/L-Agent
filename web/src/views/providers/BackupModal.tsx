/**
 * 口令加密备份与恢复弹窗（对照 JetHub BackupPanel）：
 * - 「导出备份」支持全部账号或仅选定供应商账号、可选 PBKDF2 + AES-GCM 口令加密，支持下载 .json 或复制；
 * - 「导入恢复」支持本地 .json 文件或粘贴文本、merge / replace 模式、加密包口令解密与结果明细展示。
 */
import { useCallback, useEffect, useMemo, useRef, useState, type ChangeEvent } from 'react';
import { exportBackup, importBackup } from '../../api/client';
import { asRecord, errorText, parseBackupExport, parseBackupImport, readArray, readBoolean, readString } from '../../api/parse';
import {
  BACKUP_MODE_MERGE,
  BACKUP_MODE_REPLACE,
  type AccountInfo,
  type BackupExportResult,
  type BackupImportResult,
  type BackupMode,
  type ProviderCard,
} from '../../api/types';
import {
  AlertTriangle,
  Button,
  Check,
  Copy,
  Download,
  Input,
  Key,
  Tag,
  Upload,
  X,
} from '../../components';

export interface BackupModalProps {
  open: boolean;
  providers: readonly ProviderCard[];
  accounts: readonly AccountInfo[];
  onClose: () => void;
  onImported: () => void;
}

type BackupTab = 'export' | 'import';
type ExportScope = 'all' | 'provider';

interface InspectedImport {
  validJson: boolean;
  encrypted: boolean;
  accountCount: number | null;
  exportedAt: string;
  format: string;
}

function inspectBackupJson(raw: string): InspectedImport | null {
  const trimmed = raw.trim();
  if (trimmed === '') {
    return null;
  }
  try {
    const parsed: unknown = JSON.parse(trimmed);
    const rec = asRecord(parsed);
    if (!rec) {
      return { validJson: false, encrypted: false, accountCount: null, exportedAt: '', format: '' };
    }
    const encrypted =
      readBoolean(rec.encrypted) === true ||
      (typeof rec.data === 'string' && rec.data.trim() !== '' && rec.payload === undefined);
    const payload = asRecord(rec.payload);
    const payloadAccounts = readArray(payload?.accounts);
    return {
      validJson: true,
      encrypted,
      accountCount: payloadAccounts ? payloadAccounts.length : null,
      exportedAt: readString(rec.exportedAt) ?? readString(payload?.exportedAt) ?? '',
      format: readString(rec.format) ?? '',
    };
  } catch {
    return { validJson: false, encrypted: false, accountCount: null, exportedAt: '', format: '' };
  }
}

async function copyText(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    try {
      await navigator.clipboard.writeText(text);
      return true;
    } catch {
      // 回退到选区复制
    }
  }
  if (typeof document === 'undefined') {
    return false;
  }
  const el = document.createElement('textarea');
  el.value = text;
  el.setAttribute('readonly', 'true');
  el.style.position = 'fixed';
  el.style.opacity = '0';
  el.style.pointerEvents = 'none';
  document.body.appendChild(el);
  el.select();
  let ok = false;
  try {
    ok = document.execCommand('copy');
  } finally {
    document.body.removeChild(el);
  }
  return ok;
}

function downloadJsonFile(filename: string, content: string): void {
  const blob = new Blob([content], { type: 'application/json;charset=utf-8' });
  const url = URL.createObjectURL(blob);
  const anchor = document.createElement('a');
  anchor.href = url;
  anchor.download = filename;
  anchor.style.display = 'none';
  document.body.appendChild(anchor);
  anchor.click();
  document.body.removeChild(anchor);
  window.setTimeout(() => URL.revokeObjectURL(url), 1000);
}

export function BackupModal({ open, providers, accounts, onClose, onImported }: BackupModalProps) {
  const [activeTab, setActiveTab] = useState<BackupTab>('export');

  // 导出状态
  const [scope, setScope] = useState<ExportScope>('all');
  const [selectedProvider, setSelectedProvider] = useState('');
  const [exportPassphrase, setExportPassphrase] = useState('');
  const [exportPassphraseConfirm, setExportPassphraseConfirm] = useState('');
  const [exportBusy, setExportBusy] = useState(false);
  const [exportError, setExportError] = useState('');
  const [exportResult, setExportResult] = useState<BackupExportResult | null>(null);
  const [copied, setCopied] = useState(false);

  // 导入状态
  const [importFileName, setImportFileName] = useState('');
  const [importContent, setImportContent] = useState('');
  const [importMode, setImportMode] = useState<BackupMode>(BACKUP_MODE_MERGE);
  const [importPassphrase, setImportPassphrase] = useState('');
  const [importBusy, setImportBusy] = useState(false);
  const [importError, setImportError] = useState('');
  const [importResult, setImportResult] = useState<BackupImportResult | null>(null);

  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const mountedRef = useRef(true);
  const copyTimerRef = useRef<number | null>(null);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
    };
  }, []);

  const accountCountsByProvider = useMemo(() => {
    const counts = new Map<string, number>();
    for (const acc of accounts) {
      counts.set(acc.provider, (counts.get(acc.provider) ?? 0) + 1);
    }
    return counts;
  }, [accounts]);

  // 弹窗打开时重置敏感输入与状态，并默认选中首个有账号的供应商。
  useEffect(() => {
    if (!open) {
      return;
    }
    const defaultProvider =
      providers.find((card) => (accountCountsByProvider.get(card.provider) ?? 0) > 0)?.provider ??
      providers[0]?.provider ??
      '';
    setActiveTab('export');
    setScope('all');
    setSelectedProvider(defaultProvider);
    setExportPassphrase('');
    setExportPassphraseConfirm('');
    setExportBusy(false);
    setExportError('');
    setExportResult(null);
    setCopied(false);

    setImportFileName('');
    setImportContent('');
    setImportMode(BACKUP_MODE_MERGE);
    setImportPassphrase('');
    setImportBusy(false);
    setImportError('');
    setImportResult(null);
  }, [open, providers, accountCountsByProvider]);

  const busy = exportBusy || importBusy;

  const handleClose = useCallback(() => {
    if (busy) {
      return;
    }
    onClose();
  }, [busy, onClose]);

  useEffect(() => {
    if (!open) {
      return;
    }
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') {
        return;
      }
      event.preventDefault();
      event.stopPropagation();
      handleClose();
    };
    window.addEventListener('keydown', handleKeyDown, true);
    return () => {
      window.removeEventListener('keydown', handleKeyDown, true);
    };
  }, [open, handleClose]);

  const scopedAccounts = useMemo(
    () => (scope === 'all' ? accounts : accounts.filter((acc) => acc.provider === selectedProvider)),
    [accounts, scope, selectedProvider],
  );

  const inspected = useMemo(() => inspectBackupJson(importContent), [importContent]);

  const handleExport = async () => {
    setExportError('');
    if (scope === 'provider' && scopedAccounts.length === 0) {
      setExportError('所选供应商暂无可导出的账号。');
      return;
    }
    const pass = exportPassphrase.trim();
    if (pass !== '' && pass !== exportPassphraseConfirm.trim()) {
      setExportError('两次输入的加密口令不一致，请核对后重试。');
      return;
    }
    setExportBusy(true);
    setExportResult(null);
    setCopied(false);
    try {
      const accountIds = scope === 'all' ? [] : scopedAccounts.map((acc) => acc.id);
      const raw = await exportBackup({ accountIds, passphrase: pass });
      if (!mountedRef.current) {
        return;
      }
      const parsed = parseBackupExport(raw);
      if (!parsed) {
        setExportError('备份导出返回结构与契约不符。');
        return;
      }
      setExportResult(parsed);
    } catch (err) {
      if (mountedRef.current) {
        setExportError(errorText(err));
      }
    } finally {
      if (mountedRef.current) {
        setExportBusy(false);
      }
    }
  };

  const handleCopyExport = () => {
    if (!exportResult) {
      return;
    }
    void copyText(exportResult.content).then((ok) => {
      if (!ok || !mountedRef.current) {
        return;
      }
      setCopied(true);
      if (copyTimerRef.current !== null) {
        window.clearTimeout(copyTimerRef.current);
      }
      copyTimerRef.current = window.setTimeout(() => {
        copyTimerRef.current = null;
        if (mountedRef.current) {
          setCopied(false);
        }
      }, 1800);
    });
  };

  const handleFileChange = (event: ChangeEvent<HTMLInputElement>) => {
    const file = event.target.files?.[0];
    event.target.value = '';
    if (!file) {
      return;
    }
    setImportError('');
    setImportResult(null);
    void file.text().then(
      (text) => {
        if (!mountedRef.current) {
          return;
        }
        setImportFileName(file.name);
        setImportContent(text);
      },
      (err) => {
        if (mountedRef.current) {
          setImportError(`读取文件失败：${errorText(err)}`);
        }
      },
    );
  };

  const handleImport = async () => {
    setImportError('');
    setImportResult(null);
    const content = importContent.trim();
    if (content === '') {
      setImportError('请先选择备份 .json 文件或粘贴备份 JSON 文本。');
      return;
    }
    if (inspected && !inspected.validJson) {
      setImportError('备份内容不是合法的 JSON 格式，请检查后重试。');
      return;
    }
    if (inspected?.encrypted && importPassphrase.trim() === '') {
      setImportError('检测到加密备份包，请输入解密口令。');
      return;
    }
    setImportBusy(true);
    try {
      const raw = await importBackup({
        content,
        passphrase: importPassphrase.trim(),
        mode: importMode,
      });
      if (!mountedRef.current) {
        return;
      }
      const parsed = parseBackupImport(raw);
      if (!parsed) {
        setImportError('备份导入返回结构与契约不符。');
        return;
      }
      setImportResult(parsed);
      onImported();
    } catch (err) {
      if (mountedRef.current) {
        setImportError(errorText(err));
      }
    } finally {
      if (mountedRef.current) {
        setImportBusy(false);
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
          handleClose();
        }
      }}
    >
      <div className="ma-dialog ma-providers__backup-dialog" role="dialog" aria-modal aria-label="加密备份与恢复">
        <header className="ma-dialog__header">
          <h3 className="ma-dialog__title">账号备份与恢复</h3>
          <button type="button" className="ma-dialog__close" aria-label="关闭" disabled={busy} onClick={handleClose}>
            <X size={15} />
          </button>
        </header>

        <div className="ma-dialog__body ma-providers__backup-body">
          <div className="ma-providers__segmented" role="tablist" aria-label="备份与恢复页签">
            <button
              type="button"
              role="tab"
              aria-selected={activeTab === 'export'}
              className={['ma-providers__segmented-btn', activeTab === 'export' ? 'ma-providers__segmented-btn--active' : '']
                .filter(Boolean)
                .join(' ')}
              disabled={busy}
              onClick={() => setActiveTab('export')}
            >
              导出备份
            </button>
            <button
              type="button"
              role="tab"
              aria-selected={activeTab === 'import'}
              className={['ma-providers__segmented-btn', activeTab === 'import' ? 'ma-providers__segmented-btn--active' : '']
                .filter(Boolean)
                .join(' ')}
              disabled={busy}
              onClick={() => setActiveTab('import')}
            >
              导入恢复
            </button>
          </div>

          {activeTab === 'export' && (
            <div className="ma-providers__backup-pane">
              <p className="ma-providers__backup-hint">
                导出账号元数据、凭据、模型黑名单、永久积分锁与聚合配置快照。填写口令将使用 PBKDF2-HMAC-SHA256 + AES-256-GCM 加密。
              </p>

              <div className="ma-providers__backup-section">
                <div className="ma-providers__backup-label">导出范围</div>
                <div className="ma-providers__backup-radios">
                  <label className="ma-providers__check">
                    <input
                      type="radio"
                      name="ma-backup-scope"
                      checked={scope === 'all'}
                      onChange={() => {
                        setScope('all');
                        setExportResult(null);
                        setExportError('');
                      }}
                    />
                    <span>全部账号（{accounts.length} 个）</span>
                  </label>
                  <label className="ma-providers__check">
                    <input
                      type="radio"
                      name="ma-backup-scope"
                      checked={scope === 'provider'}
                      onChange={() => {
                        setScope('provider');
                        setExportResult(null);
                        setExportError('');
                      }}
                    />
                    <span>仅选定供应商账号</span>
                  </label>
                </div>

                {scope === 'provider' && (
                  <div className="ma-providers__backup-provider-pick">
                    <select
                      className="ma-providers__select"
                      aria-label="选择导出供应商"
                      value={selectedProvider}
                      onChange={(event) => {
                        setSelectedProvider(event.target.value);
                        setExportResult(null);
                        setExportError('');
                      }}
                    >
                      {providers.map((card) => {
                        const count = accountCountsByProvider.get(card.provider) ?? 0;
                        return (
                          <option key={card.provider} value={card.provider}>
                            {card.displayName}（{count} 个账号）
                          </option>
                        );
                      })}
                    </select>
                    <span className="ma-providers__balance-dim">
                      将导出 {scopedAccounts.length} 个账号及全量黑名单/配置
                    </span>
                  </div>
                )}
              </div>

              <div className="ma-providers__backup-section">
                <Input
                  type="password"
                  label="加密口令（可选）"
                  placeholder="留空导出明文 JSON；填写则用 PBKDF2 + AES-GCM 加密"
                  value={exportPassphrase}
                  onChange={(event) => {
                    setExportPassphrase(event.target.value);
                    setExportError('');
                  }}
                />
                {exportPassphrase.trim() !== '' && (
                  <Input
                    type="password"
                    label="确认加密口令"
                    placeholder="再次输入口令以防输错"
                    value={exportPassphraseConfirm}
                    onChange={(event) => {
                      setExportPassphraseConfirm(event.target.value);
                      setExportError('');
                    }}
                  />
                )}
              </div>

              {exportError !== '' && (
                <div className="ma-providers__notice ma-providers__notice--err">
                  <AlertTriangle size={14} />
                  <span>{exportError}</span>
                </div>
              )}

              {exportResult !== null && (
                <div className="ma-providers__backup-result">
                  <div className="ma-providers__backup-result-head">
                    <Tag variant={exportResult.encrypted ? 'ok' : 'warn'}>
                      {exportResult.encrypted ? 'AES-GCM 已加密' : '明文 JSON'}
                    </Tag>
                    <code>{exportResult.filename}</code>
                    <span className="ma-providers__balance-dim">共 {exportResult.accounts} 个账号</span>
                  </div>
                  {exportResult.warnings.length > 0 && (
                    <ul className="ma-providers__import-warnings">
                      {exportResult.warnings.map((w, idx) => (
                        <li key={`${idx}-${w}`}>{w}</li>
                      ))}
                    </ul>
                  )}
                  <div className="ma-providers__backup-result-actions">
                    <Button
                      size="sm"
                      variant="primary"
                      icon={<Download size={13} />}
                      onClick={() => downloadJsonFile(exportResult.filename, exportResult.content)}
                    >
                      下载 .json 文件
                    </Button>
                    <Button
                      size="sm"
                      variant="secondary"
                      icon={copied ? <Check size={13} /> : <Copy size={13} />}
                      onClick={handleCopyExport}
                    >
                      {copied ? '已复制' : '复制 JSON'}
                    </Button>
                  </div>
                </div>
              )}
            </div>
          )}

          {activeTab === 'import' && (
            <div className="ma-providers__backup-pane">
              <div className="ma-providers__backup-file-row">
                <input
                  ref={fileInputRef}
                  type="file"
                  accept=".json,application/json"
                  className="ma-providers__hidden-input"
                  onChange={handleFileChange}
                />
                <Button
                  size="sm"
                  variant="secondary"
                  icon={<Upload size={13} />}
                  disabled={busy}
                  onClick={() => fileInputRef.current?.click()}
                >
                  选择本地 .json 文件
                </Button>
                {importFileName !== '' && <code className="ma-providers__account-id">{importFileName}</code>}
                {inspected !== null && (
                  <Tag variant={!inspected.validJson ? 'err' : inspected.encrypted ? 'accent' : 'neutral'}>
                    {!inspected.validJson
                      ? 'JSON 格式无效'
                      : inspected.encrypted
                        ? '已加密备份包'
                        : inspected.accountCount !== null
                          ? `明文备份 · ${inspected.accountCount} 个账号`
                          : '明文 JSON'}
                  </Tag>
                )}
              </div>

              <textarea
                className="ma-providers__backup-textarea"
                aria-label="备份 JSON 内容"
                placeholder="请选择本地 .json 备份文件，或直接在此粘贴备份 JSON 文本…"
                rows={6}
                value={importContent}
                onChange={(event) => {
                  setImportContent(event.target.value);
                  setImportError('');
                  setImportResult(null);
                }}
              />

              <div className="ma-providers__backup-section">
                <div className="ma-providers__backup-label">恢复模式</div>
                <div className="ma-providers__backup-radios">
                  <label className="ma-providers__check">
                    <input
                      type="radio"
                      name="ma-backup-mode"
                      checked={importMode === BACKUP_MODE_MERGE}
                      onChange={() => setImportMode(BACKUP_MODE_MERGE)}
                    />
                    <span>合并去重（merge）：按供应商 + 账号去重，仅追加新账号，不覆盖现有账号</span>
                  </label>
                  <label className="ma-providers__check">
                    <input
                      type="radio"
                      name="ma-backup-mode"
                      checked={importMode === BACKUP_MODE_REPLACE}
                      onChange={() => setImportMode(BACKUP_MODE_REPLACE)}
                    />
                    <span>覆盖恢复（replace）：整体覆盖账号、凭据、模型黑名单、永久锁与聚合配置</span>
                  </label>
                </div>
                {importMode === BACKUP_MODE_REPLACE && (
                  <div className="ma-providers__notice ma-providers__notice--warn">
                    <AlertTriangle size={14} />
                    <span>覆盖模式将替换当前已有的渠道账号与关联配置且不可撤销，请确认备份来源可信。</span>
                  </div>
                )}
              </div>

              {inspected?.encrypted && (
                <div className="ma-providers__backup-section">
                  <div className="ma-providers__notice ma-providers__notice--accent">
                    <Key size={14} />
                    <span>检测到口令加密备份包，请输入导出时设置的解密口令。</span>
                  </div>
                  <Input
                    type="password"
                    label="解密口令"
                    placeholder="输入备份解密口令"
                    value={importPassphrase}
                    onChange={(event) => {
                      setImportPassphrase(event.target.value);
                      setImportError('');
                    }}
                  />
                </div>
              )}

              {importError !== '' && (
                <div className="ma-providers__notice ma-providers__notice--err">
                  <AlertTriangle size={14} />
                  <span>{importError}</span>
                </div>
              )}

              {importResult !== null && (
                <div className="ma-providers__backup-result">
                  <div className="ma-providers__import-stats">
                    <span>模式：{importResult.mode === BACKUP_MODE_MERGE ? '合并去重' : '覆盖恢复'}</span>
                    <span>新增 {importResult.imported}</span>
                    <span>更新 {importResult.updated}</span>
                    <span>跳过 {importResult.skipped}</span>
                    <span>凭据 {importResult.credentials}</span>
                  </div>
                  {(importResult.expired > 0 || importResult.missingCredentials > 0) && (
                    <div className="ma-providers__notice ma-providers__notice--warn">
                      <AlertTriangle size={14} />
                      <span>
                        {importResult.expired > 0 ? `${importResult.expired} 个账号凭据已过期` : ''}
                        {importResult.expired > 0 && importResult.missingCredentials > 0 ? '；' : ''}
                        {importResult.missingCredentials > 0 ? `${importResult.missingCredentials} 个账号缺少凭据（需重新登录）` : ''}
                      </span>
                    </div>
                  )}
                  {importResult.warnings.length > 0 && (
                    <ul className="ma-providers__import-warnings">
                      {importResult.warnings.map((w, idx) => (
                        <li key={`${idx}-${w}`}>{w}</li>
                      ))}
                    </ul>
                  )}
                </div>
              )}
            </div>
          )}
        </div>

        <footer className="ma-dialog__footer">
          <Button variant="secondary" disabled={busy} onClick={handleClose}>
            关闭
          </Button>
          {activeTab === 'export' ? (
            <Button
              variant="primary"
              loading={exportBusy}
              disabled={scope === 'provider' && scopedAccounts.length === 0}
              onClick={() => void handleExport()}
            >
              生成备份
            </Button>
          ) : (
            <Button
              variant="primary"
              loading={importBusy}
              disabled={importContent.trim() === ''}
              onClick={() => void handleImport()}
            >
              导入恢复
            </Button>
          )}
        </footer>
      </div>
    </div>
  );
}
