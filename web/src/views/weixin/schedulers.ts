/**
 * 微信视图的调度辅助：扫码轮询调度器与逐帧调度器。
 * 翻译自 @xmanrui/dsh-im（MIT License, Copyright (c) 2026 xmanrui）plugin-src/client/lifecycle.js。
 */
import { useCallback, useEffect, useRef } from 'react';

export interface PollScheduler {
  readonly disposed: boolean;
  schedule(callback: () => void | Promise<void>, delayMs: number): boolean;
  dispose(): void;
}

/** 单次只保留一个待执行定时器的轮询调度器，dispose 后忽略任何后续调度。 */
export function createPollScheduler(env: {
  setTimeoutFn: (callback: () => void, delayMs: number) => number;
  clearTimeoutFn: (timer: number) => void;
}): PollScheduler {
  let disposed = false;
  let timer: number | undefined;

  return {
    get disposed() {
      return disposed;
    },
    schedule(callback, delayMs) {
      if (disposed) {
        return false;
      }
      if (timer !== undefined) {
        env.clearTimeoutFn(timer);
      }
      timer = env.setTimeoutFn(() => {
        timer = undefined;
        if (!disposed) {
          void callback();
        }
      }, delayMs);
      return true;
    },
    dispose() {
      if (disposed) {
        return;
      }
      disposed = true;
      if (timer !== undefined) {
        env.clearTimeoutFn(timer);
      }
      timer = undefined;
    },
  };
}

/** 同一 key 的新调度会取消该 key 上一次尚未执行的帧，避免提示语连发时堆叠。 */
export function useAnimationFrameScheduler(): (callback: () => void, key?: string) => boolean {
  const framesRef = useRef(new Set<number>());
  const keyedRef = useRef(new Map<string, number>());
  const disposedRef = useRef(false);

  useEffect(() => {
    disposedRef.current = false;
    const frames = framesRef.current;
    const keyed = keyedRef.current;
    return () => {
      disposedRef.current = true;
      for (const frame of frames) {
        window.cancelAnimationFrame(frame);
      }
      frames.clear();
      keyed.clear();
    };
  }, []);

  return useCallback((callback: () => void, key?: string) => {
    if (disposedRef.current) {
      return false;
    }
    const frames = framesRef.current;
    const keyed = keyedRef.current;
    if (key !== undefined) {
      const previous = keyed.get(key);
      if (previous !== undefined) {
        keyed.delete(key);
        frames.delete(previous);
        window.cancelAnimationFrame(previous);
      }
    }
    let completed = false;
    const frame = window.requestAnimationFrame(() => {
      completed = true;
      frames.delete(frame);
      if (key !== undefined && keyed.get(key) === frame) {
        keyed.delete(key);
      }
      if (!disposedRef.current) {
        callback();
      }
    });
    if (!completed) {
      frames.add(frame);
      if (key !== undefined) {
        keyed.set(key, frame);
      }
    }
    return true;
  }, []);
}
