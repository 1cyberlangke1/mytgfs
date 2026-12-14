// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import zhPack from '../locales/zh.json';
import enPack from '../locales/en.json';
import { interpolate, type Translations } from '../utils/i18n';
import type { FileItem, Locale, NavTab } from '../types';

const mockGetDownloads = vi.fn();
const mockMoveItems = vi.fn();
const mockRemoveItems = vi.fn();

vi.mock('../api', () => ({
  attachVolume: vi.fn(),
  cancelDownload: vi.fn(),
  createVolume: vi.fn(),
  deleteVolume: vi.fn(),
  getDownloads: (...args: unknown[]) => mockGetDownloads(...args),
  localFileURL: vi.fn(() => ''),
  mkdir: vi.fn(),
  moveItems: (...args: unknown[]) => mockMoveItems(...args),
  openDownloadedFile: vi.fn(),
  openDownloads: vi.fn(),
  pauseDownload: vi.fn(),
  pickCoverNative: vi.fn(),
  rebuildVolume: vi.fn(),
  removeDownload: vi.fn(),
  removeItems: (...args: unknown[]) => mockRemoveItems(...args),
  resumeDownload: vi.fn(),
  setCover: vi.fn(),
  setVolumeTitle: vi.fn(),
  startDownload: vi.fn(),
}));

vi.mock('../platform', () => ({
  exportNativeFile: vi.fn(),
  platformCaps: { downloads: true },
}));

import { useDownloads, useFileActions } from './useActions';

describe('useDownloads', () => {
  beforeEach(() => {
    mockGetDownloads.mockReset();
    mockMoveItems.mockReset();
    mockRemoveItems.mockReset();
  });

  it('keeps reloadDownloads and startFileDownload stable across locale switches without stale closures', async () => {
    const pushToast = vi.fn(() => 'toast-1');
    const dismissToast = vi.fn();
    const setProblem = vi.fn();
    const clearProblem = vi.fn();
    const setLocalPreview = vi.fn();

    const zhT = zhPack as unknown as Translations;
    const enT = enPack as unknown as Translations;

    const { result, rerender } = renderHook(
      ({ t, locale }: { t: Translations; locale: Locale }) =>
        useDownloads({
          activeTab: 'overview' as NavTab,
          t,
          locale,
          pushToast,
          dismissToast,
          setProblem,
          clearProblem,
          localPreview: null,
          setLocalPreview,
        }),
      { initialProps: { t: zhT, locale: 'zh' as Locale } }
    );

    const initialReloadDownloads = result.current.reloadDownloads;
    const initialStartFileDownload = result.current.startFileDownload;

    rerender({ t: enT, locale: 'en' });

    expect(result.current.reloadDownloads).toBe(initialReloadDownloads);
    expect(result.current.startFileDownload).toBe(initialStartFileDownload);

    mockGetDownloads.mockRejectedValueOnce(new Error('network boom'));
    await act(async () => {
      await initialReloadDownloads();
    });

    expect(setProblem).toHaveBeenCalledWith(
      'downloads',
      interpolate(enT.errors.downloads, { message: 'network boom' }, 'en')
    );
  });
});

describe('useFileActions 批量移动/删除部分失败反馈', () => {
  const sampleFiles: FileItem[] = [
    {
      id: '/ok.txt',
      volumeId: 'demo',
      parentId: null,
      name: 'ok.txt',
      isDir: false,
      size: 10,
      updatedAt: '2026-01-01T00:00:00Z',
      category: 'document',
    },
    {
      id: '/locked.txt',
      volumeId: 'demo',
      parentId: null,
      name: 'locked.txt',
      isDir: false,
      size: 20,
      updatedAt: '2026-01-01T00:00:00Z',
      category: 'document',
    },
  ];

  beforeEach(() => {
    mockMoveItems.mockReset();
    mockRemoveItems.mockReset();
  });

  it('handleDeleteItems 在 200 部分失败时仍刷新列表并弹出含 failed 明细的错误提示', async () => {
    const pushToast = vi.fn(() => 'toast-del');
    const dismissToast = vi.fn();
    const reloadFiles = vi.fn(async () => undefined);
    const zhT = zhPack as unknown as Translations;

    mockRemoveItems.mockResolvedValueOnce({
      removed: 1,
      failed: [{ path: '/locked.txt', error: 'locked' }],
    });

    const { result } = renderHook(() =>
      useFileActions({
        files: sampleFiles,
        t: zhT,
        locale: 'zh',
        pushToast,
        dismissToast,
        reloadFiles,
      })
    );

    await act(async () => {
      result.current.handleDeleteItems(['/ok.txt', '/locked.txt']);
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(reloadFiles).toHaveBeenCalledWith(['demo']);
    expect(pushToast).toHaveBeenCalledWith(expect.stringContaining('/locked.txt: locked'), 'error');
    expect(pushToast).not.toHaveBeenCalledWith(zhT.files.deletedToast, 'success');
  });

  it('handleBatchMoveItems 在 200 部分失败时仍刷新列表并弹出含 failed 明细的错误提示', async () => {
    const pushToast = vi.fn(() => 'toast-move');
    const dismissToast = vi.fn();
    const reloadFiles = vi.fn(async () => undefined);
    const zhT = zhPack as unknown as Translations;

    mockMoveItems.mockResolvedValueOnce({
      moved: 1,
      failed: [{ path: '/locked.txt', error: 'permission denied' }],
    });

    const { result } = renderHook(() =>
      useFileActions({
        files: sampleFiles,
        t: zhT,
        locale: 'zh',
        pushToast,
        dismissToast,
        reloadFiles,
      })
    );

    await act(async () => {
      result.current.handleBatchMoveItems(['/ok.txt', '/locked.txt'], '/dest');
      await Promise.resolve();
      await Promise.resolve();
    });

    expect(reloadFiles).toHaveBeenCalledWith(['demo']);
    expect(pushToast).toHaveBeenCalledWith(expect.stringContaining('/locked.txt: permission denied'), 'error');
    expect(pushToast).not.toHaveBeenCalledWith(zhT.files.itemMovedRenamedToast, 'success');
  });
});
