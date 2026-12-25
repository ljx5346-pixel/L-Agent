import { useCallback, useState, type ReactNode } from 'react';
import {
  SKIN_NIGHT,
  SKIN_LABELS,
  cycleSkin,
  type ApprovalDecision,
  type Skin,
} from '../api/types';
import {
  Activity,
  AlertTriangle,
  ApprovalCard,
  Button,
  Check,
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  Clock,
  Command,
  Copy,
  Cpu,
  Dialog,
  ExternalLink,
  FileText,
  FolderOpen,
  HelpCircle,
  Info,
  Input,
  Key,
  Keycap,
  Layers,
  ListRow,
  Loader2,
  Maximize2,
  MessageCircle,
  MessageSquare,
  Minimize2,
  Moon,
  Panel,
  PanelLeftClose,
  PanelLeftOpen,
  PauseCircle,
  PictureInPicture2,
  Play,
  Plug,
  Plus,
  ProgressBar,
  RefreshCw,
  Search,
  Settings,
  SPINNER_FRAMES,
  Square,
  Star,
  StatusGlyph,
  Sun,
  Table,
  Tag,
  Terminal,
  ToastStack,
  Trash2,
  X,
  XCircle,
  Zap,
  type StatusKind,
  type TableColumn,
  type TagVariant,
  type ToastItem,
  type ToastLevel,
} from '../components';
import './GalleryView.css';

interface SemanticTokenEntry {
  cssVar: string;
  label: string;
}

const SEMANTIC_TOKENS: readonly SemanticTokenEntry[] = [
  { cssVar: '--bg', label: 'bg' },
  { cssVar: '--chrome', label: 'chrome' },
  { cssVar: '--panel', label: 'panel' },
  { cssVar: '--header', label: 'header' },
  { cssVar: '--raised', label: 'raised' },
  { cssVar: '--inset', label: 'inset' },
  { cssVar: '--pressed', label: 'pressed' },
  { cssVar: '--border', label: 'border' },
  { cssVar: '--border-strong', label: 'borderStrong' },
  { cssVar: '--text', label: 'text' },
  { cssVar: '--dim', label: 'dim' },
  { cssVar: '--accent', label: 'accent' },
  { cssVar: '--accent-edge', label: 'accentEdge' },
  { cssVar: '--on-accent', label: 'onAccent' },
  { cssVar: '--ok', label: 'ok' },
  { cssVar: '--ok-bg', label: 'okBg' },
  { cssVar: '--warn', label: 'warn' },
  { cssVar: '--on-warn', label: 'onWarn' },
  { cssVar: '--err', label: 'err' },
  { cssVar: '--err-edge', label: 'errEdge' },
  { cssVar: '--on-err', label: 'onErr' },
  { cssVar: '--err-bg', label: 'errBg' },
  { cssVar: '--sel', label: 'sel' },
  { cssVar: '--scrim', label: 'scrim' },
];

const SOFT_TOKENS: readonly SemanticTokenEntry[] = [
  { cssVar: '--hover', label: 'hover' },
  { cssVar: '--accent-soft', label: 'accent-soft' },
  { cssVar: '--ok-soft', label: 'ok-soft' },
  { cssVar: '--warn-soft', label: 'warn-soft' },
  { cssVar: '--err-soft', label: 'err-soft' },
];

interface IconShowcaseEntry {
  name: string;
  node: ReactNode;
}

const ICON_SHOWCASE: readonly IconShowcaseEntry[] = [
  { name: 'MessageSquare', node: <MessageSquare size={17} /> },
  { name: 'Layers', node: <Layers size={17} /> },
  { name: 'Terminal', node: <Terminal size={17} /> },
  { name: 'Zap', node: <Zap size={17} /> },
  { name: 'Plug', node: <Plug size={17} /> },
  { name: 'Cpu', node: <Cpu size={17} /> },
  { name: 'MessageCircle', node: <MessageCircle size={17} /> },
  { name: 'FileText', node: <FileText size={17} /> },
  { name: 'CheckCircle2', node: <CheckCircle2 size={17} /> },
  { name: 'AlertTriangle', node: <AlertTriangle size={17} /> },
  { name: 'XCircle', node: <XCircle size={17} /> },
  { name: 'Clock', node: <Clock size={17} /> },
  { name: 'PauseCircle', node: <PauseCircle size={17} /> },
  { name: 'Loader2', node: <Loader2 size={17} /> },
  { name: 'RefreshCw', node: <RefreshCw size={17} /> },
  { name: 'Info', node: <Info size={17} /> },
  { name: 'FolderOpen', node: <FolderOpen size={17} /> },
  { name: 'Star', node: <Star size={17} /> },
  { name: 'Search', node: <Search size={17} /> },
  { name: 'Plus', node: <Plus size={17} /> },
  { name: 'Settings', node: <Settings size={17} /> },
  { name: 'Sun', node: <Sun size={17} /> },
  { name: 'Moon', node: <Moon size={17} /> },
  { name: 'Command', node: <Command size={17} /> },
  { name: 'PanelLeftClose', node: <PanelLeftClose size={17} /> },
  { name: 'PanelLeftOpen', node: <PanelLeftOpen size={17} /> },
  { name: 'Maximize2', node: <Maximize2 size={17} /> },
  { name: 'Minimize2', node: <Minimize2 size={17} /> },
  { name: 'PictureInPicture2', node: <PictureInPicture2 size={17} /> },
  { name: 'X', node: <X size={17} /> },
  { name: 'Copy', node: <Copy size={17} /> },
  { name: 'Check', node: <Check size={17} /> },
  { name: 'ChevronRight', node: <ChevronRight size={17} /> },
  { name: 'ChevronDown', node: <ChevronDown size={17} /> },
  { name: 'Key', node: <Key size={17} /> },
  { name: 'Activity', node: <Activity size={17} /> },
  { name: 'ExternalLink', node: <ExternalLink size={17} /> },
  { name: 'Trash2', node: <Trash2 size={17} /> },
  { name: 'Play', node: <Play size={17} /> },
  { name: 'Square', node: <Square size={17} /> },
  { name: 'HelpCircle', node: <HelpCircle size={17} /> },
];

interface SliceRow {
  id: string;
  name: string;
  status: StatusKind;
  statusLabel: string;
  tagVariant: TagVariant;
  duration: string;
  tokens: string;
  disabled?: boolean;
}

const DEMO_LIST_ROWS: readonly SliceRow[] = [
  { id: 'S01', name: 'WebView2 桌面宿主与本地桥接', status: 'running', statusLabel: '运行中', tagVariant: 'accent', duration: '01:24', tokens: '12,480' },
  { id: 'S02', name: 'React 前端骨架与通用组件库', status: 'done', statusLabel: '已完成', tagVariant: 'ok', duration: '02:10', tokens: '18,920' },
  { id: 'S03', name: '现代桌面视觉与矢量图标底座升级', status: 'done', statusLabel: '已完成', tagVariant: 'ok', duration: '01:52', tokens: '15,340' },
  { id: 'S04', name: '会话窗口与工具审批交互', status: 'waiting', statusLabel: '待审批', tagVariant: 'warn', duration: '00:48', tokens: '6,310' },
  { id: 'S05', name: '命名管道重连与异常校验', status: 'failed', statusLabel: '失败', tagVariant: 'err', duration: '00:19', tokens: '2,100' },
  { id: 'S06', name: '自动化定时任务引擎', status: 'paused', statusLabel: '已暂停', tagVariant: 'neutral', duration: '—', tokens: '0' },
  { id: 'S07', name: '渠道账号静默续期', status: 'retry', statusLabel: '重试中', tagVariant: 'warn', duration: '00:08', tokens: '840' },
  { id: 'S08', name: '已归档历史目录（不可用）', status: 'todo', statusLabel: '已禁用', tagVariant: 'neutral', duration: '—', tokens: '0', disabled: true },
];

const DEMO_TABLE_COLUMNS: readonly TableColumn<SliceRow>[] = [
  {
    key: 'id',
    title: '编号',
    width: '76px',
    render: (row) => <span className="ma-gallery__id-pill">{row.id}</span>,
  },
  { key: 'name', title: '切片名称', render: (row) => row.name },
  {
    key: 'status',
    title: '状态',
    width: '126px',
    render: (row) => (
      <Tag
        variant={row.tagVariant}
        icon={<StatusGlyph status={row.status} spinning={row.status === 'running'} />}
      >
        {row.statusLabel}
      </Tag>
    ),
  },
  { key: 'tokens', title: 'Tokens', align: 'right', width: '104px', render: (row) => row.tokens },
  { key: 'duration', title: '耗时', align: 'right', width: '88px', render: (row) => row.duration },
];

const STATIC_PREVIEW_TOASTS: readonly ToastItem[] = [
  { id: 'preview-ok', level: 'ok', title: '构建通过', body: '前端与桌面宿主单文件编译校验已完成' },
  { id: 'preview-warn', level: 'warn', title: '等待审批', body: '会话请求执行本地构建命令，按 Y/A/N 响应' },
  { id: 'preview-err', level: 'err', title: '连接中断', body: '与后台服务的连接断开，正在每 2 秒自动重连' },
  { id: 'preview-info', level: 'info', title: '皮肤已切换', body: '已同步夜航 / 纸白设计令牌到所有窗口' },
];

const PROGRESS_PRESETS: readonly number[] = [28, 56, 76, 94];

export interface GalleryViewProps {
  skin: Skin;
  onToggleSkin: () => void;
}

export function GalleryView({ skin, onToggleSkin }: GalleryViewProps) {
  const [pathValue, setPathValue] = useState('C:\\Projects\\L-Agent');
  const [searchValue, setSearchValue] = useState('');
  const [dynamicProgress, setDynamicProgress] = useState(56);
  const [selectedListId, setSelectedListId] = useState('S01');
  const [selectedTableId, setSelectedTableId] = useState('S02');
  const [modalOpen, setModalOpen] = useState(false);
  const [liveToasts, setLiveToasts] = useState<ToastItem[]>([]);
  const [lastDecision, setLastDecision] = useState<string>('尚未裁决');

  const pushToast = useCallback((level: ToastLevel, title: string, body: string) => {
    const id = `${Date.now()}-${Math.random().toString(36).slice(2, 7)}`;
    setLiveToasts((prev) => [...prev, { id, level, title, body }]);
  }, []);

  const dismissToast = useCallback((id: string) => {
    setLiveToasts((prev) => prev.filter((item) => item.id !== id));
  }, []);

  const handleApprovalDecision = useCallback(
    (decision: ApprovalDecision) => {
      const labelMap: Record<ApprovalDecision, string> = {
        allow: 'Y 允许（本次放行）',
        always: 'A 总是允许（加入本会话白名单）',
        deny: 'N 拒绝（驳回工具调用）',
      };
      const text = labelMap[decision];
      setLastDecision(text);
      pushToast(decision === 'deny' ? 'err' : 'ok', '审批已响应', `已提交决策：${text}`);
    },
    [pushToast],
  );

  const isNight = skin === SKIN_NIGHT;
  const skinLabel = `${SKIN_LABELS[skin]}（${skin.charAt(0).toUpperCase()}${skin.slice(1)}）`;
  const nextSkinLabel = `切换为${SKIN_LABELS[cycleSkin(skin)]}皮肤`;

  return (
    <div className="ma-gallery">
      <header className="ma-gallery__topbar">
        <div className="ma-gallery__heading">
          <span className="ma-gallery__logo" aria-hidden="true">
            <Layers size={16} />
          </span>
          <h1 className="ma-gallery__title">L 设计体系与组件样例</h1>
          <Tag variant="accent" icon={isNight ? <Moon size={12} /> : <Sun size={12} />}>
            {skinLabel}
          </Tag>
        </div>
        <div className="ma-gallery__actions">
          <Button
            variant="primary"
            size="sm"
            icon={isNight ? <Sun size={14} /> : <Moon size={14} />}
            onClick={onToggleSkin}
          >
            {nextSkinLabel}
          </Button>
          <Button
            variant="secondary"
            size="sm"
            icon={<Command size={14} />}
            onClick={() => setModalOpen(true)}
          >
            模态对话框
          </Button>
          <Button
            variant="secondary"
            size="sm"
            icon={<CheckCircle2 size={14} />}
            onClick={() => pushToast('ok', '操作成功', '这是一条带柔和微阴影与图标徽章的通知。')}
          >
            成功通知
          </Button>
          <Button
            variant="secondary"
            size="sm"
            icon={<AlertTriangle size={14} />}
            onClick={() => pushToast('warn', '常驻警告', '警告与错误通知常驻展示，点击关闭按钮可移除。')}
          >
            警告通知
          </Button>
        </div>
      </header>

      <main className="ma-gallery__content">
        {/* 1. 语义色与现代柔和叠加令牌 */}
        <Panel
          icon={<Settings size={15} />}
          title="语义色与柔和层级令牌（tokens.css）"
          count={`${SEMANTIC_TOKENS.length + SOFT_TOKENS.length} 项`}
        >
          <div className="ma-gallery__stack">
            <div className="ma-gallery__swatch-grid">
              {SEMANTIC_TOKENS.map((item) => (
                <div key={item.cssVar} className="ma-gallery__swatch">
                  <span
                    className="ma-gallery__swatch-chip"
                    style={{ backgroundColor: `var(${item.cssVar})` }}
                  />
                  <span className="ma-gallery__swatch-name" title={item.cssVar}>
                    {item.label}
                  </span>
                </div>
              ))}
            </div>

            <div className="ma-gallery__subhead">半透明微光叠加与柔和层级阴影 / 圆角阶梯</div>
            <div className="ma-gallery__swatch-grid">
              {SOFT_TOKENS.map((item) => (
                <div key={item.cssVar} className="ma-gallery__swatch">
                  <span
                    className="ma-gallery__swatch-chip"
                    style={{ backgroundColor: `var(${item.cssVar})` }}
                  />
                  <span className="ma-gallery__swatch-name" title={item.cssVar}>
                    {item.label}
                  </span>
                </div>
              ))}
            </div>

            <div className="ma-gallery__elevation-grid">
              <div className="ma-gallery__elev-card ma-gallery__elev-card--sm">
                <strong>shadow-sm · radius-sm</strong>
                <span>列表项、轻卡片与内嵌徽章</span>
              </div>
              <div className="ma-gallery__elev-card ma-gallery__elev-card--md">
                <strong>shadow-md · radius</strong>
                <span>焦点面板、输入卡片与悬浮按钮</span>
              </div>
              <div className="ma-gallery__elev-card ma-gallery__elev-card--lg">
                <strong>shadow-lg · radius-lg</strong>
                <span>欢迎启动卡片、模态框与浮动窗</span>
              </div>
            </div>
          </div>
        </Panel>

        {/* 2. 矢量图标库 Icons.tsx */}
        <Panel
          icon={<Zap size={15} />}
          title="矢量图标库（Icons.tsx）"
          count={`${ICON_SHOWCASE.length} 枚`}
        >
          <div className="ma-gallery__icon-grid">
            {ICON_SHOWCASE.map((item) => (
              <div key={item.name} className="ma-gallery__icon-cell" title={item.name}>
                <span className="ma-gallery__icon-preview">{item.node}</span>
                <span className="ma-gallery__icon-name">{item.name}</span>
              </div>
            ))}
          </div>
        </Panel>

        {/* 3. StatusGlyph 状态指示器与加载动画 */}
        <Panel
          icon={<Activity size={15} />}
          title="StatusGlyph 矢量状态指示器与旋转动画"
          count="8 种状态"
        >
          <div className="ma-gallery__stack">
            <div className="ma-gallery__status-list">
              <span className="ma-gallery__status-item">
                <StatusGlyph status="running" /> 运行中（running）
              </span>
              <span className="ma-gallery__status-item">
                <StatusGlyph status="done" /> 已完成（done）
              </span>
              <span className="ma-gallery__status-item">
                <StatusGlyph status="todo" /> 待办（todo）
              </span>
              <span className="ma-gallery__status-item">
                <StatusGlyph status="waiting" /> 等待 / 待审批（waiting）
              </span>
              <span className="ma-gallery__status-item">
                <StatusGlyph status="failed" /> 失败（failed）
              </span>
              <span className="ma-gallery__status-item">
                <StatusGlyph status="paused" /> 暂停（paused）
              </span>
              <span className="ma-gallery__status-item">
                <StatusGlyph status="retry" /> 重试 / 续期（retry）
              </span>
              <span className="ma-gallery__status-item">
                <StatusGlyph status="loading" /> 旋转加载（loading）
              </span>
            </div>
            <div className="ma-gallery__frames">
              <span>10 帧静态角度预览：</span>
              {SPINNER_FRAMES.map((_, idx) => (
                <StatusGlyph key={idx} status="loading" frame={idx} />
              ))}
            </div>
          </div>
        </Panel>

        {/* 4. Panel 普通态与焦点态 */}
        <div className="ma-gallery__grid-2">
          <Panel icon={<FileText size={15} />} title="标准卡片面板（Panel）" count="3 items">
            <div>
              采用 <code>--panel</code> 底色、<code>--radius</code> 圆角与 <code>--shadow-sm</code>{' '}
              柔和层次微阴影，标题栏支持前置矢量图标与右侧统计信息。
            </div>
          </Panel>
          <Panel icon={<Cpu size={15} />} title="焦点卡片面板（Focused Panel）" count="Active" focused>
            <div>
              焦点态启用 <code>--accent</code> 边框、<code>--accent-soft</code>{' '}
              渐变标题微光与左侧 3px 强调色指示条，兼顾层次感与文字可读性。
            </div>
          </Panel>
        </div>

        {/* 5. Button 全变体、前置图标与加载态 */}
        <Panel
          icon={<Play size={15} />}
          title="Button 按钮（图标 / 加载 / 尺寸 / 4 变体全状态）"
          count="4 变体"
        >
          <div className="ma-gallery__stack">
            <div className="ma-gallery__row">
              <Button variant="primary" icon={<FolderOpen size={14} />}>
                打开工程
              </Button>
              <Button variant="primary" loading>
                正在处理
              </Button>
              <Button variant="secondary" icon={<Plus size={14} />}>
                新建会话
              </Button>
              <Button variant="secondary" size="sm" icon={<Copy size={13} />}>
                紧凑按钮 sm
              </Button>
              <Button variant="danger-outline" size="sm" icon={<Trash2 size={13} />}>
                移除记录
              </Button>
            </div>
            <div className="ma-gallery__divider" />
            <div className="ma-gallery__row">
              <Button variant="primary">主要普通</Button>
              <Button variant="primary" focused>
                主要焦点
              </Button>
              <Button variant="primary" pressed>
                主要按下
              </Button>
              <Button variant="primary" disabled>
                主要禁用
              </Button>
            </div>
            <div className="ma-gallery__row">
              <Button variant="secondary">次要普通</Button>
              <Button variant="secondary" focused>
                次要焦点
              </Button>
              <Button variant="secondary" pressed>
                次要按下
              </Button>
              <Button variant="secondary" disabled>
                次要禁用
              </Button>
            </div>
            <div className="ma-gallery__row">
              <Button variant="danger">危险普通</Button>
              <Button variant="danger" focused>
                危险焦点
              </Button>
              <Button variant="danger" pressed>
                危险按下
              </Button>
              <Button variant="danger" disabled>
                危险禁用
              </Button>
            </div>
            <div className="ma-gallery__row">
              <Button variant="danger-outline">危险描边</Button>
              <Button variant="danger-outline" focused>
                描边焦点
              </Button>
              <Button variant="danger-outline" pressed>
                描边按下
              </Button>
              <Button variant="danger-outline" disabled>
                描边禁用
              </Button>
            </div>
          </div>
        </Panel>

        {/* 6. Input 输入框 */}
        <Panel icon={<Search size={15} />} title="Input 输入框（前置图标 / 焦点光晕 / 错误 / 禁用）">
          <div className="ma-gallery__stack">
            <Input
              label="工作目录"
              labelWidth={72}
              icon={<FolderOpen size={15} />}
              value={pathValue}
              onChange={(e) => setPathValue(e.target.value)}
              placeholder="输入本地工程绝对路径…"
            />
            <Input
              label="搜索过滤"
              labelWidth={72}
              icon={<Search size={15} />}
              value={searchValue}
              focused
              onChange={(e) => setSearchValue(e.target.value)}
              placeholder="焦点态展示柔和 accent-soft 外发光环…"
            />
            <Input
              label="无效路径"
              labelWidth={72}
              icon={<AlertTriangle size={15} />}
              defaultValue="D:\\not-exist-dir"
              error="目标路径不存在或不是目录（错误码 -32010）"
              readOnly
            />
            <Input
              label="只读禁用"
              labelWidth={72}
              icon={<Plug size={15} />}
              defaultValue="\\\\.\\pipe\\myagent"
              disabled
            />
          </div>
        </Panel>

        {/* 7. Tag 胶囊标签 & Keycap 键帽 */}
        <div className="ma-gallery__grid-2">
          <Panel icon={<Info size={15} />} title="Tag 柔和胶囊标签" count="5 语义色">
            <div className="ma-gallery__stack">
              <div className="ma-gallery__row">
                <Tag variant="neutral" icon={<Clock size={12} />}>
                  中性 neutral
                </Tag>
                <Tag variant="accent" icon={<Zap size={12} />}>
                  强调 accent
                </Tag>
                <Tag variant="ok" icon={<CheckCircle2 size={12} />}>
                  成功 ok
                </Tag>
                <Tag variant="warn" icon={<AlertTriangle size={12} />}>
                  警告 warn
                </Tag>
                <Tag variant="err" icon={<XCircle size={12} />}>
                  错误 err
                </Tag>
              </div>
              <div className="ma-gallery__row">
                <Tag variant="neutral">v1.0.0</Tag>
                <Tag variant="accent">交互模式</Tag>
                <Tag variant="ok">运行正常</Tag>
                <Tag variant="warn">待审批</Tag>
                <Tag variant="err">服务已断开</Tag>
              </div>
            </div>
          </Panel>

          <Panel icon={<Key size={15} />} title="Keycap 立体键帽" count="快捷键提示">
            <div className="ma-gallery__stack">
              <div className="ma-gallery__row">
                <Keycap>Ctrl+P</Keycap>
                <Keycap>Ctrl+O</Keycap>
                <Keycap>Ctrl+B</Keycap>
                <Keycap>Ctrl+N</Keycap>
                <Keycap>Ctrl+W</Keycap>
                <Keycap>Tab</Keycap>
                <Keycap>Shift+Enter</Keycap>
                <Keycap>Esc</Keycap>
              </div>
              <div className="ma-gallery__hint">
                统一用于命令面板、帮助弹窗、底部引导栏与内联快捷键标注。
              </div>
            </div>
          </Panel>
        </div>

        {/* 8. ProgressBar 平滑进度条 */}
        <Panel
          icon={<Activity size={15} />}
          title="ProgressBar 平滑胶囊进度条（<70% accent / ≥70% warn / ≥90% err）"
          count={`动态预览：${dynamicProgress}%`}
        >
          <div className="ma-gallery__stack">
            <div className="ma-gallery__row">
              <span className="ma-gallery__hint">点击切换数值预览平滑过渡：</span>
              {PROGRESS_PRESETS.map((val) => (
                <Button
                  key={val}
                  variant={dynamicProgress === val ? 'primary' : 'secondary'}
                  size="sm"
                  onClick={() => setDynamicProgress(val)}
                >
                  {val}%
                </Button>
              ))}
            </div>
            <ProgressBar label="动态过渡预览" value={dynamicProgress} />
            <div className="ma-gallery__divider" />
            <ProgressBar label="上下文窗口" value={36} />
            <ProgressBar label="今日额度池" value={74} />
            <ProgressBar label="上下文告警" value={92} />
          </div>
        </Panel>

        {/* 9. ListRow 与 Table */}
        <div className="ma-gallery__grid-2">
          <Panel
            icon={<Layers size={15} />}
            title="ListRow 列表行（含选中指示条与禁用态）"
            count={`${DEMO_LIST_ROWS.length} 行`}
            flush
          >
            <div role="listbox" aria-label="切片列表样例">
              {DEMO_LIST_ROWS.map((row) => (
                <ListRow
                  key={row.id}
                  status={row.status}
                  spinning={row.status === 'running'}
                  index={row.id}
                  name={row.name}
                  extra={<Tag variant={row.tagVariant}>{row.statusLabel}</Tag>}
                  selected={selectedListId === row.id}
                  disabled={row.disabled}
                  onClick={() => setSelectedListId(row.id)}
                />
              ))}
            </div>
          </Panel>

          <Panel icon={<Terminal size={15} />} title="Table 数据表格（柔和徽章 / 数值右对齐）">
            <Table
              columns={DEMO_TABLE_COLUMNS}
              rows={DEMO_LIST_ROWS.slice(0, 6)}
              rowKey={(row) => row.id}
              selectedKey={selectedTableId}
              onSelect={(row) => setSelectedTableId(row.id)}
            />
          </Panel>
        </div>

        {/* 10. ApprovalCard 审批块 */}
        <Panel
          icon={<AlertTriangle size={15} />}
          title="ApprovalCard 工具审批卡片（普通态 / 焦点态）"
          count={`最近决策：${lastDecision}`}
        >
          <div className="ma-gallery__grid-2">
            <ApprovalCard
              tool="shell"
              slice="S09 执行器模式"
              summary="在 web/ 目录下执行前端类型检查与生产打包"
              command="pnpm --dir web build"
              onDecision={handleApprovalDecision}
            />
            <ApprovalCard
              tool="edit_file"
              slice="interactive"
              summary="更新默认配置文件中的模型档位参数"
              command="edit ~/.myagent/config.yaml"
              focused
              onDecision={handleApprovalDecision}
            />
          </div>
        </Panel>

        {/* 11. Dialog & Toast 静态预览 */}
        <div className="ma-gallery__grid-2">
          <Panel icon={<MessageSquare size={15} />} title="Dialog 对话框与毛玻璃遮罩">
            <Dialog
              open
              inline
              title="确认删除历史会话"
              confirmLabel="确认删除"
              confirmVariant="danger"
              onConfirm={() => pushToast('err', '示例确认', '已触发内联对话框危险确认操作。')}
              onCancel={() => pushToast('info', '示例取消', '已取消内联对话框操作。')}
            >
              删除会话后将同时清理本地事件日志索引且不可撤销。外层容器展示了 <code>--scrim</code>{' '}
              遮罩与圆角阴影对话框。
            </Dialog>
          </Panel>

          <Panel icon={<Info size={15} />} title="ToastStack 通知堆叠（4 语义等级）" count="4 级">
            <ToastStack items={STATIC_PREVIEW_TOASTS} inline />
          </Panel>
        </div>

        <footer className="ma-gallery__footer">
          当前激活皮肤挂载于{' '}
          <code>
            document.documentElement[data-theme=&quot;{skin}&quot;]
          </code>
          ，所有组件均零硬编码消费 <code>tokens.css</code>。
        </footer>
      </main>

      {/* 交互式模态对话框 */}
      <Dialog
        open={modalOpen}
        title="切换工作目录确认"
        confirmLabel="打开目录"
        onConfirm={() => {
          setModalOpen(false);
          pushToast('ok', '已确认切换', `目标工作目录：${pathValue}`);
        }}
        onCancel={() => setModalOpen(false)}
      >
        确定要切换到工作目录 <code className="ma-mono">{pathValue}</code> 吗？按{' '}
        <Keycap>Esc</Keycap> 取消或按 <Keycap>Enter</Keycap> 确认。
      </Dialog>

      {/* 右上角实时通知堆叠 */}
      <ToastStack items={liveToasts} onDismiss={dismissToast} />
    </div>
  );
}
