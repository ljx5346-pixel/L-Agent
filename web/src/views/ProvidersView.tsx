/**
 * 渠道中心桌面界面：总览指标、6 家供应商与账号、聚合路由、用量看板与续期活动日志。
 * 聚合面板直接使用服务端归并后的目录，网关关闭时也能管理候选。
 */
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from 'react';
import {
  cancelAccountLogin,
  claimOnboarding,
  clearAggregateMerges,
  clearAggregateRejected,
  deleteAccount,
  getAggregate,
  getLedgerSummary,
  getProvidersSettings,
  getGatewayStatus,
  listRefreshLogs,
  overview,
  previewMigrate,
  probeAccount,
  providersCheckin,
  providersCheckinAll,
  refreshAccount,
  refreshAllProviders,
  rejectNonExpiringAggregate,
  reorderAccounts,
  resetAccount,
  retestAccount,
  runMigrate,
  setAccountEnabled,
  setAccountProxy,
  setAggregateMerge,
  setPermanentLock,
  setProviderEnabled,
  setProviderOrder,
  setProvidersSettings,
  startAccountLogin,
  testAccount,
  updateAggregate,
} from '../api/client';
import {
  asRecord,
  errorText,
  parseAccountResetResult,
  parseAccountRetestResult,
  parseAccountTestResult,
  parseAggregateRejectNonExpiringResult,
  parseAggregateRejectionsResult,
  parseAggregateResult,
  parseAggregateTablesResult,
  parseLedgerCommEvent,
  parseLedgerSummary,
  parseLedgerUpdatedEvent,
  parseLoginStepEvent,
  parseMigratePreview,
  parseMigrateRun,
  parseOnboardingClaimResult,
  parsePermanentLockResult,
  parseProvidersChangedEvent,
  parseProvidersOverview,
  parseProvidersSettings,
  parseRefreshLogEvent,
  parseRefreshLogs,
  parseGatewayStatusResult,
  readNumber,
} from '../api/parse';
import {
  ACCOUNT_STATUS_DISABLED,
  ACCOUNT_STATUS_EXPIRED,
  ACCOUNT_STATUS_INVALID,
  ACCOUNT_STATUS_OK,
  ACCOUNT_STATUS_REFRESHING,
  AGGREGATE_ORDER_EXPIRY,
  AGGREGATE_ORDER_MANUAL,
  LEDGER_RANGE_30D,
  LEDGER_RANGE_7D,
  LEDGER_RANGE_ALL,
  LEDGER_RANGE_TODAY,
  PROVIDER_BUDDY,
  PROVIDER_CODEARTS,
  PROVIDER_IDS,
  PROVIDER_QWENWORK,
  PROVIDER_RACCOON,
  PROVIDER_TRAE,
  PROVIDER_WORKBUDDY,
  REFRESH_ACTION_LOGIN,
  REFRESH_ACTION_MIGRATE,
  REFRESH_ACTION_PROBE,
  REFRESH_ACTION_REFRESH,
  REFRESH_ACTION_SWITCH,
  REFRESH_STATUS_FAILED,
  REFRESH_STATUS_OK,
  REFRESH_STATUS_SKIPPED,
  TOPIC_LEDGER_COMM,
  TOPIC_LEDGER_UPDATED,
  TOPIC_PROVIDER_LOGIN,
  TOPIC_PROVIDERS_CHANGED,
  TOPIC_REFRESH_LOG,
  type AccountInfo,
  type AccountTestResult,
  type AggregateUpdateParams,
  type AggregateCatalogItem,
  type CommEntryInfo,
  type JsonValue,
  type LedgerRange,
  type LedgerSummaryResult,
  type LedgerUsageSummary,
  type LoginStepEvent,
  type MigratePreviewResult,
  type MigrateRunResult,
  type ProviderCard,
  type ProviderCheckinItem,
  type ProviderQuotaSummary,
  type ProvidersCheckinResult,
  type ProvidersOverviewResult,
  type ProvidersSettingsResult,
  type RefreshLogItem,
} from '../api/types';
import {
  Activity,
  AlertTriangle,
  Button,
  Check,
  ChevronDown,
  ChevronRight,
  Clock,
  Copy,
  Cpu,
  Dialog,
  Download,
  ExternalLink,
  Gift,
  Globe,
  Input,
  Key,
  Layers,
  Loader2,
  Lock,
  Plug,
  Plus,
  RefreshCw,
  Search,
  StatusGlyph,
  Table,
  Tag,
  Terminal,
  Trash2,
  Unlock,
  X,
  Zap,
  type StatusKind,
  type TableColumn,
  type TagVariant,
} from '../components';
import { BackupModal } from './providers/BackupModal';
import { BalanceOverviewTab } from './providers/BalanceOverviewTab';
import { CommStreamTab } from './providers/CommStreamTab';
import { CreditBalanceChips } from './providers/CreditBalanceChips';
import { formatUnitSuffix, readAccountQuota } from './providers/quota';
import { DailyHeatmapTab } from './providers/DailyHeatmapTab';
import { GatewayModal } from './providers/GatewayModal';
import { ModelManagerModal } from './providers/ModelManagerModal';
import { OfficialEndpointsTab } from './providers/OfficialEndpointsTab';
import { AggregatePanel, type CandidateToggleAction } from './providers/AggregatePanel';
import { TaskCenterTab } from './providers/TaskCenterTab';
import { useWidePane } from './useWidePane';
import { totalTokens } from './providers/ledgerUsage';
import { InfoTip } from '../components/InfoTip';
import './ProvidersView.css';

type Tone = TagVariant;
type TabKey = 'providers' | 'aggregate' | 'usage' | 'logs' | 'official' | 'balances';
type UsageSubTab = 'tasks' | 'comm' | 'summary' | 'heatmap';
type UsageGroup = 'provider' | 'model' | 'task';
type LoginOutcome = 'running' | 'done' | 'error' | 'cancelled';

/** 续期终态与风控锁定态由渠道核心写入账号表，internal/api 的账号状态枚举未声明这两个取值。 */
const ACCOUNT_STATUS_REAUTH_REQUIRED = 'reauth_required';
const ACCOUNT_STATUS_LOCKED = 'locked';

/** 迁移导入的标记行使用伪渠道标识写入活动日志表。 */
const MIGRATE_PROVIDER = 'migrate';

const PROVIDER_COUNT = PROVIDER_IDS.length;
const LOG_PAGE_SIZE = 100;
const LOG_MAX_ITEMS = 500;

const TABS: readonly { key: TabKey; label: string }[] = [
  { key: 'providers', label: '供应商与账号' },
  { key: 'official', label: '官方 API' },
  { key: 'balances', label: '余量' },
  { key: 'aggregate', label: '聚合路由' },
  { key: 'usage', label: '用量看板' },
];

const RANGE_ITEMS: readonly { key: LedgerRange; label: string }[] = [
  { key: LEDGER_RANGE_TODAY, label: '今日' },
  { key: LEDGER_RANGE_7D, label: '近 7 天' },
  { key: LEDGER_RANGE_30D, label: '近 30 天' },
  { key: LEDGER_RANGE_ALL, label: '全部' },
];

const USAGE_GROUPS: readonly { key: UsageGroup; label: string }[] = [
  { key: 'provider', label: '按供应商' },
  { key: 'model', label: '按模型' },
  { key: 'task', label: '按任务' },
];

const USAGE_SUB_TABS: readonly { key: UsageSubTab; label: string }[] = [
  { key: 'comm', label: '按通信' },
  { key: 'tasks', label: '按任务' },
  { key: 'summary', label: '汇总' },
  { key: 'heatmap', label: '90 天热力图' },
];

const LOG_STATUS_ITEMS: readonly { value: string; label: string }[] = [
  { value: '', label: '全部状态' },
  { value: REFRESH_STATUS_OK, label: '成功' },
  { value: REFRESH_STATUS_FAILED, label: '失败' },
  { value: REFRESH_STATUS_SKIPPED, label: '跳过' },
];

type FlagTable = Record<string, Record<string, Record<string, boolean>>>;
type OrderTable = Record<string, string[]>;

type MergeTable = Record<string, Record<string, string>>;

interface AggregateDraft {
  orderMode: string;
  merges: MergeTable;
  allowed: FlagTable;
  rejections: FlagTable;
  order: OrderTable;
}

interface Notice {
  tone: Tone;
  text: string;
}

interface LoginState {
  loginId: string;
  provider: string;
  accountId: string;
  steps: LoginStepEvent[];
}

interface ImportState {
  open: boolean;
  loading: boolean;
  running: boolean;
  preview: MigratePreviewResult | null;
  result: MigrateRunResult | null;
  error: string;
}

interface UsageRow {
  key: string;
  label: string;
  sub: string;
  usage: LedgerUsageSummary;
}

interface UsageState {
  loaded: boolean;
  loading: boolean;
  error: string;
  range: LedgerRange;
  group: UsageGroup;
  summary: LedgerSummaryResult | null;
}

interface LogsState {
  loaded: boolean;
  loading: boolean;
  loadingMore: boolean;
  error: string;
  items: RefreshLogItem[];
  provider: string;
  status: string;
  expandedId: number | null;
}

interface CheckinState {
  open: boolean;
  running: boolean;
  title: string;
  result: ProvidersCheckinResult | null;
  error: string;
}

interface AccountIssue {
  label: string;
  tone: Tone;
  what: string;
  fix: string;
}

function pad2(value: number): string {
  return String(value).padStart(2, '0');
}

function formatDateTime(ms: number): string {
  if (ms <= 0) {
    return '—';
  }
  const d = new Date(ms);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())} ${pad2(d.getHours())}:${pad2(d.getMinutes())}`;
}

/** 账本日期按本机时区记账，与 store.DayString 的口径一致。 */
function todayKey(ms: number): string {
  const d = new Date(ms);
  return `${d.getFullYear()}-${pad2(d.getMonth() + 1)}-${pad2(d.getDate())}`;
}

function formatTokens(value: number): string {
  if (!Number.isFinite(value)) {
    return '0';
  }
  const abs = Math.abs(value);
  if (abs >= 1_000_000) {
    return `${(value / 1_000_000).toFixed(1)}M`;
  }
  if (abs >= 1_000) {
    return `${(value / 1_000).toFixed(1)}K`;
  }
  return String(Math.round(value));
}

function formatCount(value: number): string {
  if (!Number.isFinite(value)) {
    return '0';
  }
  return value.toLocaleString('zh-CN', { maximumFractionDigits: 2 });
}

function formatRelative(ms: number, now: number): string {
  if (ms <= 0) {
    return '从未';
  }
  const diff = now - ms;
  if (diff < 0) {
    return formatDateTime(ms);
  }
  const minutes = Math.floor(diff / 60_000);
  if (minutes < 1) {
    return '刚刚';
  }
  if (minutes < 60) {
    return `${minutes} 分钟前`;
  }
  const hours = Math.floor(minutes / 60);
  if (hours < 24) {
    return `${hours} 小时前`;
  }
  const days = Math.floor(hours / 24);
  if (days < 30) {
    return `${days} 天前`;
  }
  return formatDateTime(ms);
}

function formatDuration(ms: number): string {
  const total = Math.max(0, Math.floor(ms / 1000));
  const days = Math.floor(total / 86400);
  const hours = Math.floor((total % 86400) / 3600);
  const minutes = Math.floor((total % 3600) / 60);
  if (days > 0) {
    return hours > 0 ? `${days} 天 ${hours} 小时` : `${days} 天`;
  }
  if (hours > 0) {
    return minutes > 0 ? `${hours} 小时 ${minutes} 分` : `${hours} 小时`;
  }
  if (minutes > 0) {
    return `${minutes} 分钟`;
  }
  return '不到 1 分钟';
}

function maskNickname(nickname: string): string {
  const chars = [...nickname.trim()];
  const first = chars[0];
  if (first === undefined) {
    return '未命名账号';
  }
  const last = chars[chars.length - 1] ?? first;
  if (chars.length <= 2) {
    return `${first}*`;
  }
  return `${first}${'*'.repeat(Math.min(3, chars.length - 2))}${last}`;
}

function maskAccountId(id: string): string {
  return id.length <= 8 ? id : `…${id.slice(-8)}`;
}

function formatAmount(value: number): string {
  return value.toLocaleString('zh-CN', { maximumFractionDigits: 2 });
}

/** 签到汇总按单位分组，单位名直接取各渠道返回的额度口径，不做跨单位折算。 */
function checkinTotalsText(totals: Record<string, number>): string {
  const entries = Object.entries(totals).filter(([, amount]) => amount > 0);
  if (entries.length === 0) {
    return '本次未获得新额度';
  }
  return entries.map(([unit, amount]) => `${formatAmount(amount)} ${unit}`).join(' · ');
}

function checkinItemText(item: ProviderCheckinItem): string {
  if (item.error !== undefined && item.error !== '') {
    return `失败：${item.error}`;
  }
  if (item.claimed) {
    const unit = item.unit === '' ? '' : ` ${item.unit}`;
    return `签到成功，获得 ${formatAmount(item.amount)}${unit}${item.message === '' ? '' : `（${item.message}）`}`;
  }
  if (item.alreadyClaimed) {
    return `今日已签到${item.message === '' ? '' : `（${item.message}）`}`;
  }
  return item.message === '' ? '未获得额度' : item.message;
}

function checkinItemTone(item: ProviderCheckinItem): Tone {
  if (item.error !== undefined && item.error !== '') {
    return 'err';
  }
  return item.claimed ? 'ok' : 'neutral';
}

/** 限流快照同时兼容扁平对象与 { modelRateLimits } 嵌套形态，与账号池解析口径一致。 */
function readRateLimits(value: JsonValue | null): { model: string; resetAt: number }[] {
  const rec = asRecord(value);
  if (!rec) {
    return [];
  }
  const source = asRecord(rec.modelRateLimits) ?? rec;
  const out: { model: string; resetAt: number }[] = [];
  for (const [model, raw] of Object.entries(source)) {
    const ts = readNumber(raw);
    if (model.trim() !== '' && ts !== undefined && ts > 0) {
      out.push({ model, resetAt: ts });
    }
  }
  out.sort((a, b) => a.resetAt - b.resetAt);
  return out;
}

/** 根据拖拽指针的纵向位置决定插入到目标前还是目标后。 */
function dropPositionFromPointer(clientY: number, rect: DOMRect | undefined): 'before' | 'after' {
  if (!rect || !rect.height) {
    return 'before';
  }
  return clientY > rect.top + rect.height / 2 ? 'after' : 'before';
}

/** 计算把 sourceId 移到 targetId 前/后的新顺序；无需变更时返回 null。 */
function orderAfterDrop(
  ids: readonly string[],
  sourceId: string,
  targetId: string,
  position: 'before' | 'after',
): string[] | null {
  const from = ids.indexOf(sourceId);
  const to = ids.indexOf(targetId);
  if (from === -1 || to === -1 || from === to) {
    return null;
  }
  const next = [...ids];
  next.splice(from, 1);
  const targetIndex = next.indexOf(targetId);
  next.splice(position === 'after' ? targetIndex + 1 : targetIndex, 0, sourceId);
  return next;
}

/** 渠道卡片上的额度汇总已是契约类型，无需再经 JSON 收窄。 */
function readCardQuota(quota: ProviderQuotaSummary): ProviderQuotaSummary | null {
  return quota.unknown || quota.total > 0 || quota.remaining > 0 || quota.unit !== '' ? quota : null;
}

function quotaSummaryText(quota: ProviderQuotaSummary | null): string {
  if (quota === null) {
    return '暂无额度快照';
  }
  if (quota.unknown) {
    return '渠道未提供额度';
  }
  const unit = formatUnitSuffix(quota.unit);
  if (quota.total > 0) {
    return `剩余 ${formatAmount(quota.remaining)} / ${formatAmount(quota.total)}${unit}`;
  }
  return `剩余 ${formatAmount(quota.remaining)}${unit}`;
}

function isRateLimited(account: AccountInfo, now: number): boolean {
  return readRateLimits(account.rateLimits).some((limit) => limit.resetAt > now);
}

function needsAttention(account: AccountInfo): boolean {
  return (
    account.status === ACCOUNT_STATUS_EXPIRED ||
    account.status === ACCOUNT_STATUS_INVALID ||
    account.status === ACCOUNT_STATUS_REAUTH_REQUIRED ||
    account.status === ACCOUNT_STATUS_LOCKED
  );
}

function accountIssue(account: AccountInfo, now: number): AccountIssue {
  if (!account.enabled || account.status === ACCOUNT_STATUS_DISABLED) {
    return {
      label: '已停用',
      tone: 'neutral',
      what: '该账号已被停用，不会参与自动调度。',
      fix: '打开右侧开关即可恢复调度。',
    };
  }
  switch (account.status) {
    case ACCOUNT_STATUS_OK:
      if (isRateLimited(account, now)) {
        return {
          label: '模型限流',
          tone: 'warn',
          what: '限流期间，受影响的模型会跳过此账号。',
          fix: '等待冷却结束，或点击「重测」验证是否恢复。',
        };
      }
      return { label: '正常', tone: 'ok', what: '', fix: '' };
    case ACCOUNT_STATUS_EXPIRED:
      return {
        label: '已过期',
        tone: 'err',
        what: '登录凭据已过期。',
        fix: '点「重新登录」重新授权。',
      };
    case ACCOUNT_STATUS_INVALID:
      return {
        label: '凭据失效',
        tone: 'err',
        what: '本机保存的登录凭据已失效。',
        fix: '点「重新登录」重新授权。',
      };
    case ACCOUNT_STATUS_REAUTH_REQUIRED:
      return {
        label: '需重新登录',
        tone: 'err',
        what: '刷新令牌已失效，自动续期已停止。',
        fix: '点「重新登录」重新授权。',
      };
    case ACCOUNT_STATUS_LOCKED:
      return {
        label: '已锁定',
        tone: 'err',
        what: '账号被风控或人工锁定，已暂停自动调度。',
        fix: '确认账号状态后联系渠道方处理。',
      };
    case ACCOUNT_STATUS_REFRESHING:
      return {
        label: '续期中',
        tone: 'accent',
        what: '正在自动续期。',
        fix: '稍候片刻即可，无需操作。',
      };
    default:
      return {
        label: account.status === '' ? '状态未知' : account.status,
        tone: 'neutral',
        what: '账号状态不在已知取值范围内。',
        fix: '点「探测额度」刷新账号状态。',
      };
  }
}

interface ProviderHealth {
  label: string;
  tone: Tone;
}

function providerHealth(card: ProviderCard, accounts: AccountInfo[], now: number): ProviderHealth {
  if (!card.enabled) {
    return { label: '已停用', tone: 'neutral' };
  }
  if (accounts.length === 0) {
    return { label: '暂无账号', tone: 'neutral' };
  }
  const enabled = accounts.filter((account) => account.enabled);
  if (enabled.some((account) => needsAttention(account) && account.status !== ACCOUNT_STATUS_LOCKED)) {
    return { label: '需重新登录', tone: 'err' };
  }
  if (enabled.some((account) => account.status === ACCOUNT_STATUS_LOCKED)) {
    return { label: '账号已锁定', tone: 'err' };
  }
  if (enabled.some((account) => account.status === ACCOUNT_STATUS_REFRESHING)) {
    return { label: '续期中', tone: 'accent' };
  }
  if (enabled.some((account) => isRateLimited(account, now))) {
    return { label: '模型限流', tone: 'warn' };
  }
  if (card.healthyCount > 0) {
    return { label: '正常', tone: 'ok' };
  }
  return { label: '无可用账号', tone: 'warn' };
}

function expiryText(expiresAt: number, now: number): string {
  if (expiresAt <= 0) {
    return '长期有效';
  }
  const diff = expiresAt - now;
  return diff <= 0 ? '已过期' : `${formatDuration(diff)}后到期`;
}

function limitText(limits: { model: string; resetAt: number }[], now: number): string {
  const earliest = limits[0];
  const latest = limits[limits.length - 1];
  if (earliest === undefined || latest === undefined) {
    return '';
  }
  const models = limits
    .slice(0, 3)
    .map((limit) => limit.model)
    .join('、');
  const more = limits.length > 3 ? ` 等 ${limits.length} 个模型` : '';
  const span =
    earliest.resetAt === latest.resetAt
      ? `${formatDuration(earliest.resetAt - now)}后恢复`
      : `${formatDuration(earliest.resetAt - now)} ~ ${formatDuration(latest.resetAt - now)} 后陆续恢复`;
  return `${span}（${models}${more}）`;
}

function providerIcon(provider: string): ReactNode {
  switch (provider) {
    case PROVIDER_WORKBUDDY:
      return <Cpu size={15} />;
    case PROVIDER_BUDDY:
      return <Plug size={15} />;
    case PROVIDER_QWENWORK:
      return <Layers size={15} />;
    case PROVIDER_TRAE:
      return <Terminal size={15} />;
    case PROVIDER_CODEARTS:
      return <Activity size={15} />;
    case PROVIDER_RACCOON:
      return <Zap size={15} />;
    default:
      return <Plug size={15} />;
  }
}

function toneStatusKind(tone: Tone): StatusKind {
  switch (tone) {
    case 'ok':
      return 'done';
    case 'warn':
      return 'waiting';
    case 'err':
      return 'failed';
    case 'accent':
      return 'running';
    default:
      return 'paused';
  }
}

function actionLabel(action: string): string {
  switch (action) {
    case REFRESH_ACTION_REFRESH:
      return '续期';
    case REFRESH_ACTION_PROBE:
      return '探测';
    case REFRESH_ACTION_SWITCH:
      return '换号';
    case REFRESH_ACTION_LOGIN:
      return '登录';
    case REFRESH_ACTION_MIGRATE:
      return '导入';
    default:
      return action === '' ? '未知动作' : action;
  }
}

function statusLabel(status: string): string {
  switch (status) {
    case REFRESH_STATUS_OK:
      return '成功';
    case REFRESH_STATUS_FAILED:
      return '失败';
    case REFRESH_STATUS_SKIPPED:
      return '跳过';
    default:
      return status === '' ? '未知' : status;
  }
}

function statusTone(status: string): Tone {
  switch (status) {
    case REFRESH_STATUS_OK:
      return 'ok';
    case REFRESH_STATUS_FAILED:
      return 'err';
    case REFRESH_STATUS_SKIPPED:
      return 'warn';
    default:
      return 'neutral';
  }
}

function mergeSteps(steps: LoginStepEvent[], event: LoginStepEvent): LoginStepEvent[] {
  const index = event.step > 0 ? steps.findIndex((step) => step.step === event.step) : -1;
  if (index >= 0) {
    const next = steps.slice();
    next[index] = event;
    return next;
  }
  const next = [...steps, event];
  next.sort((a, b) => a.step - b.step);
  return next;
}

function loginOutcome(steps: LoginStepEvent[]): LoginOutcome {
  const last = steps[steps.length - 1];
  if (last === undefined || !last.done) {
    return 'running';
  }
  if (last.error === '') {
    return 'done';
  }
  return last.message.includes('取消') ? 'cancelled' : 'error';
}

function readFlagTable(value: JsonValue | null): FlagTable {
  const out: FlagTable = {};
  const rec = asRecord(value);
  if (!rec) {
    return out;
  }
  for (const [key, byProvider] of Object.entries(rec)) {
    const providerRec = asRecord(byProvider);
    if (!providerRec) {
      continue;
    }
    const providers: Record<string, Record<string, boolean>> = {};
    for (const [provider, byRealId] of Object.entries(providerRec)) {
      const idRec = asRecord(byRealId);
      if (!idRec) {
        continue;
      }
      const ids: Record<string, boolean> = {};
      for (const [realId, flag] of Object.entries(idRec)) {
        // 门控表只认显式 true，其余取值在服务端按未记录处理。
        if (flag === true) {
          ids[realId] = true;
        }
      }
      if (Object.keys(ids).length > 0) {
        providers[provider] = ids;
      }
    }
    if (Object.keys(providers).length > 0) {
      out[key] = providers;
    }
  }
  return out;
}

function readMergeTable(value: JsonValue | null): MergeTable {
  const out: MergeTable = {};
  const rec = asRecord(value);
  if (!rec) {
    return out;
  }
  for (const [provider, byRealId] of Object.entries(rec)) {
    const idRec = asRecord(byRealId);
    if (!provider || !idRec) {
      continue;
    }
    const entries: Record<string, string> = {};
    for (const [realId, target] of Object.entries(idRec)) {
      if (realId && typeof target === 'string' && target.trim() !== '') {
        entries[realId] = target.trim();
      }
    }
    if (Object.keys(entries).length > 0) {
      out[provider] = entries;
    }
  }
  return out;
}

function readOrderTable(value: JsonValue | null): OrderTable {
  const out: OrderTable = {};
  const rec = asRecord(value);
  if (!rec) {
    return out;
  }
  for (const [key, raw] of Object.entries(rec)) {
    if (!Array.isArray(raw)) {
      continue;
    }
    const list: string[] = [];
    for (const item of raw) {
      if (typeof item === 'string' && item !== '' && !list.includes(item)) {
        list.push(item.replace('\u0000', '/'));
      }
    }
    if (list.length > 0) {
      out[key] = list;
    }
  }
  return out;
}

/** 把聚合 RPC 返回配置转成界面草稿；目录摘要由调用方单独写入。 */
function draftFromParsed(parsed: ReturnType<typeof parseAggregateResult>): AggregateDraft {
  return {
    orderMode: parsed.orderMode === AGGREGATE_ORDER_MANUAL ? AGGREGATE_ORDER_MANUAL : AGGREGATE_ORDER_EXPIRY,
    merges: readMergeTable(parsed.merges),
    allowed: readFlagTable(parsed.allowed),
    rejections: readFlagTable(parsed.rejections),
    order: readOrderTable(parsed.order),
  };
}

function removeFlag(table: FlagTable, key: string, provider: string, realId: string): void {
  const byProvider = table[key];
  if (!byProvider) {
    return;
  }
  const byRealId = byProvider[provider];
  if (!byRealId) {
    return;
  }
  delete byRealId[realId];
  if (Object.keys(byRealId).length === 0) {
    delete byProvider[provider];
  }
  if (Object.keys(byProvider).length === 0) {
    delete table[key];
  }
}

function addFlag(table: FlagTable, key: string, provider: string, realId: string): void {
  const byProvider = table[key] ?? {};
  table[key] = byProvider;
  const byRealId = byProvider[provider] ?? {};
  byProvider[provider] = byRealId;
  byRealId[realId] = true;
}

/** 只更新允许表（allowed），绝不触碰拒绝表（rejections）。 */
function updateAllowedFlag(
  table: FlagTable,
  key: string,
  provider: string,
  realId: string,
  allowed: boolean,
): FlagTable {
  const next = JSON.parse(JSON.stringify(table)) as FlagTable;
  if (allowed) {
    addFlag(next, key, provider, realId);
  } else {
    removeFlag(next, key, provider, realId);
  }
  return next;
}

/** 只写入拒绝表（rejections），绝不触碰允许表（allowed）。 */
function addRejectionFlag(
  table: FlagTable,
  key: string,
  provider: string,
  realId: string,
): FlagTable {
  const next = JSON.parse(JSON.stringify(table)) as FlagTable;
  addFlag(next, key, provider, realId);
  return next;
}

function buildUsageRows(
  summary: LedgerSummaryResult | null,
  group: UsageGroup,
  providerName: (provider: string) => string,
): UsageRow[] {
  if (!summary) {
    return [];
  }
  if (group === 'provider') {
    return summary.byProvider.map((row) => ({
      key: row.provider,
      label: providerName(row.provider),
      sub: row.provider,
      usage: row,
    }));
  }
  if (group === 'model') {
    return summary.byModel.map((row) => ({
      key: `${row.provider}/${row.model}`,
      label: row.model,
      sub: providerName(row.provider),
      usage: row,
    }));
  }
  return summary.byTask.map((row) => ({
    key: `${row.taskId}|${row.provider}|${row.model}`,
    label: row.title === '' ? row.taskId : row.title,
    sub: [row.provider === '' ? '' : providerName(row.provider), row.model].filter((part) => part !== '').join(' · ') || row.taskId,
    usage: row,
  }));
}

function copyTextToClipboard(text: string): Promise<boolean> {
  if (typeof navigator !== 'undefined' && navigator.clipboard?.writeText) {
    return navigator.clipboard.writeText(text).then(
      () => true,
      // WebView2 局部权限受限时回退到选区复制
      () => fallbackCopy(text),
    );
  }
  return Promise.resolve(fallbackCopy(text));
}

function fallbackCopy(text: string): boolean {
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

interface ToggleSwitchProps {
  checked: boolean;
  label: string;
  disabled?: boolean;
  onChange: (next: boolean) => void;
}

function ToggleSwitch({ checked, label, disabled = false, onChange }: ToggleSwitchProps) {
  return (
    <button
      type="button"
      role="switch"
      aria-checked={checked}
      aria-label={label}
      className={['ma-providers__switch', checked ? 'ma-providers__switch--on' : ''].filter(Boolean).join(' ')}
      disabled={disabled}
      onClick={() => onChange(!checked)}
    >
      <span className="ma-providers__switch-thumb" aria-hidden="true" />
    </button>
  );
}

interface CopyButtonProps {
  text: string;
  label: string;
  disabled?: boolean;
}

function CopyButton({ text, label, disabled = false }: CopyButtonProps) {
  const [copied, setCopied] = useState(false);
  const timerRef = useRef<number | null>(null);

  useEffect(() => {
    return () => {
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
      }
    };
  }, []);

  const handleCopy = () => {
    void copyTextToClipboard(text).then((ok) => {
      if (!ok) {
        return;
      }
      setCopied(true);
      if (timerRef.current !== null) {
        window.clearTimeout(timerRef.current);
      }
      timerRef.current = window.setTimeout(() => {
        timerRef.current = null;
        setCopied(false);
      }, 1800);
    });
  };

  return (
    <Button
      size="sm"
      variant="secondary"
      icon={copied ? <Check size={13} /> : <Copy size={13} />}
      disabled={disabled || text === ''}
      onClick={handleCopy}
    >
      {copied ? '已复制' : label}
    </Button>
  );
}

interface AccountRowProps {
  account: AccountInfo;
  index: number;
  totalInProvider: number;
  windowDays?: number;
  now: number;
  busy: boolean;
  testResult?: AccountTestResult;
  dragEnabled: boolean;
  isDragging: boolean;
  isDropTarget: boolean;
  dropPosition: 'before' | 'after';
  onDragStart: (event: React.DragEvent<HTMLDivElement>) => void;
  onDragEnd: () => void;
  onDragOver: (event: React.DragEvent<HTMLDivElement>) => void;
  onDrop: (event: React.DragEvent<HTMLDivElement>) => void;
  onClearTestResult: (accountId: string) => void;
  onLogin: (account: AccountInfo) => void;
  onRefresh: (account: AccountInfo) => void;
  onProbe: (account: AccountInfo) => void;
  onTest: (account: AccountInfo) => void;
  onRetest: (account: AccountInfo) => void;
  onResetLimits: (account: AccountInfo) => void;
  onOpenProxy: (account: AccountInfo) => void;
  onToggle: (account: AccountInfo, next: boolean) => void;
  onDelete: (account: AccountInfo) => void;
}

function AccountRow({
  account,
  index,
  totalInProvider,
  windowDays,
  now,
  busy,
  testResult,
  dragEnabled,
  isDragging,
  isDropTarget,
  dropPosition,
  onDragStart,
  onDragEnd,
  onDragOver,
  onDrop,
  onClearTestResult,
  onLogin,
  onRefresh,
  onProbe,
  onTest,
  onRetest,
  onResetLimits,
  onOpenProxy,
  onToggle,
  onDelete,
}: AccountRowProps) {
  const issue = accountIssue(account, now);
  const quota = readAccountQuota(account.quota);
  const allLimitRecords = readRateLimits(account.rateLimits);
  const limits = allLimitRecords.filter((limit) => limit.resetAt > now);
  const hasAnyLimit = allLimitRecords.length > 0;
  const hasProxy = account.proxy_url.trim() !== '';

  return (
    <div
      className="ma-providers__account"
      draggable={dragEnabled}
      data-dragging={isDragging ? 'true' : undefined}
      data-drop-before={isDropTarget && dropPosition === 'before' ? 'true' : undefined}
      data-drop-after={isDropTarget && dropPosition === 'after' ? 'true' : undefined}
      onDragStart={dragEnabled ? onDragStart : undefined}
      onDragEnd={dragEnabled ? onDragEnd : undefined}
      onDragOver={dragEnabled ? onDragOver : undefined}
      onDrop={dragEnabled ? onDrop : undefined}
    >
      <div className="ma-providers__account-head">
        {totalInProvider > 1 && (
          <span className="ma-providers__account-order" title="自动选号优先级（支持拖动调整顺序）">
            #{index + 1}
          </span>
        )}
        <span className="ma-providers__account-name">{maskNickname(account.nickname)}</span>
        <code className="ma-providers__account-id" title={account.id}>
          {maskAccountId(account.id)}
        </code>
        <Tag variant={issue.tone} icon={<StatusGlyph status={toneStatusKind(issue.tone)} spinning={issue.tone === 'accent'} />}>
          {issue.label}
        </Tag>
        {hasProxy && (
          <span title={`独立出口代理：${account.proxy_url}`}>
            <Tag variant="accent" icon={<Globe size={11} />}>
              代理 {account.proxy_url}
            </Tag>
          </span>
        )}
        <span className="ma-providers__spacer" />
        <span className="ma-providers__account-expiry">
          <Clock size={12} />
          {expiryText(account.expiresAt, now)}
        </span>
        <ToggleSwitch
          checked={account.enabled}
          label={`${account.enabled ? '停用' : '启用'}账号 ${maskNickname(account.nickname)}`}
          disabled={busy}
          onChange={(next) => onToggle(account, next)}
        />
      </div>

      <div className="ma-providers__account-meta">
        <span>{quotaSummaryText(quota)}</span>
        <span>最近续期：{formatRelative(account.lastRefreshAt, now)}</span>
        {limits.length > 0 && <span className="ma-providers__account-limit">限流恢复：{limitText(limits, now)}</span>}
      </div>

      <CreditBalanceChips quota={quota} windowDays={windowDays} now={now} />

      {issue.what !== '' && (
        <div className="ma-providers__account-issue">
          <span>{issue.what}</span>
          <span>{issue.fix}</span>
          {account.lastError !== '' && (
            <details className="ma-providers__details">
              <summary>技术详情</summary>
              <pre>{account.lastError}</pre>
            </details>
          )}
        </div>
      )}

      {testResult !== undefined && (
        <div
          className={[
            'ma-providers__test-result',
            testResult.ok ? 'ma-providers__test-result--ok' : 'ma-providers__test-result--err',
          ].join(' ')}
        >
          <span>
            {testResult.ok
              ? `推理测试通过（${testResult.latency_ms} ms）· 回复：${testResult.reply.trim() || '（空）'}`
              : `推理测试失败${testResult.latency_ms > 0 ? `（${testResult.latency_ms} ms）` : ''}：${testResult.error || '未知错误'}`}
          </span>
          <button
            type="button"
            className="ma-providers__notice-close"
            aria-label="关闭测试结果"
            onClick={() => onClearTestResult(account.id)}
          >
            <X size={12} />
          </button>
        </div>
      )}

      <div className="ma-providers__account-actions">
        <Button
          size="sm"
          variant="secondary"
          icon={<Zap size={13} />}
          disabled={busy}
          title="发送最小真实对话请求，验证推理连通性与响应耗时"
          onClick={() => onTest(account)}
        >
          测试
        </Button>
        <Button
          size="sm"
          variant="secondary"
          icon={<RefreshCw size={13} />}
          disabled={busy || limits.length === 0}
          title={limits.length === 0 ? '该账号当前没有生效中的限流记录' : '实测限流模型是否恢复，通过即清除限流标记'}
          onClick={() => onRetest(account)}
        >
          重测
        </Button>
        <Button
          size="sm"
          variant="secondary"
          disabled={busy || !hasAnyLimit}
          title={hasAnyLimit ? '无网络请求直接清除该账号的限流冷却记录' : '该账号当前无限流记录'}
          onClick={() => onResetLimits(account)}
        >
          重置限流
        </Button>
        <Button
          size="sm"
          variant={hasProxy ? 'primary' : 'secondary'}
          icon={<Globe size={13} />}
          disabled={busy}
          title={hasProxy ? `已配置独立出口代理：${account.proxy_url}（点击修改或清空）` : '设置该账号独立出口代理'}
          onClick={() => onOpenProxy(account)}
        >
          代理
        </Button>
        <Button size="sm" variant={needsAttention(account) && account.status !== ACCOUNT_STATUS_LOCKED ? 'primary' : 'secondary'} icon={<Key size={13} />} disabled={busy} onClick={() => onLogin(account)}>
          重新登录
        </Button>
        <Button
          size="sm"
          variant="secondary"
          icon={<RefreshCw size={13} />}
          disabled={busy || !account.refreshable}
          title={account.refreshable ? undefined : '该账号不支持静默续期'}
          onClick={() => onRefresh(account)}
        >
          立即续期
        </Button>
        <Button size="sm" variant="secondary" icon={<Search size={13} />} disabled={busy} onClick={() => onProbe(account)}>
          探测额度
        </Button>
        <Button
          size="sm"
          variant="danger-outline"
          icon={<Trash2 size={13} />}
          disabled={busy}
          onClick={() => onDelete(account)}
        >
          移除账号
        </Button>
      </div>
    </div>
  );
}

interface LoginDialogProps {
  state: LoginState;
  providerName: string;
  cancelling: boolean;
  onCancel: () => void;
  onClose: () => void;
}

function LoginDialog({ state, providerName, cancelling, onCancel, onClose }: LoginDialogProps) {
  const outcome = loginOutcome(state.steps);
  const running = outcome === 'running';
  const last = state.steps[state.steps.length - 1];
  const verifyUrl = [...state.steps].reverse().find((step) => step.verifyUrl !== '')?.verifyUrl ?? '';
  const userCode = [...state.steps].reverse().find((step) => step.userCode !== '')?.userCode ?? '';
  const qrData = [...state.steps].reverse().find((step) => step.qrData !== '')?.qrData ?? '';
  const hint = [...state.steps].reverse().find((step) => step.friendlyHint !== '')?.friendlyHint ?? '';

  const dismiss = running ? onCancel : onClose;

  useEffect(() => {
    const handleKeyDown = (event: KeyboardEvent) => {
      if (event.key !== 'Escape') {
        return;
      }
      event.preventDefault();
      event.stopPropagation();
      dismiss();
    };
    window.addEventListener('keydown', handleKeyDown, true);
    return () => {
      window.removeEventListener('keydown', handleKeyDown, true);
    };
  }, [dismiss]);

  return (
    <div
      className="ma-scrim"
      role="presentation"
      onClick={(event) => {
        if (event.target === event.currentTarget) {
          dismiss();
        }
      }}
    >
      <div className="ma-dialog ma-providers__login" role="dialog" aria-modal aria-label={`登录 ${providerName}`}>
        <header className="ma-dialog__header">
          <h3 className="ma-dialog__title">
            {state.accountId === '' ? `添加 ${providerName} 账号` : `重新登录 ${providerName}`}
          </h3>
          <button type="button" className="ma-dialog__close" aria-label="关闭" onClick={dismiss}>
            <X size={15} />
          </button>
        </header>

        <div className="ma-dialog__body">
          <ol className="ma-providers__steps">
            {state.steps.map((step) => (
              <li
                key={step.step}
                className={[
                  'ma-providers__step',
                  step.done ? 'ma-providers__step--done' : '',
                  step.error !== '' ? 'ma-providers__step--error' : '',
                ]
                  .filter(Boolean)
                  .join(' ')}
              >
                <span className="ma-providers__step-index">{step.step}</span>
                <span className="ma-providers__step-text">{step.message === '' ? '处理中…' : step.message}</span>
              </li>
            ))}
            {state.steps.length === 0 && (
              <li className="ma-providers__step">
                <Loader2 size={13} />
                <span className="ma-providers__step-text">正在启动登录流程…</span>
              </li>
            )}
          </ol>

          {verifyUrl !== '' && (
            <div className="ma-providers__login-block">
              <div className="ma-providers__login-label">授权链接</div>
              <a className="ma-providers__login-link" href={verifyUrl} target="_blank" rel="noreferrer noopener">
                <span>{verifyUrl}</span>
                <ExternalLink size={12} />
              </a>
              <div className="ma-providers__login-actions">
                <CopyButton text={verifyUrl} label="复制链接" />
              </div>
            </div>
          )}

          {userCode !== '' && (
            <div className="ma-providers__login-block">
              <div className="ma-providers__login-label">设备码</div>
              <code className="ma-providers__code">{userCode}</code>
              <div className="ma-providers__login-actions">
                <CopyButton text={userCode} label="复制设备码" />
              </div>
            </div>
          )}

          {qrData !== '' && (
            <div className="ma-providers__login-block">
              <div className="ma-providers__login-label">扫码引导</div>
              <div className="ma-providers__login-text">请用渠道的手机 App 扫描二维码并在手机上确认授权。</div>
              <a className="ma-providers__login-link" href={qrData} target="_blank" rel="noreferrer noopener">
                <span>{qrData}</span>
                <ExternalLink size={12} />
              </a>
              <div className="ma-providers__login-actions">
                <CopyButton text={qrData} label="复制扫码链接" />
              </div>
            </div>
          )}

          {hint !== '' && <div className="ma-providers__login-hint">{hint}</div>}

          {last !== undefined && last.error !== '' && (
            <details className="ma-providers__details">
              <summary>技术详情</summary>
              <pre>{last.error}</pre>
            </details>
          )}
        </div>

        <footer className="ma-dialog__footer">
          {running ? (
            <Button variant="danger-outline" loading={cancelling} onClick={onCancel}>
              取消登录
            </Button>
          ) : (
            <Button variant="primary" onClick={onClose}>
              完成
            </Button>
          )}
        </footer>
      </div>
    </div>
  );
}


interface UsageTabProps {
  state: UsageState;
  providerName: (provider: string) => string;
  onRangeChange: (range: LedgerRange) => void;
  onGroupChange: (group: UsageGroup) => void;
  onReload: () => void;
}

function UsageTab({ state, providerName, onRangeChange, onGroupChange, onReload }: UsageTabProps) {
  const summary = state.summary;
  const points = useMemo(() => summary?.daily ?? [], [summary]);
  const rows = useMemo(() => buildUsageRows(summary, state.group, providerName), [summary, state.group, providerName]);
  const maxDay = useMemo(
    () =>
      points.reduce(
        (max, point) => Math.max(max, totalTokens(point)),
        0,
      ),
    [points],
  );
  const overall = summary ? totalTokens(summary.total) : 0;
  const labelStep = Math.max(1, Math.ceil(points.length / 14));

  const columns = useMemo<readonly TableColumn<UsageRow>[]>(
    () => [
      {
        key: 'name',
        title: state.group === 'provider' ? '供应商' : state.group === 'model' ? '模型' : '任务',
        render: (row) => (
          <span className="ma-providers__row-name">
            <span>{row.label}</span>
            <span className="ma-providers__row-sub">{row.sub}</span>
          </span>
        ),
      },
      {
        key: 'requests',
        title: '请求数',
        align: 'right',
        render: (row) => formatCount(row.usage.requests),
      },
      {
        key: 'input',
        title: '输入',
        align: 'right',
        render: (row) => formatCount(row.usage.inputTokens),
      },
      {
        key: 'output',
        title: '输出',
        align: 'right',
        render: (row) => formatCount(row.usage.outputTokens),
      },
      {
        key: 'cacheRead',
        title: '缓存读',
        align: 'right',
        render: (row) => formatCount(row.usage.cacheReadTokens),
      },
      {
        key: 'cacheWrite',
        title: '缓存写',
        align: 'right',
        render: (row) => formatCount(row.usage.cacheWriteTokens),
      },
      {
        key: 'total',
        title: '合计',
        align: 'right',
        render: (row) => formatCount(totalTokens(row.usage)),
      },
      {
        key: 'share',
        title: '占比',
        width: '150px',
        render: (row) => {
          const share = overall > 0 ? (totalTokens(row.usage) / overall) * 100 : 0;
          return (
            <div className="ma-providers__share">
              <div className="ma-providers__share-track">
                <div className="ma-providers__share-fill" style={{ width: `${Math.min(100, share)}%` }} />
              </div>
              <span className="ma-providers__share-text">{share.toFixed(1)}%</span>
            </div>
          );
        },
      },
    ],
    [overall, state.group],
  );

  return (
    <div className="ma-providers__usage">
      <div className="ma-providers__usage-bar">
        <div className="ma-providers__segmented" role="group" aria-label="时间范围">
          {RANGE_ITEMS.map((item) => (
            <button
              key={item.key}
              type="button"
              className={['ma-providers__segmented-btn', state.range === item.key ? 'ma-providers__segmented-btn--active' : '']
                .filter(Boolean)
                .join(' ')}
              aria-pressed={state.range === item.key}
              onClick={() => onRangeChange(item.key)}
            >
              {item.label}
            </button>
          ))}
        </div>
        <span className="ma-providers__spacer" />
        <Button size="sm" variant="secondary" icon={<RefreshCw size={13} />} loading={state.loading} onClick={onReload}>
          刷新数据
        </Button>
      </div>

      {state.error !== '' && <div className="ma-providers__notice ma-providers__notice--err">读取用量失败：{state.error}</div>}

      <section className="ma-providers__chart-card">
        <header className="ma-providers__chart-head">
          <span className="ma-providers__chart-title">按日趋势</span>
          {summary !== null && (
            <span className="ma-providers__chart-range">
              {summary.from} ~ {summary.to} · 请求 {formatCount(summary.total.requests)} 次 · 合计 {formatTokens(overall)}
            </span>
          )}
        </header>
        {points.length === 0 ? (
          <div className="ma-providers__chart-empty">{state.loading ? '正在读取用量…' : '所选范围内暂无用量'}</div>
        ) : (
          <>
            <div className="ma-providers__chart" role="img" aria-label={`按日 Token 用量，共 ${points.length} 天`}>
              {points.map((point, index) => {
                const sum = totalTokens(point);
                const height = maxDay > 0 ? (sum / maxDay) * 100 : 0;
                return (
                  <div
                    key={point.day}
                    className="ma-providers__chart-col"
                    title={`${point.day}：输入 ${formatCount(point.inputTokens)} · 输出 ${formatCount(point.outputTokens)} · 缓存读 ${formatCount(point.cacheReadTokens)} · 缓存写 ${formatCount(point.cacheWriteTokens)}`}
                  >
                    <div className="ma-providers__chart-bar-wrap">
                      <div className="ma-providers__chart-bar" style={{ height: `${height}%` }}>
                        {sum > 0 && (
                          <>
                            <span className="ma-providers__chart-seg ma-providers__chart-seg--input" style={{ flexGrow: point.inputTokens }} />
                            <span className="ma-providers__chart-seg ma-providers__chart-seg--output" style={{ flexGrow: point.outputTokens }} />
                            <span className="ma-providers__chart-seg ma-providers__chart-seg--cache-read" style={{ flexGrow: point.cacheReadTokens }} />
                          </>
                        )}
                      </div>
                    </div>
                    <span className="ma-providers__chart-label">
                      {index % labelStep === 0 ? point.day.slice(5) : ''}
                    </span>
                  </div>
                );
              })}
            </div>
            <div className="ma-providers__legend">
              <span className="ma-providers__legend-item">
                <span className="ma-providers__legend-dot ma-providers__legend-dot--input" />
                输入
              </span>
              <span className="ma-providers__legend-item">
                <span className="ma-providers__legend-dot ma-providers__legend-dot--output" />
                输出
              </span>
              <span className="ma-providers__legend-item">
                <span className="ma-providers__legend-dot ma-providers__legend-dot--cache-read" />
                缓存读
              </span>
            </div>
          </>
        )}
      </section>

      <section className="ma-providers__usage-table">
        <div className="ma-providers__usage-bar">
          <div className="ma-providers__segmented" role="group" aria-label="汇总维度">
            {USAGE_GROUPS.map((item) => (
              <button
                key={item.key}
                type="button"
                className={['ma-providers__segmented-btn', state.group === item.key ? 'ma-providers__segmented-btn--active' : '']
                  .filter(Boolean)
                  .join(' ')}
                aria-pressed={state.group === item.key}
                onClick={() => onGroupChange(item.key)}
              >
                {item.label}
              </button>
            ))}
          </div>
        </div>
        <Table
          columns={columns}
          rows={rows}
          rowKey={(row) => row.key}
          emptyText={state.loading ? '正在读取用量…' : '所选范围内暂无用量'}
        />
      </section>
    </div>
  );
}

interface LogsTabProps {
  state: LogsState;
  providerOptions: readonly { value: string; label: string }[];
  providerName: (provider: string) => string;
  onFilterChange: (provider: string, status: string) => void;
  onLoadMore: () => void;
  onToggleExpand: (id: number) => void;
}

function LogsTab({ state, providerOptions, providerName, onFilterChange, onLoadMore, onToggleExpand }: LogsTabProps) {
  return (
    <div className="ma-providers__logs">
      <div className="ma-providers__filters">
        <select
          className="ma-providers__select"
          aria-label="按供应商筛选"
          value={state.provider}
          onChange={(event) => onFilterChange(event.target.value, state.status)}
        >
          {providerOptions.map((option) => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
        <select
          className="ma-providers__select"
          aria-label="按状态筛选"
          value={state.status}
          onChange={(event) => onFilterChange(state.provider, event.target.value)}
        >
          {LOG_STATUS_ITEMS.map((option) => (
            <option key={option.value} value={option.value}>
              {option.label}
            </option>
          ))}
        </select>
      </div>

      {state.error !== '' && <div className="ma-providers__notice ma-providers__notice--err">读取日志失败：{state.error}</div>}

      {state.items.length === 0 ? (
        <div className="ma-providers__placeholder">{state.loading ? '正在读取日志…' : '当前筛选条件下暂无日志'}</div>
      ) : (
        <div className="ma-providers__log-list">
          {state.items.map((item) => {
            const expanded = state.expandedId === item.id;
            return (
              <div key={item.id} className="ma-providers__log">
                <div className="ma-providers__log-head">
                  <span className="ma-providers__log-time">{formatDateTime(item.ts)}</span>
                  <Tag variant="neutral">{item.provider === MIGRATE_PROVIDER ? '导入标记' : providerName(item.provider)}</Tag>
                  <Tag variant="accent">{actionLabel(item.action)}</Tag>
                  <Tag variant={statusTone(item.status)}>{statusLabel(item.status)}</Tag>
                  <span className="ma-providers__log-summary">{item.summary}</span>
                  {item.detail !== '' && (
                    <button
                      type="button"
                      className="ma-providers__log-toggle"
                      aria-expanded={expanded}
                      onClick={() => onToggleExpand(item.id)}
                    >
                      {expanded ? <ChevronDown size={13} /> : <ChevronRight size={13} />}
                      详情
                    </button>
                  )}
                </div>
                {expanded && item.detail !== '' && <pre className="ma-providers__log-detail">{item.detail}</pre>}
              </div>
            );
          })}
        </div>
      )}

      {state.items.length > 0 && (
        <div className="ma-providers__logs-more">
          <Button size="sm" variant="secondary" loading={state.loadingMore} onClick={onLoadMore}>
            加载更早记录
          </Button>
        </div>
      )}
    </div>
  );
}

export type ProvidersTabKey = TabKey;
export type ProvidersTabTarget = 'providers' | 'official' | 'balances' | 'usage';
export type ProvidersFocusTarget = 'providers' | 'accounts';

export interface ProvidersViewHandle {
  openTab(tab: ProvidersTabTarget, focus?: ProvidersFocusTarget): void;
  applyEvent(topic: string, data: unknown): void;
  reload(): void;
}

export interface ProvidersViewProps {
  initialTab: ProvidersTabTarget;
  initialFocus?: ProvidersFocusTarget;
  targetNonce?: number;
  onUsageDone: () => void;
  onStateChange?: (state: { tab: ProvidersTabKey; focusSection: ProvidersFocusTarget }) => void;
  /** 注册或注销渠道窗口入口；App 在弹窗关闭时传入 null。 */
  registerHandle: (handle: ProvidersViewHandle | null) => void;
  /** 重连与事件溢出后由 App 递增，触发全量重拉。 */
  reloadToken: number;
  onNotify: (title: string, body: string) => void;
}

const EMPTY_USAGE: LedgerUsageSummary = {
  requests: 0,
  inputTokens: 0,
  outputTokens: 0,
  cacheReadTokens: 0,
  cacheWriteTokens: 0,
};

function emptyOverview(): ProvidersOverviewResult {
  return {
    gateway: {
      enabled: false,
      running: false,
      host: '',
      port: 0,
      allowLan: false,
      baseUrl: '',
      tokenMasked: '',
      token: '',
      apiKeyFile: '',
      error: '',
    },
    providers: [],
    accounts: [],
    todayUsage: EMPTY_USAGE,
  };
}

export function ProvidersView({
  registerHandle,
  reloadToken,
  onNotify,
  initialTab,
  initialFocus = 'providers',
  targetNonce = 0,
  onStateChange,
  onUsageDone,
}: ProvidersViewProps) {
  const { paneRef, wide } = useWidePane();
  const [tab, setTab] = useState<TabKey>(initialTab);
  const [focusSection, setFocusSection] = useState<ProvidersFocusTarget>(initialFocus);
  const [overviewState, setOverviewState] = useState<ProvidersOverviewResult>(emptyOverview);
  const [loaded, setLoaded] = useState(false);
  const [loading, setLoading] = useState(false);
  const [note, setNote] = useState('');
  const [notice, setNotice] = useState<Notice | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const [expandedProvider, setExpandedProvider] = useState('');
  const [issuesOnly, setIssuesOnly] = useState(false);
  const [busyProvider, setBusyProvider] = useState('');
  const [busyAccount, setBusyAccount] = useState('');
  const [refreshingAll, setRefreshingAll] = useState(false);
  const [login, setLogin] = useState<LoginState | null>(null);
  const [cancelling, setCancelling] = useState(false);
  const [deleteTarget, setDeleteTarget] = useState<AccountInfo | null>(null);
  const [deleting, setDeleting] = useState(false);
  const [importState, setImportState] = useState<ImportState>({
    open: false,
    loading: false,
    running: false,
    preview: null,
    result: null,
    error: '',
  });

  const [aggregateLoaded, setAggregateLoaded] = useState(false);
  const [aggregateLoading, setAggregateLoading] = useState(false);
  const [aggregateSaving, setAggregateSaving] = useState(false);
  const [aggregateRejectBusy, setAggregateRejectBusy] = useState(false);
  const [aggregateError, setAggregateError] = useState('');
  const [aggregateNotice, setAggregateNotice] = useState('');
  const [draft, setDraft] = useState<AggregateDraft | null>(null);
  /** 后端聚合目录摘要（含每个逻辑模型的 blocker 与候选三态），随配置读取一并刷新。 */
  const [catalogModels, setCatalogModels] = useState<AggregateCatalogItem[]>([]);

  const [usageRefresh, setUsageRefresh] = useState(0);
  const [usageSubTab, setUsageSubTab] = useState<UsageSubTab>('tasks');
  const [usage, setUsage] = useState<UsageState>({
    loaded: false,
    loading: false,
    error: '',
    range: LEDGER_RANGE_TODAY,
    group: 'provider',
    summary: null,
  });

  const [logs, setLogs] = useState<LogsState>({
    loaded: false,
    loading: false,
    loadingMore: false,
    error: '',
    items: [],
    provider: '',
    status: '',
    expandedId: null,
  });

  const [checkin, setCheckin] = useState<CheckinState>({
    open: false,
    running: false,
    title: '',
    result: null,
    error: '',
  });
  const [checkingProvider, setCheckingProvider] = useState('');
  /** 为空串表示跨供应商模型中心，非空表示该供应商的模型列表。 */
  const [modelModalProvider, setModelModalProvider] = useState<string | null>(null);
  const [backupOpen, setBackupOpen] = useState(false);
  const [gatewayOpen, setGatewayOpen] = useState(false);

  const [globalSettings, setGlobalSettings] = useState<ProvidersSettingsResult>({
    sessionBalance: true,
    autoCheckin: true,
    nativeSearch: false,
    autoCheckinExcluded: [],
  });
  const [settingsBusyKey, setSettingsBusyKey] = useState<'' | 'autoCheckin' | 'sessionBalance' | 'nativeSearch'>('');

  const [lockBusyProvider, setLockBusyProvider] = useState('');
  const [onboardingBusyProvider, setOnboardingBusyProvider] = useState('');
  const [bulkLimitBusyProvider, setBulkLimitBusyProvider] = useState('');
  const [testResults, setTestResults] = useState<Record<string, AccountTestResult>>({});

  const [proxyTarget, setProxyTarget] = useState<AccountInfo | null>(null);
  const [proxyUrlInput, setProxyUrlInput] = useState('');
  const [proxySaving, setProxySaving] = useState(false);
  const [proxyError, setProxyError] = useState('');

  const [draggingProvider, setDraggingProvider] = useState<{ id: string; enabled: boolean } | null>(null);
  const [dropProviderTarget, setDropProviderTarget] = useState<{ id: string; pos: 'before' | 'after' } | null>(null);
  const [reorderingProviders, setReorderingProviders] = useState(false);

  const [draggingAccount, setDraggingAccount] = useState<{ id: string; provider: string } | null>(null);
  const [dropAccountTarget, setDropAccountTarget] = useState<{ id: string; pos: 'before' | 'after' } | null>(null);
  const [reorderingAccounts, setReorderingAccounts] = useState(false);

  const mountedRef = useRef(true);
  const overviewSeqRef = useRef(0);
  const lastReloadRef = useRef(reloadToken);
  const usageSeqRef = useRef(0);
  const logsSeqRef = useRef(0);
  const tabRef = useRef<TabKey>(tab);
  const pendingFocusRef = useRef<ProvidersFocusTarget | null>(initialTab === 'providers' ? initialFocus : null);
  const poolSectionRef = useRef<HTMLElement | null>(null);
  const accountsSectionRef = useRef<HTMLElement | null>(null);
  const loginRef = useRef<LoginState | null>(login);
  const loginBufferRef = useRef<Map<string, LoginStepEvent[]>>(new Map());
  const logsFilterRef = useRef({ provider: '', status: '' });
  const logsItemsRef = useRef<RefreshLogItem[]>([]);
  const overviewRef = useRef<ProvidersOverviewResult>(overviewState);
  const usageRangeRef = useRef<LedgerRange>(usage.range);
  const commListenerRef = useRef<((entry: CommEntryInfo) => void) | null>(null);

  const registerCommListener = useCallback((handler: ((entry: CommEntryInfo) => void) | null) => {
    commListenerRef.current = handler;
  }, []);

  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);

  useEffect(() => {
    tabRef.current = tab;
  }, [tab]);

  useEffect(() => {
    loginRef.current = login;
  }, [login]);

  useEffect(() => {
    logsFilterRef.current = { provider: logs.provider, status: logs.status };
  }, [logs.provider, logs.status]);

  useEffect(() => {
    logsItemsRef.current = logs.items;
  }, [logs.items]);

  useEffect(() => {
    overviewRef.current = overviewState;
  }, [overviewState]);

  useEffect(() => {
    usageRangeRef.current = usage.range;
  }, [usage.range]);

  useEffect(() => {
    setNow(Date.now());
    // 倒计时以分钟为粒度展示，秒级刷新只会带来无谓重渲染。
    const timer = window.setInterval(() => {
      setNow(Date.now());
    }, 30_000);
    return () => {
      window.clearInterval(timer);
    };
  }, []);

  const loadOverview = useCallback(async () => {
    const seq = overviewSeqRef.current + 1;
    overviewSeqRef.current = seq;
    setLoading(true);
    try {
      const res = await overview();
      if (!mountedRef.current || seq !== overviewSeqRef.current) {
        return;
      }
      setOverviewState(parseProvidersOverview(res));
      setLoaded(true);
      setNote('');
    } catch (err) {
      if (mountedRef.current && seq === overviewSeqRef.current) {
        setLoaded(true);
        setNote(`读取渠道总览失败：${errorText(err)}`);
      }
    } finally {
      if (mountedRef.current && seq === overviewSeqRef.current) {
        setLoading(false);
      }
    }
  }, []);

  const loadSettings = useCallback(async () => {
    try {
      const res = await getProvidersSettings();
      if (!mountedRef.current) {
        return;
      }
      setGlobalSettings(parseProvidersSettings(res));
    } catch {
      // 全局开关读取失败不阻断渠道总览渲染，保持默认占位态
    }
  }, []);

  const refreshGatewayStatus = useCallback(async () => {
    try {
      const raw = await getGatewayStatus();
      if (!mountedRef.current) {
        return;
      }
      const parsed = parseGatewayStatusResult(raw);
      if (parsed !== null) {
        setOverviewState((prev) => ({ ...prev, gateway: parsed.status }));
      }
    } catch {
      // 网关状态读取失败不阻断弹窗展示，沿用总览里的最近状态。
    }
  }, []);

  const loadAggregate = useCallback(async (options?: { force?: boolean; keepNotice?: boolean }) => {
    setAggregateLoading(true);
    try {
      const res = await getAggregate(options?.force === true ? { force: true } : undefined);
      if (!mountedRef.current) {
        return;
      }
      const parsed = parseAggregateResult(res);
      setDraft(draftFromParsed(parsed));
      setCatalogModels(parsed.models);
      setAggregateLoaded(true);
      setAggregateError('');
      if (options?.keepNotice !== true) {
        setAggregateNotice('');
      }
    } catch (err) {
      if (mountedRef.current) {
        setAggregateLoaded(true);
        setAggregateError(errorText(err));
      }
    } finally {
      if (mountedRef.current) {
        setAggregateLoading(false);
      }
    }
  }, []);

  const loadUsage = useCallback(async (range: LedgerRange) => {
    const seq = usageSeqRef.current + 1;
    usageSeqRef.current = seq;
    setUsage((prev) => ({ ...prev, loading: true, error: '' }));
    try {
      const res = await getLedgerSummary(range);
      if (!mountedRef.current || seq !== usageSeqRef.current) {
        return;
      }
      setUsage((prev) => ({
        ...prev,
        loaded: true,
        loading: false,
        error: '',
        range,
        summary: parseLedgerSummary(res),
      }));
    } catch (err) {
      if (mountedRef.current && seq === usageSeqRef.current) {
        setUsage((prev) => ({ ...prev, loaded: true, loading: false, error: errorText(err) }));
      }
    }
  }, []);

  const loadLogs = useCallback(
    async (provider: string, status: string, mode: 'reset' | 'more') => {
      const seq = logsSeqRef.current + 1;
      logsSeqRef.current = seq;
      setLogs((prev) => ({
        ...prev,
        loading: mode === 'reset',
        loadingMore: mode === 'more',
        error: '',
        provider,
        status,
      }));
      const oldest = mode === 'more' ? logsItemsRef.current[logsItemsRef.current.length - 1] : undefined;
      try {
        const res = await listRefreshLogs({
          provider,
          status,
          accountId: '',
          beforeTs: oldest?.ts ?? 0,
          limit: LOG_PAGE_SIZE,
        });
        if (!mountedRef.current || seq !== logsSeqRef.current) {
          return;
        }
        const page = parseRefreshLogs(res);
        setLogs((prev) => {
          if (mode === 'reset') {
            return { ...prev, loaded: true, loading: false, loadingMore: false, items: page };
          }
          const known = new Set(prev.items.map((item) => item.id));
          return {
            ...prev,
            loaded: true,
            loading: false,
            loadingMore: false,
            items: [...prev.items, ...page.filter((item) => !known.has(item.id))].slice(0, LOG_MAX_ITEMS),
          };
        });
      } catch (err) {
        if (mountedRef.current && seq === logsSeqRef.current) {
          setLogs((prev) => ({ ...prev, loaded: true, loading: false, loadingMore: false, error: errorText(err) }));
        }
      }
    },
    [],
  );

  useEffect(() => {
    void loadOverview();
    void loadSettings();
  }, [loadOverview, loadSettings]);

  useEffect(() => {
    if (lastReloadRef.current !== reloadToken) {
      lastReloadRef.current = reloadToken;
      void loadOverview();
      void loadSettings();
      if (tab === 'aggregate' || aggregateLoaded) {
        void loadAggregate();
      }
      if (usage.loaded) void loadUsage(usageRangeRef.current);
      if (logs.loaded) void loadLogs(logsFilterRef.current.provider, logsFilterRef.current.status, 'reset');
    }
    // reloadToken 变化即代表 App 判定需要全量重拉，其余状态经 ref 读取，不进入依赖。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [reloadToken]);

  useEffect(() => {
    if (tab === 'aggregate' && !aggregateLoaded && !aggregateLoading) {
      void loadAggregate();
    }
    if (tab === 'usage' && usageSubTab === 'summary' && !usage.loaded && !usage.loading) {
      void loadUsage(usageRangeRef.current);
    }
    if (tab === 'logs' && !logs.loaded && !logs.loading) {
      void loadLogs(logsFilterRef.current.provider, logsFilterRef.current.status, 'reset');
    }
    // 首次切到该分页时懒加载；后续刷新由显式按钮与事件驱动。
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [tab, usageSubTab]);

  const applyEvent = useCallback(
    (topic: string, data: unknown) => {
      switch (topic) {
        case TOPIC_PROVIDERS_CHANGED: {
          const payload = parseProvidersChangedEvent(data);
          if (!payload) {
            return;
          }
          // 事件自带变动后的卡片，直接重绘；账号集合变化由紧随其后的总览重拉兜底。
          setOverviewState((prev) => ({ ...prev, providers: payload.providers }));
          void loadOverview();
          return;
        }
        case TOPIC_PROVIDER_LOGIN: {
          const event = parseLoginStepEvent(data);
          if (!event) {
            return;
          }
          // 登录步骤可能先于 login.start 的响应到达（服务端在返回句柄前已启动流程），因此按登录标识先缓存。
          const buffered = loginBufferRef.current.get(event.loginId) ?? [];
          const merged = mergeSteps(buffered, event);
          loginBufferRef.current.set(event.loginId, merged);
          if (loginRef.current?.loginId !== event.loginId) {
            return;
          }
          setLogin((prev) => (prev === null ? null : { ...prev, steps: merged }));
          if (event.done) {
            void loadOverview();
          }
          return;
        }
        case TOPIC_LEDGER_COMM: {
          const payload = parseLedgerCommEvent(data);
          if (!payload) {
            return;
          }
          commListenerRef.current?.(payload.item);
          return;
        }
        case TOPIC_LEDGER_UPDATED: {
          const payload = parseLedgerUpdatedEvent(data);
          if (!payload) {
            return;
          }
          if (payload.day === todayKey(Date.now())) {
            setOverviewState((prev) => ({ ...prev, todayUsage: payload.usage }));
          }
          if (tabRef.current === 'usage' && usage.loaded) {
            void loadUsage(usage.range);
          }
          return;
        }
        case TOPIC_REFRESH_LOG: {
          const payload = parseRefreshLogEvent(data);
          if (!payload) {
            return;
          }
          const filter = logsFilterRef.current;
          if (
            (filter.provider !== '' && filter.provider !== payload.item.provider) ||
            (filter.status !== '' && filter.status !== payload.item.status)
          ) {
            return;
          }
          setLogs((prev) => {
            if (!prev.loaded || prev.items.some((item) => item.id === payload.item.id)) {
              return prev;
            }
            return { ...prev, items: [payload.item, ...prev.items].slice(0, LOG_MAX_ITEMS) };
          });
          return;
        }
        default:
          return;
      }
    },
    [loadOverview, loadUsage, usage.range],
  );

  const loadedRef = useRef(loaded);
  loadedRef.current = loaded;
  const wideRef = useRef(wide);
  wideRef.current = wide;

  const pickAvailableAccountProvider = useCallback((): string => {
    const fallbackOrder = new Map(PROVIDER_IDS.map((id, index) => [id as string, index]));
    const sortedCards = [...overviewState.providers].sort((a, b) => {
      if (a.orderIndex !== b.orderIndex) {
        return a.orderIndex - b.orderIndex;
      }
      return (fallbackOrder.get(a.provider) ?? PROVIDER_COUNT) - (fallbackOrder.get(b.provider) ?? PROVIDER_COUNT);
    });
    const byProvider = new Map<string, AccountInfo[]>();
    for (const acc of overviewState.accounts) {
      const list = byProvider.get(acc.provider);
      if (list) list.push(acc);
      else byProvider.set(acc.provider, [acc]);
    }
    const withAccounts = sortedCards.filter((card) => (byProvider.get(card.provider)?.length ?? 0) > 0);
    const healthyEnabled = withAccounts.find((card) => card.enabled && card.healthyCount > 0);
    if (healthyEnabled) return healthyEnabled.provider;
    const anyEnabled = withAccounts.find((card) => card.enabled);
    if (anyEnabled) return anyEnabled.provider;
    return withAccounts[0]?.provider ?? '';
  }, [overviewState.accounts, overviewState.providers]);

  const pickAccountProviderRef = useRef(pickAvailableAccountProvider);
  pickAccountProviderRef.current = pickAvailableAccountProvider;

  const applyTarget = useCallback(
    (nextTab: ProvidersTabTarget, nextFocus?: ProvidersFocusTarget) => {
      const resolvedFocus: ProvidersFocusTarget = nextFocus ?? 'providers';
      setTab(nextTab);
      setFocusSection(resolvedFocus);
      if (nextTab === 'providers') {
        if (resolvedFocus === 'accounts') {
          setIssuesOnly(false);
          if (loadedRef.current) {
            setExpandedProvider(pickAccountProviderRef.current());
          }
          pendingFocusRef.current = 'accounts';
        } else {
          if (!wideRef.current) {
            setExpandedProvider('');
          }
          pendingFocusRef.current = 'providers';
        }
      } else {
        pendingFocusRef.current = null;
      }
    },
    [],
  );

  useEffect(() => {
    applyTarget(initialTab, initialFocus);
  }, [initialTab, initialFocus, targetNonce, applyTarget]);

  useEffect(() => {
    onStateChange?.({ tab, focusSection });
  }, [tab, focusSection, onStateChange]);

  useEffect(() => {
    if (tab !== 'providers' || !loaded) {
      return;
    }
    const pending = pendingFocusRef.current;
    if (!pending) {
      return;
    }
    if (pending === 'accounts') {
      setExpandedProvider(pickAccountProviderRef.current());
    }
    pendingFocusRef.current = null;
    const raf = window.requestAnimationFrame(() => {
      const el = pending === 'accounts' ? accountsSectionRef.current : poolSectionRef.current;
      el?.scrollIntoView({ block: 'nearest' });
      el?.focus({ preventScroll: true });
    });
    return () => window.cancelAnimationFrame(raf);
  }, [tab, loaded, focusSection]);

  useEffect(() => {
    registerHandle({ applyEvent, reload: loadOverview, openTab: applyTarget });
    return () => {
      registerHandle(null);
    };
  }, [registerHandle, applyEvent, loadOverview, applyTarget]);

  const providerName = useCallback(
    (provider: string) => {
      const card = overviewState.providers.find((item) => item.provider === provider);
      return card?.displayName ?? provider;
    },
    [overviewState.providers],
  );

  const accountsByProvider = useMemo(() => {
    const map = new Map<string, AccountInfo[]>();
    for (const account of overviewState.accounts) {
      const list = map.get(account.provider);
      if (list) {
        list.push(account);
      } else {
        map.set(account.provider, [account]);
      }
    }
    for (const list of map.values()) {
      list.sort((a, b) => (a.order_index !== b.order_index ? a.order_index - b.order_index : a.createdAt - b.createdAt));
    }
    return map;
  }, [overviewState.accounts]);

  const providerAvailability = useCallback(
    (provider: string, model: string): { label: string; tone: Tone } => {
      const card = overviewState.providers.find((item) => item.provider === provider);
      if (!card) {
        return { label: '渠道未知', tone: 'neutral' };
      }
      if (!card.enabled) {
        return { label: '渠道已停用', tone: 'neutral' };
      }
      const healthy = (accountsByProvider.get(provider) ?? []).filter(
        (account) => account.enabled && account.status === ACCOUNT_STATUS_OK,
      );
      if (!healthy.length) {
        return { label: '无正常登录账号', tone: 'warn' };
      }
      // JetHub 按上游模型 ID 过滤冷却，其他模型的限流不影响当前候选。
      const limited = healthy.every((account) =>
        readRateLimits(account.rateLimits).some((limit) => limit.model === model && limit.resetAt > now),
      );
      return limited ? { label: '模型限流', tone: 'warn' } : { label: '登录正常', tone: 'ok' };
    },
    [overviewState.providers, accountsByProvider, now],
  );

  const cards = useMemo(() => {
    const fallbackOrder = new Map(PROVIDER_IDS.map((id, index) => [id as string, index]));
    return [...overviewState.providers].sort((a, b) => {
      if (a.orderIndex !== b.orderIndex) {
        return a.orderIndex - b.orderIndex;
      }
      const indexA = fallbackOrder.get(a.provider) ?? PROVIDER_COUNT;
      const indexB = fallbackOrder.get(b.provider) ?? PROVIDER_COUNT;
      return indexA - indexB;
    });
  }, [overviewState.providers]);

  const pool = cards.map((card) => {
    const accounts = accountsByProvider.get(card.provider) ?? [];
    const health = providerHealth(card, accounts, now);
    const issue = card.enabled && (!!card.lastError || health.tone === 'warn' || health.tone === 'err');
    return { card, accounts, health, issue, quota: readCardQuota(card.quota) };
  });
  const issues = pool.filter((item) => item.issue);
  const healthyAccounts = cards.reduce((sum, card) => sum + (card.enabled ? card.healthyCount : 0), 0);
  /** 支持签到的供应商集合，余量页行内签到入口据此显示。 */
  const checkinProviders = useMemo(
    () => new Set(cards.filter((card) => card.supportsCheckin).map((card) => card.provider)),
    [cards],
  );

  /** 签到结果只带账号标识，昵称从总览账号表取；账号已被移除时退回脱敏标识。 */
  const accountLabels = useMemo(
    () => new Map(overviewState.accounts.map((account) => [account.id, maskNickname(account.nickname)])),
    [overviewState.accounts],
  );

  const toggleProvider = useCallback(
    async (card: ProviderCard, next: boolean) => {
      setBusyProvider(card.provider);
      try {
        await setProviderEnabled({ provider: card.provider, enabled: next });
        await loadOverview();
      } catch (err) {
        onNotify('切换渠道失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setBusyProvider('');
        }
      }
    },
    [loadOverview, onNotify],
  );

  const toggleSetting = useCallback(
    async (key: 'autoCheckin' | 'sessionBalance' | 'nativeSearch', next: boolean) => {
      setSettingsBusyKey(key);
      try {
        const res = await setProvidersSettings({ [key]: next });
        if (mountedRef.current) {
          setGlobalSettings(parseProvidersSettings(res));
        }
      } catch (err) {
        onNotify('更新全局开关失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setSettingsBusyKey('');
        }
      }
    },
    [onNotify],
  );

  const togglePermanentLock = useCallback(
    async (card: ProviderCard) => {
      const nextLocked = !card.permanent_locked;
      setLockBusyProvider(card.provider);
      try {
        const raw = await setPermanentLock({ provider: card.provider, locked: nextLocked });
        if (!mountedRef.current) {
          return;
        }
        const res = parsePermanentLockResult(raw);
        const daysText = res && (res.window_days ?? 0) > 0 ? `${res.window_days} 天内` : '';
        setNotice({
          tone: nextLocked ? 'accent' : 'ok',
          text: nextLocked
            ? `${card.displayName} 已开启永久积分锁：仅消耗${daysText}临期积分，保护永久积分不被误扣。`
            : `${card.displayName} 已解锁永久积分：恢复常规选号策略。`,
        });
        await loadOverview();
      } catch (err) {
        onNotify('切换永久积分锁失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setLockBusyProvider('');
        }
      }
    },
    [loadOverview, onNotify],
  );

  const runClaimOnboarding = useCallback(
    async (card: ProviderCard, accounts: readonly AccountInfo[]) => {
      if (accounts.length === 0) {
        setNotice({ tone: 'warn', text: `${card.displayName} 尚未添加账号，请先登录后再领取新手奖励。` });
        return;
      }
      setOnboardingBusyProvider(card.provider);
      let claimedCount = 0;
      let alreadyCount = 0;
      let failedCount = 0;
      let totalAmount = 0;
      let unit = '';
      let firstErr = '';
      try {
        for (const acc of accounts) {
          try {
            const raw = await claimOnboarding({ provider: card.provider, accountId: acc.id });
            const res = parseOnboardingClaimResult(raw);
            if (!res) {
              continue;
            }
            if (res.error && res.error !== '') {
              failedCount += 1;
              if (firstErr === '') {
                firstErr = res.error;
              }
            } else if (res.claimed) {
              claimedCount += 1;
              totalAmount += res.amount;
              if (res.unit !== '') {
                unit = res.unit;
              }
            } else if (res.alreadyClaimed) {
              alreadyCount += 1;
            }
          } catch (err) {
            failedCount += 1;
            if (firstErr === '') {
              firstErr = errorText(err);
            }
          }
        }
        if (!mountedRef.current) {
          return;
        }
        const parts: string[] = [];
        if (claimedCount > 0) {
          parts.push(`新领 ${claimedCount} 个账号${totalAmount > 0 ? `（共 ${formatAmount(totalAmount)}${unit ? ` ${unit}` : ''}）` : ''}`);
        }
        if (alreadyCount > 0) {
          parts.push(`已领过 ${alreadyCount} 个`);
        }
        if (failedCount > 0) {
          parts.push(`失败 ${failedCount} 个${firstErr ? `：${firstErr}` : ''}`);
        }
        setNotice({
          tone: failedCount > 0 ? 'warn' : claimedCount > 0 ? 'ok' : 'neutral',
          text: `${card.displayName} 新手奖励：${parts.join(' · ') || '无可领取项目'}。`,
        });
        await loadOverview();
      } finally {
        if (mountedRef.current) {
          setOnboardingBusyProvider('');
        }
      }
    },
    [loadOverview],
  );

  const commitProviderOrder = useCallback(
    async (groupEnabled: boolean, sourceId: string, targetId: string, position: 'before' | 'after') => {
      const enabledIds = cards.filter((c) => c.enabled).map((c) => c.provider);
      const disabledIds = cards.filter((c) => !c.enabled).map((c) => c.provider);
      const groupIds = groupEnabled ? enabledIds : disabledIds;
      const nextGroupIds = orderAfterDrop(groupIds, sourceId, targetId, position);
      if (nextGroupIds === null) {
        return;
      }
      const nextAllIds = groupEnabled ? [...nextGroupIds, ...disabledIds] : [...enabledIds, ...nextGroupIds];
      const indexById = new Map(nextAllIds.map((id, idx) => [id, idx]));
      const snapshot = overviewRef.current.providers;

      setOverviewState((prev) => ({
        ...prev,
        providers: prev.providers.map((item) => ({
          ...item,
          orderIndex: indexById.get(item.provider) ?? item.orderIndex,
        })),
      }));
      setReorderingProviders(true);
      try {
        await setProviderOrder({ providers: nextAllIds });
        await loadOverview();
      } catch (err) {
        if (mountedRef.current) {
          setOverviewState((prev) => ({ ...prev, providers: snapshot }));
          onNotify('保存供应商顺序失败', errorText(err));
        }
      } finally {
        if (mountedRef.current) {
          setReorderingProviders(false);
        }
      }
    },
    [cards, loadOverview, onNotify],
  );

  const commitAccountOrder = useCallback(
    async (provider: string, sourceId: string, targetId: string, position: 'before' | 'after') => {
      const providerAccounts = accountsByProvider.get(provider) ?? [];
      const currentIds = providerAccounts.map((acc) => acc.id);
      const nextIds = orderAfterDrop(currentIds, sourceId, targetId, position);
      if (nextIds === null) {
        return;
      }
      const indexById = new Map(nextIds.map((id, idx) => [id, idx]));
      const snapshot = overviewRef.current.accounts;

      setOverviewState((prev) => ({
        ...prev,
        accounts: prev.accounts.map((acc) =>
          acc.provider === provider
            ? { ...acc, order_index: indexById.get(acc.id) ?? acc.order_index }
            : acc,
        ),
      }));
      setReorderingAccounts(true);
      try {
        await reorderAccounts({ provider, accountIds: nextIds });
        await loadOverview();
      } catch (err) {
        if (mountedRef.current) {
          setOverviewState((prev) => ({ ...prev, accounts: snapshot }));
          onNotify('保存账号优先级失败', errorText(err));
        }
      } finally {
        if (mountedRef.current) {
          setReorderingAccounts(false);
        }
      }
    },
    [accountsByProvider, loadOverview, onNotify],
  );

  const runTestAccount = useCallback(
    async (account: AccountInfo) => {
      setBusyAccount(account.id);
      try {
        const raw = await testAccount({ accountId: account.id });
        if (!mountedRef.current) {
          return;
        }
        const res = parseAccountTestResult(raw);
        setTestResults((prev) => ({ ...prev, [account.id]: res }));
        setNotice({
          tone: res.ok ? 'ok' : 'err',
          text: res.ok
            ? `${maskNickname(account.nickname)} 推理测试通过（${res.latency_ms} ms）：${res.reply.trim() || '（空回复）'}`
            : `${maskNickname(account.nickname)} 推理测试失败：${res.error || '未知错误'}`,
        });
      } catch (err) {
        onNotify('测试账号失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setBusyAccount('');
        }
      }
    },
    [onNotify],
  );

  const runRetestAccount = useCallback(
    async (account: AccountInfo) => {
      setBusyAccount(account.id);
      try {
        const raw = await retestAccount({ accountId: account.id });
        if (!mountedRef.current) {
          return;
        }
        const res = parseAccountRetestResult(raw);
        const failItem = res.items.find((item) => !item.ok);
        setNotice({
          tone: failItem ? 'warn' : res.clearedCount > 0 ? 'ok' : 'neutral',
          text:
            res.items.length === 0
              ? `${maskNickname(account.nickname)} 当前没有生效中的限流记录。`
              : `${maskNickname(account.nickname)} 重测完成：测试 ${res.items.length} 个模型，解除限流 ${res.clearedCount} 个${failItem?.error ? `（${failItem.modelId}：${failItem.error}）` : ''}。`,
        });
        await loadOverview();
      } catch (err) {
        onNotify('重测限流失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setBusyAccount('');
        }
      }
    },
    [loadOverview, onNotify],
  );

  const runResetAccountLimits = useCallback(
    async (account: AccountInfo) => {
      setBusyAccount(account.id);
      try {
        const raw = await resetAccount({ accountId: account.id });
        if (!mountedRef.current) {
          return;
        }
        const res = parseAccountResetResult(raw);
        setNotice({
          tone: res.clearedCount > 0 ? 'ok' : 'neutral',
          text: `${maskNickname(account.nickname)} 已直接清除 ${res.clearedCount} 条限流冷却记录。`,
        });
        await loadOverview();
      } catch (err) {
        onNotify('重置限流失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setBusyAccount('');
        }
      }
    },
    [loadOverview, onNotify],
  );

  const runRetestProvider = useCallback(
    async (card: ProviderCard) => {
      if (!window.confirm(`将对「${card.displayName}」当前处于限流冷却的账号发送最小真实对话请求以验证是否恢复（会消耗少量额度），继续吗？`)) {
        return;
      }
      setBulkLimitBusyProvider(card.provider);
      try {
        const raw = await retestAccount({ provider: card.provider });
        if (!mountedRef.current) {
          return;
        }
        const res = parseAccountRetestResult(raw);
        const failed = res.items.filter((item) => !item.ok);
        setNotice({
          tone: failed.length > 0 ? 'warn' : res.clearedCount > 0 ? 'ok' : 'neutral',
          text:
            res.items.length === 0
              ? `${card.displayName} 当前没有生效中的限流账号。`
              : `${card.displayName} 重测全部限流：共测 ${res.items.length} 项，解除 ${res.clearedCount} 项，仍受限 ${failed.length} 项。`,
        });
        await loadOverview();
      } catch (err) {
        onNotify('重测全部限流失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setBulkLimitBusyProvider('');
        }
      }
    },
    [loadOverview, onNotify],
  );

  const runResetProviderLimits = useCallback(
    async (card: ProviderCard) => {
      setBulkLimitBusyProvider(card.provider);
      try {
        const raw = await resetAccount({ provider: card.provider });
        if (!mountedRef.current) {
          return;
        }
        const res = parseAccountResetResult(raw);
        setNotice({
          tone: res.clearedCount > 0 ? 'ok' : 'neutral',
          text: `${card.displayName} 已重置全部限流：共清除 ${res.clearedCount} 条冷却记录。`,
        });
        await loadOverview();
      } catch (err) {
        onNotify('重置全部限流失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setBulkLimitBusyProvider('');
        }
      }
    },
    [loadOverview, onNotify],
  );

  const openProxyModal = useCallback((account: AccountInfo) => {
    setProxyTarget(account);
    setProxyUrlInput(account.proxy_url.includes('*') ? '' : account.proxy_url);
    setProxyError('');
  }, []);

  const saveProxy = useCallback(
    async (nextUrl: string) => {
      if (!proxyTarget) {
        return;
      }
      setProxySaving(true);
      setProxyError('');
      try {
        await setAccountProxy({ accountId: proxyTarget.id, proxyUrl: nextUrl.trim() });
        if (!mountedRef.current) {
          return;
        }
        const label = maskNickname(proxyTarget.nickname);
        setProxyTarget(null);
        setNotice({
          tone: 'ok',
          text: nextUrl.trim() === '' ? `已清空账号 ${label} 的独立出口代理。` : `已更新账号 ${label} 的独立出口代理。`,
        });
        await loadOverview();
      } catch (err) {
        if (mountedRef.current) {
          setProxyError(errorText(err));
        }
      } finally {
        if (mountedRef.current) {
          setProxySaving(false);
        }
      }
    },
    [loadOverview, proxyTarget],
  );

  const refreshAll = useCallback(async () => {
    setRefreshingAll(true);
    try {
      const res = await refreshAllProviders({ provider: '' });
      setNotice({
        tone: res.failed > 0 ? 'warn' : 'ok',
        text: `批量续期完成：共 ${res.total} 个账号，成功 ${res.succeeded}，失败 ${res.failed}，跳过 ${res.skipped}。`,
      });
      await loadOverview();
    } catch (err) {
      onNotify('全部刷新失败', errorText(err));
    } finally {
      if (mountedRef.current) {
        setRefreshingAll(false);
      }
    }
  }, [loadOverview, onNotify]);

  const runCheckin = useCallback(
    async (provider: string) => {
      setCheckingProvider(provider);
      setCheckin({ open: true, running: true, title: `${providerName(provider)} · 签到`, result: null, error: '' });
      try {
        const res = await providersCheckin({ provider, accountId: '' });
        if (!mountedRef.current) {
          return;
        }
        setCheckin((prev) => ({ ...prev, running: false, result: res }));
        await loadOverview();
      } catch (err) {
        if (mountedRef.current) {
          setCheckin((prev) => ({ ...prev, running: false, error: errorText(err) }));
        }
      } finally {
        if (mountedRef.current) {
          setCheckingProvider('');
        }
      }
    },
    [loadOverview, providerName],
  );

  const runCheckinAll = useCallback(async () => {
    setCheckin({ open: true, running: true, title: '一键签到', result: null, error: '' });
    try {
      const res = await providersCheckinAll({});
      if (!mountedRef.current) {
        return;
      }
      setCheckin((prev) => ({ ...prev, running: false, result: res }));
      await loadOverview();
    } catch (err) {
      if (mountedRef.current) {
        setCheckin((prev) => ({ ...prev, running: false, error: errorText(err) }));
      }
    }
  }, [loadOverview]);

  const closeCheckin = useCallback(() => {
    setCheckin({ open: false, running: false, title: '', result: null, error: '' });
  }, []);

  const startLogin = useCallback(
    async (provider: string, accountId: string) => {
      try {
        const ticket = await startAccountLogin({ provider, accountId });
        if (!mountedRef.current) {
          return;
        }
        setCancelling(false);
        const buffered = loginBufferRef.current.get(ticket.loginId) ?? [];
        setLogin({ loginId: ticket.loginId, provider, accountId, steps: buffered });
      } catch (err) {
        onNotify('启动登录失败', errorText(err));
      }
    },
    [onNotify],
  );

  const cancelLogin = useCallback(async () => {
    const current = loginRef.current;
    if (current === null) {
      return;
    }
    setCancelling(true);
    try {
      await cancelAccountLogin({ loginId: current.loginId });
    } catch (err) {
      onNotify('取消登录失败', errorText(err));
    } finally {
      if (mountedRef.current) {
        setCancelling(false);
      }
    }
  }, [onNotify]);

  const closeLogin = useCallback(() => {
    const current = loginRef.current;
    if (current !== null) {
      loginBufferRef.current.delete(current.loginId);
    }
    setLogin(null);
    void loadOverview();
  }, [loadOverview]);

  const runAccountAction = useCallback(
    async (account: AccountInfo, action: 'refresh' | 'probe') => {
      setBusyAccount(account.id);
      try {
        const res = action === 'refresh'
          ? await refreshAccount({ accountId: account.id })
          : await probeAccount({ accountId: account.id });
        setNotice({
          tone: res.status === REFRESH_STATUS_OK ? 'ok' : res.status === REFRESH_STATUS_SKIPPED ? 'warn' : 'err',
          text: `${maskNickname(account.nickname)}：${res.message}`,
        });
        await loadOverview();
      } catch (err) {
        onNotify(action === 'refresh' ? '续期失败' : '探测额度失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setBusyAccount('');
        }
      }
    },
    [loadOverview, onNotify],
  );

  const toggleAccount = useCallback(
    async (account: AccountInfo, next: boolean) => {
      setBusyAccount(account.id);
      try {
        await setAccountEnabled({ accountId: account.id, enabled: next });
        await loadOverview();
      } catch (err) {
        onNotify('切换账号失败', errorText(err));
      } finally {
        if (mountedRef.current) {
          setBusyAccount('');
        }
      }
    },
    [loadOverview, onNotify],
  );

  const confirmDelete = useCallback(async () => {
    const target = deleteTarget;
    if (target === null) {
      return;
    }
    setDeleting(true);
    try {
      await deleteAccount({ accountId: target.id });
      setNotice({ tone: 'ok', text: `已移除账号 ${maskNickname(target.nickname)}。` });
      setDeleteTarget(null);
      await loadOverview();
    } catch (err) {
      onNotify('移除账号失败', errorText(err));
    } finally {
      if (mountedRef.current) {
        setDeleting(false);
      }
    }
  }, [deleteTarget, loadOverview, onNotify]);

  const openImport = useCallback(async () => {
    setImportState({ open: true, loading: true, running: false, preview: null, result: null, error: '' });
    try {
      const res = await previewMigrate();
      if (!mountedRef.current) {
        return;
      }
      setImportState({ open: true, loading: false, running: false, preview: parseMigratePreview(res), result: null, error: '' });
    } catch (err) {
      if (mountedRef.current) {
        setImportState({ open: true, loading: false, running: false, preview: null, result: null, error: errorText(err) });
      }
    }
  }, []);

  const runImport = useCallback(async () => {
    setImportState((prev) => ({ ...prev, running: true, error: '' }));
    try {
      const res = await runMigrate({ dryRun: false });
      if (!mountedRef.current) {
        return;
      }
      setImportState((prev) => ({ ...prev, running: false, result: parseMigrateRun(res) }));
      await loadOverview();
    } catch (err) {
      if (mountedRef.current) {
        setImportState((prev) => ({ ...prev, running: false, error: errorText(err) }));
      }
    }
  }, [loadOverview]);

  const closeImport = useCallback(() => {
    setImportState({ open: false, loading: false, running: false, preview: null, result: null, error: '' });
  }, []);

  const saveAggregate = useCallback(async (params: AggregateUpdateParams) => {
    setAggregateSaving(true);
    try {
      const parsed = parseAggregateResult(await updateAggregate(params));
      if (!mountedRef.current) return;
      setDraft(draftFromParsed(parsed));
      setCatalogModels(parsed.models);
      setAggregateError('');
    } catch (err) {
      if (mountedRef.current) setAggregateError(errorText(err));
    } finally {
      if (mountedRef.current) setAggregateSaving(false);
    }
  }, []);

  /**
   * 按 JetHub 四行表执行门控写入：
   * - clear_rejected：调用 S08 的 clear_rejected 端点，用返回的两张表校正后强制重拉目录；
   * - set_allowed / set_rejected：先从服务端读取最新配置，只提交对应的单张表，绝不动另一张表。
   */
  const applyCandidateAction = useCallback(async (action: CandidateToggleAction) => {
    setAggregateSaving(true);
    try {
      if (action.kind === 'clear_rejected') {
        const res = parseAggregateRejectionsResult(
          await clearAggregateRejected({ canonicalId: action.canonicalId, provider: action.provider }),
        );
        if (!mountedRef.current) return;
        setDraft((prev) =>
          prev
            ? {
                ...prev,
                rejections: readFlagTable(res.rejections),
                allowed: readFlagTable(res.allowed),
              }
            : prev,
        );
        setAggregateError('');
        await loadAggregate({ force: true, keepNotice: true });
        return;
      }
      const latest = parseAggregateResult(await getAggregate());
      if (action.kind === 'set_allowed') {
        const allowed = updateAllowedFlag(
          readFlagTable(latest.allowed),
          action.canonicalId,
          action.provider,
          action.realId,
          action.allowed,
        );
        const saved = parseAggregateResult(await updateAggregate({ allowed }));
        if (!mountedRef.current) return;
        setDraft(draftFromParsed(saved));
        setCatalogModels(saved.models);
        setAggregateError('');
        return;
      }
      const rejections = addRejectionFlag(
        readFlagTable(latest.rejections),
        action.canonicalId,
        action.provider,
        action.realId,
      );
      const saved = parseAggregateResult(await updateAggregate({ rejections }));
      if (!mountedRef.current) return;
      setDraft(draftFromParsed(saved));
      setCatalogModels(saved.models);
      setAggregateError('');
    } catch (err) {
      if (mountedRef.current) setAggregateError(errorText(err));
    } finally {
      if (mountedRef.current) setAggregateSaving(false);
    }
  }, [loadAggregate]);

  /** 设置或恢复手工合并，走 S08 的 set_merge 端点并带 fromCanonicalId 迁移归属。 */
  const applyAggregateMerge = useCallback(async (
    provider: string,
    realId: string,
    target: string | null,
    fromCanonicalId: string,
  ) => {
    setAggregateSaving(true);
    try {
      const tables = parseAggregateTablesResult(
        await setAggregateMerge({
          provider,
          realId,
          target: target ?? '',
          fromCanonicalId,
        }),
      );
      if (!mountedRef.current) return;
      setDraft((prev) =>
        prev
          ? {
              ...prev,
              merges: readMergeTable(tables.merges),
              rejections: readFlagTable(tables.rejections),
              allowed: readFlagTable(tables.allowed),
              order: readOrderTable(tables.order),
            }
          : prev,
      );
      setAggregateError('');
      await loadAggregate({ force: true, keepNotice: true });
    } catch (err) {
      if (mountedRef.current) setAggregateError(errorText(err));
    } finally {
      if (mountedRef.current) setAggregateSaving(false);
    }
  }, [loadAggregate]);

  /** 清空全部手工合并规则，走 S08 的 clear_merges 端点并用四张表校正草稿。 */
  const handleClearMerges = useCallback(async () => {
    setAggregateSaving(true);
    try {
      const tables = parseAggregateTablesResult(await clearAggregateMerges({}));
      if (!mountedRef.current) return;
      setDraft((prev) =>
        prev
          ? {
              ...prev,
              merges: readMergeTable(tables.merges),
              rejections: readFlagTable(tables.rejections),
              allowed: readFlagTable(tables.allowed),
              order: readOrderTable(tables.order),
            }
          : prev,
      );
      setAggregateError('');
      await loadAggregate({ force: true, keepNotice: true });
    } catch (err) {
      if (mountedRef.current) setAggregateError(errorText(err));
    } finally {
      if (mountedRef.current) setAggregateSaving(false);
    }
  }, [loadAggregate]);

  /** 一键拒绝非临期：调用 S08 的 reject_non_expiring，用 cleared 与 allowed 校正草稿并保留提示。 */
  const handleRejectNonExpiring = useCallback(async () => {
    setAggregateRejectBusy(true);
    try {
      const res = parseAggregateRejectNonExpiringResult(await rejectNonExpiringAggregate());
      if (!mountedRef.current) return;
      setDraft((prev) => (prev ? { ...prev, allowed: readFlagTable(res.allowed) } : prev));
      setAggregateError('');
      setAggregateNotice(
        res.cleared === 0
          ? '没有需要恢复的候选：无临期积分的渠道本来就都在「默认不参与」状态。'
          : `已把 ${res.cleared} 条候选恢复为「默认不参与轮换」。`,
      );
      await loadAggregate({ force: true, keepNotice: true });
    } catch (err) {
      if (mountedRef.current) setAggregateError(`恢复默认失败：${errorText(err)}`);
    } finally {
      if (mountedRef.current) setAggregateRejectBusy(false);
    }
  }, [loadAggregate]);

  const commitDraftOrder = useCallback((modelKey: string, nextOrder: readonly string[]) => {
    if (!draft) return;
    const order = { ...draft.order, [modelKey]: [...nextOrder] };
    void saveAggregate({ order });
  }, [draft, saveAggregate]);

  const handleDropCandidate = useCallback(
    (
      modelKey: string,
      sourceKey: string,
      targetKey: string,
      position: 'before' | 'after',
      order: readonly string[],
    ) => {
      const nextOrder = orderAfterDrop(order, sourceKey, targetKey, position);
      if (nextOrder === null) {
        return;
      }
      commitDraftOrder(modelKey, nextOrder);
    },
    [commitDraftOrder],
  );

  const logProviderOptions = useMemo(
    () => [
      { value: '', label: '全部供应商' },
      ...PROVIDER_IDS.map((id) => ({ value: id as string, label: providerName(id) })),
      { value: MIGRATE_PROVIDER, label: '导入标记' },
    ],
    [providerName],
  );

  const visiblePool = issuesOnly ? issues : pool;
  const enabledPool = visiblePool.filter((item) => item.card.enabled);
  const disabledPool = visiblePool.filter((item) => !item.card.enabled);
  const totalAccountsCount = overviewState.accounts.length;
  const focused = visiblePool.find(({ card }) => card.provider === expandedProvider)
    ?? (focusSection === 'accounts' && totalAccountsCount === 0
      ? undefined
      : visiblePool.find((item) => item.card.enabled && item.card.healthyCount > 0 && item.accounts.length > 0)
        ?? visiblePool.find((item) => item.accounts.length > 0)
        ?? visiblePool.find((item) => item.issue)
        ?? visiblePool[0]);
  const renderAccounts = (card: ProviderCard, accounts: AccountInfo[]) => {
    const bulkBusy = bulkLimitBusyProvider === card.provider;
    const hasActiveLimits = accounts.some((acc) => isRateLimited(acc, now));
    const hasAnyLimits = accounts.some((acc) => readRateLimits(acc.rateLimits).length > 0);
    const dragEnabled = accounts.length >= 2 && !reorderingAccounts && busyAccount === '';
    return (
      <div
        ref={!wide && focusSection === 'accounts' ? (el) => { accountsSectionRef.current = el; } : undefined}
        tabIndex={!wide && focusSection === 'accounts' ? -1 : undefined}
        data-focus-target={!wide && focusSection === 'accounts' ? 'accounts' : undefined}
        className={[
          'ma-providers__accounts',
          !wide && focusSection === 'accounts' ? 'ma-providers__section--focused' : '',
        ].filter(Boolean).join(' ')}
      >
        <div className="ma-providers__accounts-head">
          <strong>账号管理 · {accounts.length}</strong>
          {accounts.length > 1 && (
            <span className="ma-providers__accounts-hint" title="拖动调整账号顺序，实际选号还受余额、会话分散和模型限流影响">
              拖动调整账号顺序
            </span>
          )}
          <div className="ma-providers__accounts-tools">
            <Button
              size="sm"
              variant="secondary"
              icon={<RefreshCw size={12} />}
              loading={bulkBusy}
              disabled={accounts.length === 0 || !hasActiveLimits || bulkBusy}
              title={hasActiveLimits ? '对本供应商全部生效限流账号发真实请求验证是否恢复' : '当前没有生效中的限流账号'}
              onClick={() => void runRetestProvider(card)}
            >
              重测全部限流
            </Button>
            <Button
              size="sm"
              variant="secondary"
              disabled={accounts.length === 0 || !hasAnyLimits || bulkBusy}
              title={hasAnyLimits ? '无网络请求直接清除本供应商全部限流冷却记录' : '当前无限流记录'}
              onClick={() => void runResetProviderLimits(card)}
            >
              重置全部限流
            </Button>
          </div>
        </div>
        {!accounts.length && (
          <div className="ma-providers__placeholder">
            <span>{card.displayName} 尚未配置账号</span>
            <Button size="sm" variant="primary" icon={<Key size={13} />} onClick={() => void startLogin(card.provider, '')}>
              登录并添加账号
            </Button>
          </div>
        )}
        {accounts.map((account, index) => (
          <AccountRow
            key={account.id}
            account={account}
            index={index}
            totalInProvider={accounts.length}
            windowDays={overviewState.expiringWindowDays}
            now={now}
            busy={busyAccount === account.id || bulkBusy}
            testResult={testResults[account.id]}
            dragEnabled={dragEnabled}
            isDragging={draggingAccount?.id === account.id}
            isDropTarget={
              dropAccountTarget?.id === account.id &&
              draggingAccount !== null &&
              draggingAccount.provider === card.provider &&
              draggingAccount.id !== account.id
            }
            dropPosition={dropAccountTarget?.pos ?? 'before'}
            onDragStart={(event) => {
              // 供应商在外层监听拖动事件，冒泡会同时启动供应商排序。
              event.stopPropagation();
              setDraggingAccount({ id: account.id, provider: card.provider });
              try {
                event.dataTransfer.setData('text/plain', account.id);
              } catch {
                // 忽略部分 WebView2 环境下的 dataTransfer 限制
              }
              event.dataTransfer.effectAllowed = 'move';
            }}
            onDragEnd={() => {
              setDraggingAccount(null);
              setDropAccountTarget(null);
            }}
            onDragOver={(event) => {
              if (!draggingAccount || draggingAccount.provider !== card.provider || draggingAccount.id === account.id) {
                return;
              }
              event.preventDefault();
              event.dataTransfer.dropEffect = 'move';
              const nextPos = dropPositionFromPointer(event.clientY, event.currentTarget.getBoundingClientRect());
              setDropAccountTarget((prev) =>
                prev && prev.id === account.id && prev.pos === nextPos ? prev : { id: account.id, pos: nextPos },
              );
            }}
            onDrop={(event) => {
              event.preventDefault();
              const source = draggingAccount;
              const targetPos = dropPositionFromPointer(event.clientY, event.currentTarget.getBoundingClientRect());
              setDraggingAccount(null);
              setDropAccountTarget(null);
              if (!source || source.provider !== card.provider || source.id === account.id) {
                return;
              }
              void commitAccountOrder(card.provider, source.id, account.id, targetPos);
            }}
            onClearTestResult={(accountId) =>
              setTestResults((prev) => {
                const next = { ...prev };
                delete next[accountId];
                return next;
              })
            }
            onLogin={(target) => void startLogin(target.provider, target.id)}
            onRefresh={(target) => void runAccountAction(target, 'refresh')}
            onProbe={(target) => void runAccountAction(target, 'probe')}
            onTest={(target) => void runTestAccount(target)}
            onRetest={(target) => void runRetestAccount(target)}
            onResetLimits={(target) => void runResetAccountLimits(target)}
            onOpenProxy={(target) => openProxyModal(target)}
            onToggle={(target, next) => void toggleAccount(target, next)}
            onDelete={(target) => setDeleteTarget(target)}
          />
        ))}
      </div>
    );
  };

  const gateway = overviewState.gateway;
  const gatewayBadge: { label: string; tone: Tone } = gateway.running
    ? { label: '运行中', tone: 'ok' }
    : gateway.enabled
      ? { label: '启动失败', tone: 'err' }
      : { label: '未启用', tone: 'neutral' };

  return (
    <div ref={paneRef} className="ma-providers">
      <header className="ma-providers__topbar">
        <nav className="ma-providers__tabs" role="tablist" aria-label="渠道中心分页">
          {TABS.map((item) => (
            <button
              key={item.key}
              type="button"
              role="tab"
              aria-selected={tab === item.key}
              className={['ma-providers__tab', tab === item.key ? 'ma-providers__tab--active' : ''].filter(Boolean).join(' ')}
              onClick={() => {
                setTab(item.key);
                if (item.key === 'providers') {
                  setFocusSection('providers');
                }
              }}
            >
              {item.label}
            </button>
          ))}
        </nav>
        <div className="ma-providers__quick">
          <Button
            size="sm"
            variant="secondary"
            icon={<Layers size={13} />}
            onClick={() => setModelModalProvider('')}
          >
            模型中心
          </Button>
          <Button
            size="sm"
            variant="secondary"
            icon={<Terminal size={13} />}
            title="打开本地网关管理：启停、局域网访问、API Key、模型与思考档位清单"
            onClick={() => {
              setGatewayOpen(true);
              void refreshGatewayStatus();
            }}
          >
            网关
          </Button>
          <Button
            size="sm"
            variant="secondary"
            icon={<Download size={13} />}
            onClick={() => setBackupOpen(true)}
          >
            备份 / 恢复
          </Button>
          <Button
            size="sm"
            variant={overviewState.accounts.length ? 'secondary' : 'primary'}
            icon={<Plus size={13} />}
            onClick={() => void openImport()}
          >
            导入配置
          </Button>
        </div>
      </header>

      <div className="ma-providers__scroll">
        {note !== '' && (
          <div className="ma-providers__notice ma-providers__notice--err">
            <AlertTriangle size={14} />
            <span>{note}</span>
          </div>
        )}
        {notice !== null && (
          <div className={`ma-providers__notice ma-providers__notice--${notice.tone}`}>
            <span>{notice.text}</span>
            <button type="button" className="ma-providers__notice-close" aria-label="关闭提示" onClick={() => setNotice(null)}>
              <X size={13} />
            </button>
          </div>
        )}

        {gateway.error !== '' && (
          <div className="ma-providers__notice ma-providers__notice--err">
            <AlertTriangle size={14} />
            <span>本地网关启动失败：{gateway.error}</span>
          </div>
        )}

        {tab === 'official' && <OfficialEndpointsTab onNotify={onNotify} />}
        {tab === 'balances' && (
          <BalanceOverviewTab
            reloadToken={reloadToken}
            onNotify={onNotify}
            onCheckin={async (provider) => {
              await runCheckin(provider);
            }}
            onCheckinAll={runCheckinAll}
            checkingAll={checkin.running && checkin.title === '一键签到'}
            checkinProviders={checkinProviders}
            checkingProvider={checkingProvider}
          />
        )}
        {tab === 'providers' && (
          <div className="ma-providers__workspace">
            <section
              ref={(el) => { poolSectionRef.current = el; }}
              tabIndex={-1}
              data-focus-target={focusSection === 'providers' ? 'providers' : undefined}
              className={[
                'ma-providers__pool',
                focusSection === 'providers' ? 'ma-providers__section--focused' : '',
              ].filter(Boolean).join(' ')}
              aria-label="供应商列表"
            >
              <div className="ma-providers__pool-bar">
                <div className="ma-providers__global-settings" role="group" aria-label="渠道策略开关">
                  <label className="ma-providers__global-switch" title="每天定时自动对支持签到的渠道执行签到">
                    <ToggleSwitch
                      checked={globalSettings.autoCheckin}
                      label="每日自动签到"
                      disabled={settingsBusyKey === 'autoCheckin'}
                      onChange={(next) => void toggleSetting('autoCheckin', next)}
                    />
                    <span>每日自动签到</span>
                  </label>
                  <label className="ma-providers__global-switch" title="按会话身份分散选用不同账号，降低单号并发风控">
                    <ToggleSwitch
                      checked={globalSettings.sessionBalance}
                      label="会话分散"
                      disabled={settingsBusyKey === 'sessionBalance'}
                      onChange={(next) => void toggleSetting('sessionBalance', next)}
                    />
                    <span>会话分散</span>
                  </label>
                  <label className="ma-providers__global-switch" title="启用支持渠道的原生联网搜索能力">
                    <ToggleSwitch
                      checked={globalSettings.nativeSearch}
                      label="渠道原生搜索"
                      disabled={settingsBusyKey === 'nativeSearch'}
                      onChange={(next) => void toggleSetting('nativeSearch', next)}
                    />
                    <span>渠道原生搜索</span>
                  </label>
                </div>
                <span className="ma-providers__spacer" />
                <Button
                  size="sm"
                  variant="secondary"
                  icon={<Check size={13} />}
                  loading={checkin.running && checkin.title === '一键签到'}
                  onClick={() => void runCheckinAll()}
                >
                  一键签到
                </Button>
                <Button
                  size="sm"
                  variant="secondary"
                  icon={<RefreshCw size={13} />}
                  loading={refreshingAll || loading}
                  onClick={() => void refreshAll()}
                >
                  刷新
                </Button>
              </div>
              {!wide && focusSection === 'accounts' && loaded && totalAccountsCount === 0 && (
                <div
                  ref={(el) => { accountsSectionRef.current = el; }}
                  tabIndex={-1}
                  data-focus-target="accounts"
                  className="ma-providers__empty ma-providers__accounts-empty ma-providers__section--focused"
                >
                  <span className="ma-providers__empty-icon"><Plug size={20} /></span>
                  <strong className="ma-providers__empty-title">暂无可用账号</strong>
                  <span className="ma-providers__empty-desc">当前尚未配置任何供应商账号，请在下方选择供应商后点击「添加账号」。</span>
                </div>
              )}
              <div className="ma-providers__overview">
                <div>
                  <strong>{healthyAccounts}</strong> 个账号登录正常
                  <span>已启用 {cards.filter((card) => card.enabled).length} / {cards.length} 家供应商</span>
                </div>
                <button
                  type="button"
                  aria-pressed={issuesOnly}
                  onClick={() => setIssuesOnly(!issuesOnly)}
                >
                  <AlertTriangle size={14} /> 需关注 {issues.length}
                </button>
                <button
                  type="button"
                  onClick={() => setTab('usage')}
                  title={`输入 ${formatTokens(overviewState.todayUsage.inputTokens)} · 输出 ${formatTokens(overviewState.todayUsage.outputTokens)}`}
                >
                  今日 {formatTokens(totalTokens(overviewState.todayUsage))} Token · {formatCount(overviewState.todayUsage.requests)} 次请求
                  <ChevronRight size={13} />
                </button>
              </div>
              {!cards.length ? (
                <div className="ma-providers__placeholder">{loading || !loaded ? '正在读取供应商…' : '暂无供应商数据'}</div>
              ) : issuesOnly && !issues.length ? (
                <div className="ma-providers__placeholder">
                  暂无需要处理的异常
                  <Button size="sm" onClick={() => setIssuesOnly(false)}>显示全部</Button>
                </div>
              ) : (
                [
                  { key: 'enabled', label: '已启用', items: enabledPool, groupEnabled: true },
                  { key: 'disabled', label: '已停用', items: disabledPool, groupEnabled: false },
                ]
                  .filter((group) => group.items.length > 0)
                  .map((group) => {
                    const groupDragEnabled =
                      !reorderingProviders &&
                      busyProvider === '' &&
                      cards.filter((c) => c.enabled === group.groupEnabled).length >= 2;
                    return (
                      <div key={group.key} className="ma-providers__group">
                        <div
                          className="ma-providers__group-header"
                          title={groupDragEnabled ? '组内拖动调整展示顺序' : undefined}
                        >
                          <span>{group.label} · {group.items.length}</span>
                        </div>
                        {group.items.map(({ card, accounts, health, quota }) => {
                          const expanded = (wide ? focused?.card.provider : expandedProvider) === card.provider;
                          const isDraggingThis = draggingProvider?.id === card.provider;
                          const isDropThis =
                            dropProviderTarget?.id === card.provider &&
                            draggingProvider !== null &&
                            draggingProvider.enabled === card.enabled &&
                            draggingProvider.id !== card.provider;
                          const lockBusy = lockBusyProvider === card.provider;
                          const onboardingBusy = onboardingBusyProvider === card.provider;
                          return (
                            <article
                              key={card.provider}
                              className="ma-providers__provider"
                              data-dragging={isDraggingThis ? 'true' : undefined}
                              data-drop-before={isDropThis && dropProviderTarget?.pos === 'before' ? 'true' : undefined}
                              data-drop-after={isDropThis && dropProviderTarget?.pos === 'after' ? 'true' : undefined}
                              onDragStart={(event) => {
                                if (!groupDragEnabled) {
                                  return;
                                }
                                setDraggingProvider({ id: card.provider, enabled: card.enabled });
                                try {
                                  event.dataTransfer.setData('text/plain', card.provider);
                                } catch {
                                  // 忽略
                                }
                                event.dataTransfer.effectAllowed = 'move';
                              }}
                              onDragEnd={() => {
                                setDraggingProvider(null);
                                setDropProviderTarget(null);
                              }}
                              onDragOver={(event) => {
                                if (
                                  !draggingProvider ||
                                  draggingProvider.enabled !== card.enabled ||
                                  draggingProvider.id === card.provider
                                ) {
                                  return;
                                }
                                event.preventDefault();
                                event.dataTransfer.dropEffect = 'move';
                                const nextPos = dropPositionFromPointer(
                                  event.clientY,
                                  event.currentTarget.getBoundingClientRect(),
                                );
                                setDropProviderTarget((prev) =>
                                  prev && prev.id === card.provider && prev.pos === nextPos
                                    ? prev
                                    : { id: card.provider, pos: nextPos },
                                );
                              }}
                              onDrop={(event) => {
                                event.preventDefault();
                                const source = draggingProvider;
                                const targetPos = dropPositionFromPointer(
                                  event.clientY,
                                  event.currentTarget.getBoundingClientRect(),
                                );
                                setDraggingProvider(null);
                                setDropProviderTarget(null);
                                if (!source || source.enabled !== card.enabled || source.id === card.provider) {
                                  return;
                                }
                                void commitProviderOrder(card.enabled, source.id, card.provider, targetPos);
                              }}
                            >
                              <div className="ma-providers__line" draggable={groupDragEnabled}>
                                <button
                                  type="button"
                                  className="ma-providers__select-provider"
                                  aria-label={card.displayName}
                                  aria-expanded={wide ? undefined : expanded}
                                  aria-pressed={wide ? expanded : undefined}
                                  onClick={() => setExpandedProvider(!wide && expanded ? '' : card.provider)}
                                >
                                  {expanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
                                  {providerIcon(card.provider)}
                                  <span className="ma-providers__identity">
                                    <strong>{card.displayName}</strong>
                                    <small>{card.accountCount ? `登录正常 ${card.healthyCount} / ${card.accountCount}` : '未添加账号'}</small>
                                  </span>
                                </button>
                                <Tag variant={health.tone} icon={<StatusGlyph status={toneStatusKind(health.tone)} />}>
                                  {health.label}
                                </Tag>
                                <div className="ma-providers__balance" title={quotaSummaryText(quota)}>
                                  {quota && !quota.unknown ? (
                                    <strong>剩余 {formatAmount(quota.remaining)}{formatUnitSuffix(quota.unit)}</strong>
                                  ) : card.accountCount ? quotaSummaryText(quota) : '—'}
                                </div>
                                <span className="ma-providers__renew">{card.lastRefreshAt ? `续期于 ${formatRelative(card.lastRefreshAt, now)}` : '暂无续期记录'}</span>
                                <ToggleSwitch
                                  checked={card.enabled}
                                  label={`${card.enabled ? '停用' : '启用'} ${card.displayName}`}
                                  disabled={busyProvider !== ''}
                                  onChange={(next) => void toggleProvider(card, next)}
                                />
                                <Button
                                  size="sm"
                                  icon={<Plus size={13} />}
                                  aria-label={`为 ${card.displayName} 添加账号`}
                                  onClick={() => void startLogin(card.provider, '')}
                                >
                                  添加账号
                                </Button>
                                <div className="ma-providers__line-actions">
                                  <Button
                                    size="sm"
                                    variant="secondary"
                                    icon={<Layers size={13} />}
                                    title={`已启用 ${card.enabledModelCount} / ${card.totalModelCount} 个模型`}
                                    onClick={() => setModelModalProvider(card.provider)}
                                  >
                                    模型{card.totalModelCount > 0 && `（${card.enabledModelCount}/${card.totalModelCount}）`}
                                  </Button>
                                  {card.supportsCheckin && (
                                    <Button
                                      size="sm"
                                      variant="secondary"
                                      icon={<Check size={13} />}
                                      loading={checkingProvider === card.provider}
                                      onClick={() => void runCheckin(card.provider)}
                                    >
                                      签到
                                    </Button>
                                  )}
                                  {card.supports_permanent_lock && (
                                    <Button
                                      size="sm"
                                      variant={card.permanent_locked ? 'primary' : 'secondary'}
                                      icon={card.permanent_locked ? <Lock size={13} /> : <Unlock size={13} />}
                                      loading={lockBusy}
                                      aria-label={card.permanent_locked ? '解锁永久积分' : '锁定永久积分'}
                                      title={
                                        card.permanent_locked
                                          ? '已锁定永久积分，免费模型不受限制，点击解锁'
                                          : '开启永久积分锁：仅消耗临期积分，保护永久积分不被误扣'
                                      }
                                      onClick={() => void togglePermanentLock(card)}
                                    >
                                      永久积分锁
                                    </Button>
                                  )}
                                  {card.supports_onboarding && (
                                    <Button
                                      size="sm"
                                      variant="secondary"
                                      icon={<Gift size={13} />}
                                      loading={onboardingBusy}
                                      disabled={accounts.length === 0 || onboardingBusy}
                                      title={accounts.length === 0 ? '请先添加账号后再领取新手奖励' : '为本供应商下的账号领取一次性新手奖励'}
                                      onClick={() => void runClaimOnboarding(card, accounts)}
                                    >
                                      领取新手奖励
                                    </Button>
                                  )}
                                </div>
                              </div>
                              {card.lastError && (
                                <div className="ma-providers__notice ma-providers__notice--warn">
                                  <AlertTriangle size={14} />{card.lastError}
                                </div>
                              )}
                              {!wide && expanded && renderAccounts(card, accounts)}
                            </article>
                          );
                        })}
                      </div>
                    );
                  })
              )}
            </section>
            {wide && (
              <aside
                key={focused?.card.provider ?? 'empty-accounts'}
                ref={(el) => { accountsSectionRef.current = el; }}
                tabIndex={-1}
                data-focus-target={focusSection === 'accounts' ? 'accounts' : undefined}
                className={[
                  'ma-providers__inspector',
                  focusSection === 'accounts' ? 'ma-providers__section--focused' : '',
                ].filter(Boolean).join(' ')}
                aria-label="账号区域"
              >
                {focused ? (
                  <>
                    <strong>{focused.card.displayName} · 账号管理</strong>
                    {renderAccounts(focused.card, focused.accounts)}
                  </>
                ) : (
                  <div className="ma-providers__empty">
                    <span className="ma-providers__empty-icon"><Plug size={20} /></span>
                    <strong className="ma-providers__empty-title">暂无可用账号</strong>
                    <span className="ma-providers__empty-desc">当前尚未配置任何供应商账号，请在左侧选择供应商并添加账号。</span>
                  </div>
                )}
              </aside>
            )}
          </div>
        )}

        {tab === 'aggregate' && (
          <AggregatePanel
            loaded={aggregateLoaded}
            loading={aggregateLoading}
            saving={aggregateSaving}
            rejectBusy={aggregateRejectBusy}
            error={aggregateError}
            notice={aggregateNotice}
            draft={draft}
            catalogModels={catalogModels}
            providerName={providerName}
            providerAvailability={providerAvailability}
            onModeChange={(mode) => void saveAggregate({ orderMode: mode === AGGREGATE_ORDER_MANUAL ? AGGREGATE_ORDER_MANUAL : AGGREGATE_ORDER_EXPIRY })}
            onCandidateAction={(action) => void applyCandidateAction(action)}
            onDropCandidate={handleDropCandidate}
            onSetMerge={(provider, realId, target, fromCanonicalId) => void applyAggregateMerge(provider, realId, target, fromCanonicalId)}
            onClearMerges={() => void handleClearMerges()}
            onRejectNonExpiring={() => void handleRejectNonExpiring()}
            onReloadCatalog={(force) => void loadAggregate({ force })}
            onDismissNotice={() => setAggregateNotice('')}
          />
        )}

        {tab === 'usage' && (
          <div className="ma-providers__usage-shell">
            <div className="token-head">
              <strong>Token 用量</strong>
              <span><InfoTip text="本机流水，明细含下发任务，日累计已存盘。按渠道、供应商、账号和模型统计用量。悬停数字查看 Token 拆分与性能口径；逐笔明细保留最近 500 笔，按日历史也会保留。" /></span>
              <button type="button" onClick={() => {
                setUsageRefresh(value => value + 1);
                if (usageSubTab === 'summary') void loadUsage(usage.range);
              }}>刷新</button>
              <button type="button" onClick={onUsageDone}>完成</button>
            </div>
            <div className="ma-providers__usage-subbar">
              <div className="ma-providers__segmented" role="tablist" aria-label="用量看板子视图">
                {USAGE_SUB_TABS.map((item) => (
                  <button
                    key={item.key}
                    type="button"
                    role="tab"
                    aria-selected={usageSubTab === item.key}
                    className={[
                      'ma-providers__segmented-btn',
                      usageSubTab === item.key ? 'ma-providers__segmented-btn--active' : '',
                    ]
                      .filter(Boolean)
                      .join(' ')}
                    onClick={() => setUsageSubTab(item.key)}
                  >
                    {item.label}
                  </button>
                ))}
              </div>
            </div>

            {usageSubTab === 'tasks' && (
              <TaskCenterTab providerName={providerName} reloadToken={reloadToken + usageRefresh} onNotify={onNotify} />
            )}
            {usageSubTab === 'comm' && (
              <CommStreamTab
                providerName={providerName}
                providers={overviewState.providers}
                registerCommListener={registerCommListener}
                reloadToken={reloadToken + usageRefresh}
                onNotify={onNotify}
              />
            )}
            {usageSubTab === 'summary' && (
              <UsageTab
                state={usage}
                providerName={providerName}
                onRangeChange={(range) => {
                  setUsage((prev) => ({ ...prev, range }));
                  void loadUsage(range);
                }}
                onGroupChange={(group) => setUsage((prev) => ({ ...prev, group }))}
                onReload={() => void loadUsage(usage.range)}
              />
            )}
            {usageSubTab === 'heatmap' && (
              <DailyHeatmapTab providerName={providerName} reloadToken={reloadToken + usageRefresh} onNotify={onNotify} />
            )}
          </div>
        )}

        {tab === 'logs' && (
          <LogsTab
            state={logs}
            providerOptions={logProviderOptions}
            providerName={providerName}
            onFilterChange={(provider, status) => void loadLogs(provider, status, 'reset')}
            onLoadMore={() => void loadLogs(logs.provider, logs.status, 'more')}
            onToggleExpand={(id) => setLogs((prev) => ({ ...prev, expandedId: prev.expandedId === id ? null : id }))}
          />
        )}
      </div>

      <footer className="ma-providers__gateway">
        <button
          type="button"
          className="ma-providers__gateway-open"
          title="点击打开本地网关管理弹窗"
          onClick={() => {
            setGatewayOpen(true);
            void refreshGatewayStatus();
          }}
        >
          <Terminal size={15} /> 本地网关
        </button>
        <Tag variant={gatewayBadge.tone}>{gatewayBadge.label}</Tag>
        <code>{gateway.host ? `${gateway.host}:${gateway.port}` : '—'}</code>
        <span className="ma-providers__spacer" />
        <span title={gateway.tokenMasked}>{gateway.tokenMasked ? `••••${gateway.tokenMasked.slice(-4)}` : ''}</span>
        <CopyButton text={gateway.baseUrl} label="复制地址" />
        <CopyButton text={gateway.token} label="复制令牌" />
      </footer>

      {login !== null && (
        <LoginDialog
          state={login}
          providerName={providerName(login.provider)}
          cancelling={cancelling}
          onCancel={() => void cancelLogin()}
          onClose={closeLogin}
        />
      )}

      <Dialog
        open={deleteTarget !== null}
        title="移除账号"
        confirmLabel="确认移除"
        confirmVariant="danger"
        onConfirm={() => void confirmDelete()}
        onCancel={() => setDeleteTarget(null)}
      >
        <div className="ma-providers__confirm">
          <p>
            即将移除账号 <strong>{deleteTarget === null ? '' : maskNickname(deleteTarget.nickname)}</strong>
            （{deleteTarget === null ? '' : maskAccountId(deleteTarget.id)}）。
          </p>
          <p>账号元数据与本机加密凭据会一并删除且不可撤销；需要再次使用时得重新登录。</p>
          {deleting && <p className="ma-providers__confirm-busy">正在移除…</p>}
        </div>
      </Dialog>

      <Dialog
        open={importState.open}
        title="导入配置"
        confirmLabel={importState.result === null ? '开始导入' : '关闭'}
        confirmDisabled={importState.loading || importState.running || importState.preview === null}
        onConfirm={() => {
          if (importState.result === null) {
            void runImport();
          } else {
            closeImport();
          }
        }}
        onCancel={closeImport}
      >
        <div className="ma-providers__import">
          {importState.loading && <p>正在读取可导入的内容…</p>}
          {importState.error !== '' && <p className="ma-providers__import-error">导入失败：{importState.error}</p>}

          {importState.preview !== null && importState.result === null && (
            <>
              <p>导入只读取来源文件，不会修改或移动它们；重复导入同一份来源时按已导入标记跳过。</p>
              <div className="ma-providers__import-stats">
                <span>渠道启停 {importState.preview.providers}</span>
                <span>账号 {importState.preview.accounts}</span>
                <span>账本日期 {importState.preview.ledgerDays}</span>
                <span>自动签到 {importState.preview.automations}</span>
                <span>通讯录 {importState.preview.contacts}</span>
              </div>
              <ul className="ma-providers__import-sources">
                {importState.preview.sources.map((source) => (
                  <li key={source.name} className="ma-providers__import-source">
                    <Tag variant={source.exists ? 'ok' : 'neutral'}>{source.exists ? '可读取' : '缺失'}</Tag>
                    <span className="ma-providers__import-source-name">{source.name}</span>
                    <span className="ma-providers__import-source-items">{source.items} 项</span>
                    <code className="ma-providers__import-source-path">{source.path}</code>
                    {source.note !== '' && <span className="ma-providers__import-source-note">{source.note}</span>}
                  </li>
                ))}
              </ul>
            </>
          )}

          {importState.result !== null && (
            <>
              <p>
                导入完成（{importState.result.status === 'done' ? '全部成功' : '部分跳过'}）：渠道启停{' '}
                {importState.result.providers}，账号 {importState.result.accounts}，账本日期{' '}
                {importState.result.ledgerDays}，自动签到 {importState.result.automations}，通讯录{' '}
                {importState.result.contacts}。
              </p>
              {importState.result.warnings.length > 0 && (
                <ul className="ma-providers__import-warnings">
                  {importState.result.warnings.map((warning, index) => (
                    <li key={`${index}-${warning}`}>{warning}</li>
                  ))}
                </ul>
              )}
            </>
          )}
        </div>
      </Dialog>

      <Dialog
        open={checkin.open}
        title={checkin.title === '' ? '签到结果' : checkin.title}
        confirmLabel="完成"
        cancelLabel="关闭"
        confirmDisabled={checkin.running}
        onConfirm={closeCheckin}
        onCancel={closeCheckin}
        className="ma-providers__checkin-dialog"
      >
        <div className="ma-providers__checkin">
          {checkin.running && <p className="ma-providers__confirm-busy">正在逐个账号签到，请稍候…</p>}
          {checkin.error !== '' && <p className="ma-providers__import-error">签到失败：{checkin.error}</p>}
          {checkin.result !== null && (
            <>
              <div className="ma-providers__import-stats">
                <span>共 {checkin.result.items.length} 个账号</span>
                <span>
                  获得额度 {checkin.result.items.filter((item) => item.claimed).length}
                </span>
                <span>
                  已签到 {checkin.result.items.filter((item) => !item.claimed && item.alreadyClaimed).length}
                </span>
                <span>
                  失败 {checkin.result.items.filter((item) => item.error !== undefined && item.error !== '').length}
                </span>
              </div>
              <p className="ma-providers__checkin-totals">按单位汇总：{checkinTotalsText(checkin.result.totals)}</p>
              {checkin.result.items.length === 0 ? (
                <p>没有可签到的账号。</p>
              ) : (
                <ul className="ma-providers__checkin-items">
                  {checkin.result.items.map((item) => (
                    <li key={`${item.provider}:${item.accountId}`} className="ma-providers__checkin-item">
                      <span className="ma-providers__checkin-provider">{providerName(item.provider)}</span>
                      <code className="ma-providers__account-id" title={item.accountId}>
                        {accountLabels.get(item.accountId) ?? maskAccountId(item.accountId)}
                      </code>
                      <Tag variant={checkinItemTone(item)}>{checkinItemText(item)}</Tag>
                    </li>
                  ))}
                </ul>
              )}
            </>
          )}
        </div>
      </Dialog>

      <ModelManagerModal
        open={modelModalProvider !== null}
        provider={modelModalProvider ?? ''}
        providerName={providerName}
        onClose={() => {
          setModelModalProvider(null);
          void loadOverview();
        }}
        onChanged={() => void loadOverview()}
      />

      <BackupModal
        open={backupOpen}
        providers={cards}
        accounts={overviewState.accounts}
        onClose={() => setBackupOpen(false)}
        onImported={() => void loadOverview()}
      />

      <GatewayModal
        open={gatewayOpen}
        status={gateway}
        providerName={providerName}
        onClose={() => setGatewayOpen(false)}
        onStatusChange={(next) => {
          setOverviewState((prev) => ({ ...prev, gateway: next }));
          void loadOverview();
        }}
        onNotify={onNotify}
      />

      <Dialog
        open={proxyTarget !== null}
        title={proxyTarget === null ? '设置出口代理' : `设置出口代理 · ${maskNickname(proxyTarget.nickname)}`}
        confirmLabel={proxySaving ? '保存中…' : '保存代理'}
        confirmDisabled={proxySaving}
        onConfirm={() => void saveProxy(proxyUrlInput)}
        onCancel={() => {
          if (!proxySaving) {
            setProxyTarget(null);
          }
        }}
      >
        <div className="ma-providers__proxy-form">
          <p className="ma-providers__backup-hint">
            为该账号配置独立的 HTTP / HTTPS / SOCKS5 出口代理（如 <code>http://127.0.0.1:7890</code> 或 <code>socks5://127.0.0.1:1080</code>）。留空保存或点「清空代理」恢复直连。
          </p>
          {proxyTarget !== null && proxyTarget.proxy_url.trim() !== '' && (
            <div className="ma-providers__proxy-current">
              当前已配置：<code>{proxyTarget.proxy_url}</code>
            </div>
          )}
          <Input
            label="代理地址"
            placeholder="http://127.0.0.1:7890 或 socks5://127.0.0.1:1080（留空清空）"
            value={proxyUrlInput}
            error={proxyError !== '' ? proxyError : undefined}
            onChange={(event) => {
              setProxyUrlInput(event.target.value);
              setProxyError('');
            }}
          />
          {proxyTarget !== null && proxyTarget.proxy_url.trim() !== '' && (
            <div className="ma-providers__proxy-actions">
              <Button
                size="sm"
                variant="danger-outline"
                disabled={proxySaving}
                onClick={() => void saveProxy('')}
              >
                清空代理（恢复直连）
              </Button>
            </div>
          )}
        </div>
      </Dialog>
    </div>
  );
}
