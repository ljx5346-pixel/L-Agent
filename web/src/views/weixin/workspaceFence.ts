/**
 * 状态快照栅栏：让全量状态读取排在最近一次界面发起的写入之后提交，
 * 防止迟到的 status 响应把刚保存的设置覆盖回旧值。
 * 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）plugin-src/client/workspace-snapshot-fence.js。
 */
import { useMemo, useRef } from 'react';

export interface WorkspaceSnapshotFence {
  /** 返回可用于提交状态读取的版本号；有写入在进行中时返回 null。 */
  beginStatus(): number | null;
  canCommitStatus(version: number | null): boolean;
  beginMutation(): number;
  canCommitMutation(version: number): boolean;
  /** 返回是否已无在途写入，调用方可据此决定是否补一次静默刷新。 */
  endMutation(): boolean;
}

export function useWorkspaceSnapshotFence(): WorkspaceSnapshotFence {
  const state = useRef({ version: 0, pendingMutations: 0 });
  return useMemo(
    () =>
      Object.freeze({
        beginStatus() {
          return state.current.pendingMutations === 0 ? state.current.version : null;
        },
        canCommitStatus(version: number | null) {
          return version !== null
            && state.current.pendingMutations === 0
            && state.current.version === version;
        },
        beginMutation() {
          state.current.pendingMutations += 1;
          state.current.version += 1;
          return state.current.version;
        },
        canCommitMutation(version: number) {
          return state.current.version === version;
        },
        endMutation() {
          state.current.pendingMutations = Math.max(0, state.current.pendingMutations - 1);
          return state.current.pendingMutations === 0;
        },
      }),
    [],
  );
}
