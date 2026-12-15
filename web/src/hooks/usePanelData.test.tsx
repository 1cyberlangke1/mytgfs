// @vitest-environment jsdom
//
// 面板数据启动去重与不可见延迟补拉的回归测试。
//
// 输入：冷启动信号（首次 onConnect + connecting→connected 跃迁）、
//       不可见期间的推送事件、恢复可见后的 visibilitychange/focus
// 输出：getState/listFiles/getSettings/getDownloads 的调用次数
// 预期：冷启动只拉一轮；隐藏期间零请求只攒脏标记，
//       可见时合并补拉一轮且 focus 不重复拉；重连恢复照常全量刷新
import { StrictMode } from 'react';
import { act, cleanup, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from 'vitest';
import type { Translations } from '../utils/i18n';
import type { PushTopic } from '../events';

const push = vi.hoisted(() => ({
  handlers: null as Partial<Record<PushTopic, () => void>> | null,
  opts: null as { onConnect?: () => void; onError?: () => void } | null,
}));

vi.mock('../api', () => ({
  fetchProgress: vi.fn(),
  getState: vi.fn(),
  getSettings: vi.fn(),
  isAbortError: (err: unknown) =>
    (err instanceof DOMException && err.name === 'AbortError') ||
    (err instanceof Error && err.name === 'AbortError'),
  listFiles: vi.fn(),
}));

vi.mock('../events', () => ({
  subscribePush: vi.fn(
    (handlers: Partial<Record<PushTopic, () => void>>, opts: { onConnect?: () => void; onError?: () => void }) => {
      push.handlers = handlers;
      push.opts = opts;
      return vi.fn();
    }
  ),
}));

import { fetchProgress, getSettings, getState, listFiles } from '../api';
import { usePanelData } from './usePanelData';

const translations = {
  errors: {
    state: '状态失败 {{message}}',
    files: '文件失败 {{volume}} {{message}}',
    settings: '设置失败 {{message}}',
    connection: '连接断开',
  },
} as unknown as Translations;

const connectedState = {
  volumes: [{ name: 'v1', title: '', entries: 1, used: 0 }],
  status: { state_code: 'connected' },
};

// flush 推完微任务链并按需推进假时钟，让节流尾巴有机会执行
async function flush(ms = 0): Promise<void> {
  await act(async () => {
    await vi.advanceTimersByTimeAsync(ms);
  });
  await act(async () => {
    for (let i = 0; i < 30; i++) await Promise.resolve();
  });
}

function setHidden(hidden: boolean): void {
  Object.defineProperty(document, 'hidden', { configurable: true, get: () => hidden });
  Object.defineProperty(document, 'visibilityState', {
    configurable: true,
    get: () => (hidden ? 'hidden' : 'visible'),
  });
}

function mountPanel(
  reloadDownloads: Mock,
  extra?: { activeTab?: 'overview' | 'files' | 'settings' | 'downloads'; syncDownloadTasks?: Mock }
) {
  return renderHook(() =>
    usePanelData({
      tRef: { current: translations },
      localeRef: { current: 'zh-CN' },
      setProblem: vi.fn(),
      clearProblem: vi.fn(),
      reloadDownloads,
      activeTab: extra?.activeTab,
      syncDownloadTasks: extra?.syncDownloadTasks,
    })
  );
}

describe('usePanelData 启动去重与隐藏补拉', () => {
  let reloadDownloads: Mock;

  beforeEach(() => {
    vi.useFakeTimers();
    setHidden(false);
    push.handlers = null;
    push.opts = null;
    (getState as Mock).mockImplementation(async () => connectedState);
    (fetchProgress as Mock).mockImplementation(async () => ({
      state_code: 'connected',
      transfers: [],
      queue: [],
      downloadTasks: [],
    }));
    (listFiles as Mock).mockImplementation(async () => []);
    (getSettings as Mock).mockImplementation(async () => ({ schema: [], values: {}, rawConfigText: '' }));
    reloadDownloads = vi.fn(async () => {});
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.clearAllMocks();
  });

  it('冷启动只拉一轮：首次 onConnect 与状态跃迁不重复请求', async () => {
    mountPanel(reloadDownloads);
    await flush();

    expect(getState).toHaveBeenCalledTimes(1);
    expect(listFiles).toHaveBeenCalledTimes(1);
    expect(getSettings).toHaveBeenCalledTimes(1);

    // 模拟网页版 ready 晚到（首次连接信号）：仍不重复首拉
    await act(async () => {
      push.opts?.onConnect?.();
    });
    await flush();

    expect(getState).toHaveBeenCalledTimes(1);
    expect(listFiles).toHaveBeenCalledTimes(1);
    expect(getSettings).toHaveBeenCalledTimes(1);
  });

  it('重连后的 onConnect 触发全量刷新', async () => {
    mountPanel(reloadDownloads);
    await flush();
    await act(async () => {
      push.opts?.onConnect?.();
    });
    await flush();
    expect(listFiles).toHaveBeenCalledTimes(1);

    await act(async () => {
      push.opts?.onConnect?.();
    });
    await flush(1500);

    expect(getState).toHaveBeenCalledTimes(2);
    expect(listFiles).toHaveBeenCalledTimes(2);
    expect(reloadDownloads).toHaveBeenCalledTimes(1);
  });

  it('不可见期间推送只攒脏标记，可见时合并补拉且 focus 不双拉', async () => {
    mountPanel(reloadDownloads);
    await flush();
    const baseState = (getState as Mock).mock.calls.length;
    const baseFiles = (listFiles as Mock).mock.calls.length;
    const baseSettings = (getSettings as Mock).mock.calls.length;

    setHidden(true);
    await act(async () => {
      push.handlers?.status?.();
      push.handlers?.progress?.();
      push.handlers?.config?.();
      push.handlers?.status?.();
    });
    await flush(2000);

    expect(getState).toHaveBeenCalledTimes(baseState);
    expect(listFiles).toHaveBeenCalledTimes(baseFiles);
    expect(getSettings).toHaveBeenCalledTimes(baseSettings);
    expect(reloadDownloads).not.toHaveBeenCalled();

    setHidden(false);
    await act(async () => {
      document.dispatchEvent(new Event('visibilitychange'));
    });
    await flush();

    expect(getState).toHaveBeenCalledTimes(baseState + 1);
    expect(listFiles).toHaveBeenCalledTimes(baseFiles + 1);
    expect(getSettings).toHaveBeenCalledTimes(baseSettings + 1);
    expect(reloadDownloads).toHaveBeenCalledTimes(1);

    // focus 紧随其后：脏标记已清，去重窗口内不再补拉
    await act(async () => {
      window.dispatchEvent(new Event('focus'));
    });
    await flush();
    expect(getState).toHaveBeenCalledTimes(baseState + 1);
    expect(listFiles).toHaveBeenCalledTimes(baseFiles + 1);
  });

  it('reconnecting 恢复到 connected 时自动补拉', async () => {
    mountPanel(reloadDownloads);
    await flush();
    const baseFiles = (listFiles as Mock).mock.calls.length;

    (getState as Mock).mockImplementation(async () => ({
      volumes: [{ name: 'v1', title: '', entries: 1, used: 0 }],
      status: { state_code: 'reconnecting' },
    }));
    await act(async () => {
      push.handlers?.status?.();
    });
    await flush();

    (getState as Mock).mockImplementation(async () => connectedState);
    await act(async () => {
      push.handlers?.progress?.();
    });
    await flush(2500);

    expect((listFiles as Mock).mock.calls.length).toBeGreaterThan(baseFiles);
    expect(reloadDownloads).toHaveBeenCalled();
  });

  it('相同状态重复推送时 volumes/caps/serverQueue/serverTransfers 保留旧引用', async () => {
    const view = mountPanel(reloadDownloads);
    await flush();
    const volumesBefore = view.result.current.volumes;
    const capsBefore = view.result.current.caps;
    const queueBefore = view.result.current.serverQueue;
    const transfersBefore = view.result.current.serverTransfers;

    await act(async () => {
      push.handlers?.status?.();
    });
    await flush(600);

    expect(getState).toHaveBeenCalledTimes(2);
    expect(view.result.current.volumes).toBe(volumesBefore);
    expect(view.result.current.caps).toBe(capsBefore);
    expect(view.result.current.serverQueue).toBe(queueBefore);
    expect(view.result.current.serverTransfers).toBe(transfersBefore);
  });

  it('StrictMode 重挂后仍只首拉一轮', async () => {
    renderHook(
      () =>
        usePanelData({
          tRef: { current: translations },
          localeRef: { current: 'zh-CN' },
          setProblem: vi.fn(),
          clearProblem: vi.fn(),
          reloadDownloads,
        }),
      { wrapper: StrictMode }
    );
    await flush(600);

    expect(getState).toHaveBeenCalledTimes(1);
    expect(listFiles).toHaveBeenCalledTimes(1);
    expect(getSettings).toHaveBeenCalledTimes(1);
  });

  it('progress 事件调用轻量 fetchProgress 刷新上传与下载任务，纯上传或非下载页时不请求 /api/downloads', async () => {
    const syncDownloadTasks = vi.fn();
    const view = mountPanel(reloadDownloads, { activeTab: 'files', syncDownloadTasks });
    await flush();

    (fetchProgress as Mock).mockImplementation(async () => ({
      state_code: 'connected',
      transfers: [],
      queue: [{ id: 7, volume: 'v1', kind: 'upload', name: 'demo.bin', state: 'running', attempt: 1, done: 512, size: 1024 }],
      downloadTasks: [{ id: 't1', name: 'a.zip', vol: 'v1', path: '/a.zip', size: 100, done: 40, state: 'running' }],
    }));

    await act(async () => {
      push.handlers?.progress?.();
    });
    await flush(500);
    await act(async () => {
      push.handlers?.progress?.();
    });
    await flush(500);

    expect(fetchProgress).toHaveBeenCalledTimes(2);
    expect(getState).toHaveBeenCalledTimes(1);
    expect(reloadDownloads).not.toHaveBeenCalled();
    expect(view.result.current.serverQueue).toHaveLength(1);
    expect(view.result.current.serverQueue[0]?.fileName).toBe('demo.bin');
    expect(syncDownloadTasks).toHaveBeenCalledWith([
      { id: 't1', name: 'a.zip', vol: 'v1', path: '/a.zip', size: 100, done: 40, state: 'running' },
    ]);
  });

  it('相同 progress 快照重复推送时保留 serverTransfers 与 serverQueue 旧引用', async () => {
    const view = mountPanel(reloadDownloads, { activeTab: 'overview' });
    await flush();

    (fetchProgress as Mock).mockImplementation(async () => ({
      state_code: 'connected',
      transfers: [],
      queue: [{ id: 9, volume: 'v1', kind: 'upload', name: 'same.bin', state: 'running', attempt: 1, done: 200, size: 1000 }],
      downloadTasks: [],
    }));

    await act(async () => {
      push.handlers?.progress?.();
    });
    await flush(500);
    const queueBefore = view.result.current.serverQueue;
    const transfersBefore = view.result.current.serverTransfers;

    await act(async () => {
      push.handlers?.progress?.();
    });
    await flush(500);

    expect(fetchProgress).toHaveBeenCalledTimes(2);
    expect(view.result.current.serverQueue).toBe(queueBefore);
    expect(view.result.current.serverTransfers).toBe(transfersBefore);
  });

  it('aborts older reloadFiles request and ignores stale response on overlapping refresh', async () => {
    const view = mountPanel(reloadDownloads);
    await flush();

    const signals: Array<AbortSignal | undefined> = [];
    let resolveSlow!: (v: unknown) => void;
    let resolveFast!: (v: unknown) => void;
    const slowReq = new Promise((r) => {
      resolveSlow = r;
    });
    const fastReq = new Promise((r) => {
      resolveFast = r;
    });

    (listFiles as Mock)
      .mockImplementationOnce((_vol: string, _all?: boolean, _dir?: string, signal?: AbortSignal) => {
        signals.push(signal);
        return slowReq;
      })
      .mockImplementationOnce((_vol: string, _all?: boolean, _dir?: string, signal?: AbortSignal) => {
        signals.push(signal);
        return fastReq;
      });

    let p1!: Promise<void>;
    let p2!: Promise<void>;
    await act(async () => {
      p1 = view.result.current.reloadFiles(['v1']);
      p2 = view.result.current.reloadFiles(['v1']);
    });

    expect(signals[0]).toBeInstanceOf(AbortSignal);
    expect(signals[0]?.aborted).toBe(true);
    expect(signals[1]?.aborted).toBe(false);

    await act(async () => {
      resolveFast([
        { id: 'new-1', volumeId: 'v1', parentId: null, name: 'fresh.txt', isDir: false, size: 10, updatedAt: '', category: 'document', path: '/fresh.txt' },
      ]);
      await p2;
    });
    expect(view.result.current.files.map((f) => f.id)).toEqual(['new-1']);

    await act(async () => {
      resolveSlow([
        { id: 'old-1', volumeId: 'v1', parentId: null, name: 'stale.txt', isDir: false, size: 5, updatedAt: '', category: 'document', path: '/stale.txt' },
      ]);
      await p1;
    });
    expect(view.result.current.files.map((f) => f.id)).toEqual(['new-1']);
  });

  it('aborts older reloadState request and ignores stale response on overlapping refresh', async () => {
    const view = mountPanel(reloadDownloads);
    await flush();

    const signals: Array<AbortSignal | undefined> = [];
    let resolveSlow!: (v: unknown) => void;
    let resolveFast!: (v: unknown) => void;
    const slowReq = new Promise((r) => {
      resolveSlow = r;
    });
    const fastReq = new Promise((r) => {
      resolveFast = r;
    });

    (getState as Mock)
      .mockImplementationOnce((signal?: AbortSignal) => {
        signals.push(signal);
        return slowReq;
      })
      .mockImplementationOnce((signal?: AbortSignal) => {
        signals.push(signal);
        return fastReq;
      });

    let p1!: Promise<string[] | null>;
    let p2!: Promise<string[] | null>;
    await act(async () => {
      p1 = view.result.current.reloadState();
      p2 = view.result.current.reloadState();
    });

    expect(signals[0]).toBeInstanceOf(AbortSignal);
    expect(signals[0]?.aborted).toBe(true);
    expect(signals[1]?.aborted).toBe(false);

    await act(async () => {
      resolveFast({ volumes: [{ name: 'v2', title: 'New', entries: 0, used: 0 }], status: { state_code: 'connected' } });
      await p2;
    });
    expect(view.result.current.volumes.map((v) => v.id)).toEqual(['v2']);

    await act(async () => {
      resolveSlow({ volumes: [{ name: 'v1', title: 'Old', entries: 0, used: 0 }], status: { state_code: 'connected' } });
      await p1;
    });
    expect(view.result.current.volumes.map((v) => v.id)).toEqual(['v2']);
  });

  it('aborts in-flight requests on unmount without reporting abort errors', async () => {
    const setProblem = vi.fn();
    let capturedSignal: AbortSignal | undefined;
    let rejectReq!: (e: unknown) => void;

    const view = renderHook(() =>
      usePanelData({
        tRef: { current: translations },
        localeRef: { current: 'zh-CN' },
        setProblem,
        clearProblem: vi.fn(),
        reloadDownloads,
      })
    );
    await flush();

    (listFiles as Mock).mockImplementationOnce((_vol: string, _all?: boolean, _dir?: string, signal?: AbortSignal) => {
      capturedSignal = signal;
      return new Promise((_r, rej) => {
        rejectReq = rej;
      });
    });

    let p!: Promise<void>;
    await act(async () => {
      p = view.result.current.reloadFiles(['v1']);
    });

    view.unmount();
    expect(capturedSignal).toBeInstanceOf(AbortSignal);
    expect(capturedSignal?.aborted).toBe(true);

    const abortErr = new DOMException('Aborted', 'AbortError');
    await act(async () => {
      rejectReq(abortErr);
      await p;
    });
    expect(setProblem).not.toHaveBeenCalled();
  });
});
