/**
 * 表单与详情所需的目标数据：可投递会话清单与工作区目录选项。
 *
 * 原版（DSH packages/client/ui-schedule/src/client/TaskEditorFields.tsx 的 projectChoices 与
 * session-link.ts）从 Workspace 与 Session 快照推导；本项目对应的宿主接口是
 * schedule.targets（internal/daemon/schedule.go 的 listTargets）与 workspace.list。
 */
import { useEffect, useMemo, useState } from 'react';
import { rpc } from '../../api/client';
import { parseWorkspaceList } from '../../api/parse';
import { RPC_METHODS, type WorkspaceItem } from '../../api/types';
import { scheduleTargets, type ScheduleTargetSessionInfo } from '../../api/schedule';
import type { ProjectChoices } from './draft';

/** 会话链接可用性，对应原版 SessionLinkState。 */
export type SessionLinkState = 'available' | 'loading' | 'archived' | 'unavailable';

/** 目标数据快照。 */
export interface ScheduleTargetsSnapshot {
  readonly phase: 'loading' | 'ready' | 'error';
  readonly canCreateSession: boolean;
  readonly sessions: readonly ScheduleTargetSessionInfo[];
}

const INITIAL_TARGETS: ScheduleTargetsSnapshot = { phase: 'loading', canCreateSession: true, sessions: [] };

function dirDisplayName(path: string): string {
  const trimmed = path.replace(/[\\/]+$/, '');
  if (trimmed === '') {
    return path;
  }
  const index = Math.max(trimmed.lastIndexOf('\\'), trimmed.lastIndexOf('/'));
  return index < 0 || index === trimmed.length - 1 ? trimmed : trimmed.slice(index + 1);
}

/**
 * 由工作区清单生成可选目录与默认目录：默认取最近打开的一个，与宿主创建会话的取法一致。
 * @param workspaces - 工作区清单。
 * @returns 表单可用的目录选项。
 */
export function projectChoicesOf(workspaces: readonly WorkspaceItem[]): ProjectChoices {
  const ordered = [...workspaces].sort((left, right) => right.lastOpenedAt - left.lastOpenedAt);
  return {
    items: ordered.map((workspace) => ({ value: workspace.path, label: dirDisplayName(workspace.path) || workspace.path })),
    defaultCwd: ordered[0]?.path ?? '',
  };
}

/** 读取可投递会话与工作区目录；两者互不阻塞，任一失败都不影响另一项展示。 */
export function useScheduleTargets(): {
  readonly targets: ScheduleTargetsSnapshot;
  readonly projects: ProjectChoices;
  readonly sessionTitles: Readonly<Record<string, string>>;
  readonly availableSessionIds: readonly string[];
} {
  const [targets, setTargets] = useState<ScheduleTargetsSnapshot>(INITIAL_TARGETS);
  const [workspaces, setWorkspaces] = useState<readonly WorkspaceItem[]>([]);

  useEffect(() => {
    let active = true;
    const controller = new AbortController();
    void scheduleTargets(controller.signal)
      .then((result) => {
        if (active) {
          setTargets({ phase: 'ready', canCreateSession: result.canCreateSession, sessions: result.sessions });
        }
      })
      .catch(() => {
        if (active) {
          setTargets({ phase: 'error', canCreateSession: false, sessions: [] });
        }
      });
    void rpc<Record<string, never>, unknown>(RPC_METHODS.WorkspaceList, {}, { signal: controller.signal })
      .then((result) => {
        const items = parseWorkspaceList(result);
        if (active && items !== null) {
          setWorkspaces(items);
        }
      })
      .catch(() => {
        // 工作区清单读取失败时表单回落到「未分组」，不影响任务保存。
      });
    return () => {
      active = false;
      controller.abort();
    };
  }, []);

  const projects = useMemo(() => projectChoicesOf(workspaces), [workspaces]);
  const sessionTitles = useMemo(() => Object.fromEntries(
    targets.sessions.map((session) => [session.id, session.title || session.id]),
  ), [targets.sessions]);
  const availableSessionIds = useMemo(
    () => targets.sessions.map((session) => session.id),
    [targets.sessions],
  );

  return { targets, projects, sessionTitles, availableSessionIds };
}

/**
 * 判断关联会话当前是否可打开；不激活也不恢复任何会话。
 * @param id - 任务关联的会话标识。
 * @param targets - 目标数据快照。
 * @returns 可用性，或不可用的原因。
 */
export function sessionLinkStateOf(id: string, targets: ScheduleTargetsSnapshot): SessionLinkState {
  if (targets.phase === 'loading') {
    return 'loading';
  }
  if (targets.phase === 'error') {
    return 'unavailable';
  }
  return targets.sessions.some((session) => session.id === id) ? 'available' : 'unavailable';
}
