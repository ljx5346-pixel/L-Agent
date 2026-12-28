import type { ComponentType } from 'react';
import {
  Activity as ActivityIcon,
  Archive as ArchiveIcon,
  ArrowDownToLine as ArrowDownToLineIcon,
  Braces as BracesIcon,
  Check as CheckIcon,
  ChevronDown as ChevronDownIcon,
  ChevronRight as ChevronRightIcon,
  CircleCheck as CircleCheckIcon,
  CirclePause as CirclePauseIcon,
  CircleQuestionMark as CircleQuestionMarkIcon,
  CircleX as CircleXIcon,
  Clock as ClockIcon,
  Clock3 as Clock3Icon,
  Command as CommandIcon,
  Copy as CopyIcon,
  Cpu as CpuIcon,
  Dock as DockIcon,
  Download as DownloadIcon,
  ExternalLink as ExternalLinkIcon,
  FileText as FileTextIcon,
  FolderOpen as FolderOpenIcon,
  Gift as GiftIcon,
  Globe as GlobeIcon,
  Grid2x2 as Grid2x2Icon,
  Info as InfoIcon,
  Key as KeyIcon,
  Layers as LayersIcon,
  LoaderCircle as LoaderCircleIcon,
  Lock as LockIcon,
  LockOpen as LockOpenIcon,
  Maximize2 as Maximize2Icon,
  MessageCircle as MessageCircleIcon,
  MessageSquare as MessageSquareIcon,
  Minimize2 as Minimize2Icon,
  Minus as MinusIcon,
  Moon as MoonIcon,
  Package as PackageIcon,
  PanelLeftClose as PanelLeftCloseIcon,
  PanelLeftOpen as PanelLeftOpenIcon,
  PenTool as PenToolIcon,
  PictureInPicture2 as PictureInPicture2Icon,
  Play as PlayIcon,
  Plug as PlugIcon,
  Plus as PlusIcon,
  RefreshCw as RefreshCwIcon,
  ScrollText as ScrollTextIcon,
  Search as SearchIcon,
  Settings as SettingsIcon,
  Square as SquareIcon,
  SquareCode as SquareCodeIcon,
  SquareTerminal as SquareTerminalIcon,
  Star as StarIcon,
  Sun as SunIcon,
  Trash as TrashIcon,
  TriangleExclamationPoint as TriangleExclamationPointIcon,
  Upload as UploadIcon,
  X as XIcon,
  Zap as ZapIcon,
} from 'lucide-react';
import type { LucideIcon, LucideProps } from 'lucide-react';

/** 统一图标尺寸、线宽与无障碍语义，保留既有消费端接口。 */
export interface IconProps extends Omit<LucideProps, 'ref'> {
  size?: number;
  className?: string;
}

const ICON_STROKE_WIDTH = 1.75;

/** 集中映射 Lucide 图标：按需导入，仅暴露项目所需图标名。 */
function createIcon(LucideIcon: LucideIcon, displayName: string, defaultClass?: string) {
  function MappedIcon({ size = 16, className, strokeWidth = ICON_STROKE_WIDTH, ...rest }: IconProps) {
    const classes = ['ma-icon', defaultClass, className].filter(Boolean).join(' ');
    const hasLabel = Boolean(rest['aria-label']);
    return (
      <LucideIcon
        size={size}
        strokeWidth={strokeWidth}
        className={classes}
        aria-hidden={hasLabel ? undefined : true}
        {...rest}
      />
    );
  }
  MappedIcon.displayName = displayName;
  return MappedIcon;
}

type IconComponent = ComponentType<IconProps>;

/* ==================== 导航与功能图标 ==================== */

/** 会话 */
export const MessageSquare: IconComponent = createIcon(MessageSquareIcon, 'MessageSquare');
/** 任务清单 */
export const Layers: IconComponent = createIcon(LayersIcon, 'Layers');
/** 任务档案 */
export const Archive: IconComponent = createIcon(ArchiveIcon, 'Archive');
/** 设计稿 */
export const Design: IconComponent = createIcon(PenToolIcon, 'Design');
/** VS Code 启动项 */
export const Editor: IconComponent = createIcon(SquareCodeIcon, 'Editor');
export const CodeBrackets: IconComponent = createIcon(BracesIcon, 'CodeBrackets');
/** 终端 */
export const Terminal: IconComponent = createIcon(SquareTerminalIcon, 'Terminal');
/** 强调标记（模型档位等） */
export const Zap: IconComponent = createIcon(ZapIcon, 'Zap');
/** 定时任务 */
export const Clock3: IconComponent = createIcon(Clock3Icon, 'Clock3');
/** 渠道 */
export const Plug: IconComponent = createIcon(PlugIcon, 'Plug');
/** 模型 / Agent */
export const Cpu: IconComponent = createIcon(CpuIcon, 'Cpu');
/** 微信 */
export const MessageCircle: IconComponent = createIcon(MessageCircleIcon, 'MessageCircle');
/** 文档 / 任务清单文件 */
export const FileText: IconComponent = createIcon(FileTextIcon, 'FileText');
/** 执行日志 */
export const Logs: IconComponent = createIcon(ScrollTextIcon, 'Logs');
/** 停靠 */
export const Dock: IconComponent = createIcon(DockIcon, 'Dock');
/** 最小化到托盘 */
export const ToTray: IconComponent = createIcon(ArrowDownToLineIcon, 'ToTray');

/* ==================== 状态图标 ==================== */

export const CheckCircle2: IconComponent = createIcon(CircleCheckIcon, 'CheckCircle2');
export const AlertTriangle: IconComponent = createIcon(TriangleExclamationPointIcon, 'AlertTriangle');
export const XCircle: IconComponent = createIcon(CircleXIcon, 'XCircle');
export const Clock: IconComponent = createIcon(ClockIcon, 'Clock');
export const PauseCircle: IconComponent = createIcon(CirclePauseIcon, 'PauseCircle');
export const Loader2: IconComponent = createIcon(LoaderCircleIcon, 'Loader2', 'ma-icon--spin');
export const RefreshCw: IconComponent = createIcon(RefreshCwIcon, 'RefreshCw');
export const Info: IconComponent = createIcon(InfoIcon, 'Info');

/* ==================== 窗口与通用操作图标 ==================== */

export const FolderOpen: IconComponent = createIcon(FolderOpenIcon, 'FolderOpen');
export const Star: IconComponent = createIcon(StarIcon, 'Star');
export const Search: IconComponent = createIcon(SearchIcon, 'Search');
export const Plus: IconComponent = createIcon(PlusIcon, 'Plus');
export const Minus: IconComponent = createIcon(MinusIcon, 'Minus');
export const Settings: IconComponent = createIcon(SettingsIcon, 'Settings');
export const Sun: IconComponent = createIcon(SunIcon, 'Sun');
export const Moon: IconComponent = createIcon(MoonIcon, 'Moon');
export const Command: IconComponent = createIcon(CommandIcon, 'Command');
export const PanelLeftClose: IconComponent = createIcon(PanelLeftCloseIcon, 'PanelLeftClose');
export const PanelLeftOpen: IconComponent = createIcon(PanelLeftOpenIcon, 'PanelLeftOpen');
export const Grid2x2: IconComponent = createIcon(Grid2x2Icon, 'Grid2x2');
export const Maximize2: IconComponent = createIcon(Maximize2Icon, 'Maximize2');
export const Minimize2: IconComponent = createIcon(Minimize2Icon, 'Minimize2');
export const PictureInPicture2: IconComponent = createIcon(PictureInPicture2Icon, 'PictureInPicture2');
export const X: IconComponent = createIcon(XIcon, 'X');
export const Copy: IconComponent = createIcon(CopyIcon, 'Copy');
export const Check: IconComponent = createIcon(CheckIcon, 'Check');
export const ChevronRight: IconComponent = createIcon(ChevronRightIcon, 'ChevronRight');
export const ChevronDown: IconComponent = createIcon(ChevronDownIcon, 'ChevronDown');
export const Key: IconComponent = createIcon(KeyIcon, 'Key');
export const Activity: IconComponent = createIcon(ActivityIcon, 'Activity');
export const ExternalLink: IconComponent = createIcon(ExternalLinkIcon, 'ExternalLink');
export const Trash2: IconComponent = createIcon(TrashIcon, 'Trash2');
export const Play: IconComponent = createIcon(PlayIcon, 'Play');
export const Square: IconComponent = createIcon(SquareIcon, 'Square');
export const HelpCircle: IconComponent = createIcon(CircleQuestionMarkIcon, 'HelpCircle');
export const Download: IconComponent = createIcon(DownloadIcon, 'Download');
export const Upload: IconComponent = createIcon(UploadIcon, 'Upload');
export const Lock: IconComponent = createIcon(LockIcon, 'Lock');
export const Unlock: IconComponent = createIcon(LockOpenIcon, 'Unlock');
export const Globe: IconComponent = createIcon(GlobeIcon, 'Globe');
export const Gift: IconComponent = createIcon(GiftIcon, 'Gift');
export const Package: IconComponent = createIcon(PackageIcon, 'Package');
