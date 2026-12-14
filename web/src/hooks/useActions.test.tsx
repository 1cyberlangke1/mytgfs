// @vitest-environment jsdom
import { act, renderHook } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import zhPack from '../locales/zh.json';
import enPack from '../locales/en.json';
import { interpolate, type Translations } from '../utils/i18n';
import type { Locale, NavTab } from '../types';

const mockGetDownloads = vi.fn();

vi.mock('../api', () => ({
  attachVolume: vi.fn(),
  cancelDownload: vi.fn(),
  createVolume: vi.fn(),
  deleteVolume: vi.fn(),
  getDownloads: (...args: unknown[]) => mockGetDownloads(...args),
  localFileURL: vi.fn(() => ''),
  mkdir: vi.fn(),
  moveItems: vi.fn(),
  openDownloadedFile: vi.fn(),
  openDownloads: vi.fn(),
  pauseDownload: vi.fn(),
  pickCoverNative: vi.fn(),
  rebuildVolume: vi.fn(),
  removeDownload: vi.fn(),
  removeItems: vi.fn(),
  resumeDownload: vi.fn(),
  setCover: vi.fn(),
  setVolumeTitle: vi.fn(),
  startDownload: vi.fn(),
}));

vi.mock('../platform', () => ({
  exportNativeFile: vi.fn(),
  platformCaps: { downloads: true },
}));

import { useDownloads } from './useActions';

describe('useDownloads', () => {
  beforeEach(() => {
    mockGetDownloads.mockReset();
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
