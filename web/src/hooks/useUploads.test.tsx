// @vitest-environment jsdom
//
// 上传进度节流与完成批量刷新的回归测试。
//
// 输入：高频 onProgress 回调（50 次）、连续完成的 3 个文件
// 输出：uploadTasks 的已传字节、reloadFiles 调用次数
// 预期：窗口内只落首个进度、尾巴补齐最后一个中间值，
//       ratio=1 立即落到 100%；3 文件连续完成只合并刷新一轮喵
import { act, cleanup, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi, type Mock } from 'vitest';
import type { Translations } from '../utils/i18n';

vi.mock('../api', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../api')>();
  return {
    ...actual,
    uploadFile: vi.fn(),
    uploadPoster: vi.fn(async () => {}),
    importFileNative: vi.fn(),
    importFolderNative: vi.fn(),
    cancelQueueJob: vi.fn(async () => {}),
    clearQueue: vi.fn(async () => {}),
    discardUpload: vi.fn(async () => {}),
  };
});

import { uploadFile } from '../api';
import { useUploads, UPLOAD_PROGRESS_THROTTLE_MS, UPLOAD_RELOAD_BATCH_MS } from './useUploads';

const translations = {
  files: {
    uploadStartedToast: '开始上传 {{name}}',
    uploadTooLarge: '太大 {{name}}',
    uploadEmptyName: '文件名为空',
    importFailedNames: '失败名单 {{names}}',
    folderImportedToast: '导入完成 {{n}}',
    folderImportFailed: '导入失败 {{n}}',
    clipboardFileList: '不支持文件列表',
    clipboardEmpty: '剪贴板为空',
    clipboardDenied: '剪贴板被拒绝',
  },
  overview: {
    queueCancelledToast: '队列任务已取消',
    queueClearedToast: '队列已清理',
  },
} as unknown as Translations;

async function flushMicrotasks(): Promise<void> {
  await act(async () => {
    for (let i = 0; i < 30; i++) await Promise.resolve();
  });
}

describe('useUploads 进度节流与批量刷新', () => {
  let reloadFiles: Mock;
  let reloadState: Mock;

  beforeEach(() => {
    vi.useFakeTimers();
    reloadFiles = vi.fn(async () => {});
    reloadState = vi.fn(async () => ['v1']);
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
    vi.clearAllMocks();
  });

  function mountUploads() {
    return renderHook(() =>
      useUploads({
        t: translations,
        locale: 'zh-CN',
        tRef: { current: translations },
        localeRef: { current: 'zh-CN' },
        activeTab: 'files',
        activeVolumeId: 'v1',
        currentFolderId: null,
        files: [],
        pushToast: vi.fn(() => 'toast-id'),
        setServerQueue: vi.fn(),
        onConnectedRef: { current: () => {} },
        reloadFiles,
        reloadState,
      })
    );
  }

  async function stageAndConfirm(
    result: ReturnType<typeof mountUploads>['result'],
    files: File[]
  ): Promise<void> {
    await act(async () => {
      result.current.handleUploadSources(files.map((file) => ({ file, rel: '' })), 'v1', null);
    });
    const staged = result.current.stagedUploads;
    await act(async () => {
      result.current.handleConfirmUpload(staged);
    });
    await flushMicrotasks();
  }

  it('高频进度被节流，窗口后补齐尾巴且 100% 必达', async () => {
    let onProgress: ((ratio: number) => void) | undefined;
    let resolveUpload!: (value: { path: string; job: number }) => void;
    (uploadFile as Mock).mockImplementation(
      (...args: unknown[]) =>
        new Promise((resolve) => {
          onProgress = args[5] as (ratio: number) => void;
          resolveUpload = resolve as typeof resolveUpload;
        })
    );

    const { result } = mountUploads();
    const file = new File([new Uint8Array(1000)], 'a.txt', { type: 'text/plain' });
    await stageAndConfirm(result, [file]);
    expect(onProgress).toBeDefined();
    expect(result.current.uploadTasks).toHaveLength(1);

    await act(async () => {
      for (let i = 1; i <= 50; i++) onProgress!(i / 100);
    });
    // 节流：窗口内只落第一帧，没有整表反复重渲染到 50% 喵
    expect(result.current.uploadTasks[0]!.transferredBytes).toBe(10);

    await act(async () => {
      await vi.advanceTimersByTimeAsync(UPLOAD_PROGRESS_THROTTLE_MS + 10);
    });
    expect(result.current.uploadTasks[0]!.transferredBytes).toBe(500);

    // 终点立即 flush，不等节流窗口喵
    await act(async () => {
      onProgress!(1);
    });
    expect(result.current.uploadTasks[0]!.transferredBytes).toBe(1000);

    await act(async () => {
      resolveUpload({ path: 'v1/a.txt', job: 0 });
    });
    await flushMicrotasks();
    expect(result.current.uploadTasks[0]!.transferredBytes).toBe(1000);
  });

  it('3 个文件连续完成只合并刷新一轮索引', async () => {
    (uploadFile as Mock).mockImplementation(async (...args: unknown[]) => {
      const cb = args[5] as ((ratio: number) => void) | undefined;
      cb?.(1);
      return { path: 'v1/f.txt', job: 0 };
    });

    const { result } = mountUploads();
    const files = [0, 1, 2].map((i) => new File([`content-${i}`], `f${i}.txt`, { type: 'text/plain' }));
    await stageAndConfirm(result, files);
    await flushMicrotasks();

    expect(result.current.uploadTasks).toHaveLength(3);
    // 批量窗口内不刷，等连续完成攒完再合并喵
    expect(reloadFiles).not.toHaveBeenCalled();

    await act(async () => {
      await vi.advanceTimersByTimeAsync(UPLOAD_RELOAD_BATCH_MS + 10);
    });
    await flushMicrotasks();

    expect(reloadFiles).toHaveBeenCalledTimes(1);
    expect(reloadFiles).toHaveBeenCalledWith(['v1']);
    expect(reloadState).toHaveBeenCalledTimes(1);
  });
});
