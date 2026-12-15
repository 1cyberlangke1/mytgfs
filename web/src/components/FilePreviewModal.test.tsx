// @vitest-environment jsdom
//
// FilePreviewModal 单元与行为回归测试。
//
// 输入：文件条目与平台能力注入；
// 输出：断言内联预览上限判定逻辑，以及弹窗底部固定操作栏的多端适配；
// 预期：视频/音频永远走 Range 不受 32MB 约束，弹窗底部操作栏固定吸底，避免长内容挤出视口。

import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, within } from '@testing-library/react';
import type { FileItem } from '../types';
import { DICTIONARY } from '../utils/i18n';
import { FilePreviewModal, inlinePreviewBlocked } from './FilePreviewModal';

function installDialogShim() {
  const proto = window.HTMLDialogElement?.prototype;
  if (proto && typeof proto.showModal !== 'function') {
    proto.showModal = function showModal(this: HTMLDialogElement) {
      this.open = true;
    };
    proto.close = function close(this: HTMLDialogElement) {
      this.open = false;
      this.dispatchEvent(new Event('close'));
    };
  }
}

function dummyFile(
  partial: Pick<FileItem, 'id' | 'name'> & Partial<FileItem> & { isDir?: boolean }
): FileItem {
  const isDir = partial.isDir ?? false;
  return {
    volumeId: 'demo',
    parentId: null,
    size: isDir ? 0 : 2048,
    updatedAt: '2026-01-01T00:00:00Z',
    category: isDir ? 'folder' : 'document',
    ...partial,
    isDir,
  };
}

describe('inlinePreviewBlocked', () => {
  beforeEach(() => {
    installDialogShim();
  });

  afterEach(() => {
    cleanup();
  });
  const MB = 1024 * 1024;

  it('大视频不拦：走 Range 窗口', () => {
    expect(inlinePreviewBlocked(200 * MB, 'video', false, false)).toBe(false);
  });

  it('大音频不拦', () => {
    expect(inlinePreviewBlocked(200 * MB, 'audio', false, false)).toBe(false);
  });

  it('大 PDF 要拦：整份读取会吃满内存', () => {
    expect(inlinePreviewBlocked(33 * MB, 'pdf', false, false)).toBe(true);
  });

  it('大文本要拦', () => {
    expect(inlinePreviewBlocked(40 * MB, 'document', false, false)).toBe(true);
  });

  it('小文件不拦', () => {
    expect(inlinePreviewBlocked(1 * MB, 'pdf', false, false)).toBe(false);
  });

  it('本地流覆盖不拦：下载页预览走 /api/downloads/file', () => {
    expect(inlinePreviewBlocked(200 * MB, 'pdf', false, true)).toBe(false);
  });

  it('目录不拦', () => {
    expect(inlinePreviewBlocked(0, 'folder', true, false)).toBe(false);
  });

  it('超过 32 MiB 的图片拦截内联预览并显示过大提示', () => {
    const MB = 1024 * 1024;
    const bigImg = dummyFile({
      id: 'big-img',
      name: 'huge.png',
      category: 'image',
      size: 33 * MB,
      previewUrl: '/api/file?vol=demo&path=%2Fhuge.png&inline=1',
    });

    render(
      <FilePreviewModal
        file={bigImg}
        allFiles={[bigImg]}
        t={DICTIONARY.zh!}
        locale="zh"
        onClose={vi.fn()}
        onDownload={vi.fn()}
      />
    );

    expect(screen.getByText(DICTIONARY.zh!.preview.tooLargeToPreview)).toBeTruthy();
    expect(document.querySelector('img')).toBeNull();
  });

  it('图片预览不重复渲染侧栏缩略图，主区缩略图 404 会回落原图；视频侧栏缩略图 404 会隐藏', () => {
    const imgFile = dummyFile({
      id: 'img-1',
      name: 'pic.png',
      category: 'image',
      size: 1024,
      thumbnailUrl: '/api/thumb?vol=demo&path=%2Fpic.png&side=1',
      previewUrl: '/api/file?vol=demo&path=%2Fpic.png&inline=1',
    });

    const { unmount } = render(
      <FilePreviewModal
        file={imgFile}
        allFiles={[imgFile]}
        t={DICTIONARY.zh!}
        locale="zh"
        onClose={vi.fn()}
        onDownload={vi.fn()}
      />
    );

    expect(screen.queryByAltText('pic.png thumbnail')).toBeNull();

    // 主区图片先请求缩略图，404 后回落到 previewUrl 原图
    const mainImg = screen.getByAltText('pic.png') as HTMLImageElement;
    expect(mainImg.getAttribute('src')).toContain('/api/thumb');
    fireEvent.error(mainImg);
    expect((screen.getByAltText('pic.png') as HTMLImageElement).getAttribute('src')).toBe(imgFile.previewUrl);
    unmount();

    const vidFile = dummyFile({
      id: 'vid-1',
      name: 'clip.mp4',
      category: 'video',
      size: 4096,
      thumbnailUrl: '/api/thumb?vol=demo&path=%2Fclip.mp4&side=1',
    });
    render(
      <FilePreviewModal
        file={vidFile}
        allFiles={[vidFile]}
        t={DICTIONARY.zh!}
        locale="zh"
        onClose={vi.fn()}
        onDownload={vi.fn()}
      />
    );
    const sideThumb = screen.getByAltText('clip.mp4 thumbnail');
    fireEvent.error(sideThumb);
    expect(screen.queryByAltText('clip.mp4 thumbnail')).toBeNull();
  });

  it('关闭或切换文件时释放 video/audio 媒体流与解码器', () => {
    const pauseSpy = vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {});
    const loadSpy = vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {});
    const v1 = dummyFile({ id: 'v1', name: 'a.mp4', category: 'video', size: 1024 });
    const v2 = dummyFile({ id: 'v2', name: 'b.mp4', category: 'video', size: 2048 });

    const { rerender, unmount } = render(
      <FilePreviewModal
        file={v1}
        allFiles={[v1, v2]}
        t={DICTIONARY.zh!}
        locale="zh"
        onClose={vi.fn()}
        onDownload={vi.fn()}
      />
    );

    const videoEl = document.querySelector('video')!;
    const removeAttrSpy = vi.spyOn(videoEl, 'removeAttribute');

    rerender(
      <FilePreviewModal
        file={v2}
        allFiles={[v1, v2]}
        t={DICTIONARY.zh!}
        locale="zh"
        onClose={vi.fn()}
        onDownload={vi.fn()}
      />
    );

    expect(pauseSpy).toHaveBeenCalledTimes(1);
    expect(removeAttrSpy).toHaveBeenCalledWith('src');
    expect(loadSpy).toHaveBeenCalledTimes(1);

    unmount();
    expect(pauseSpy).toHaveBeenCalledTimes(2);
    expect(loadSpy).toHaveBeenCalledTimes(2);
    pauseSpy.mockRestore();
    loadSpy.mockRestore();
  });
});

describe('FilePreviewModal 底部固定操作栏', () => {
  let pauseSpy: ReturnType<typeof vi.spyOn>;
  let loadSpy: ReturnType<typeof vi.spyOn>;

  beforeEach(() => {
    installDialogShim();
    // jsdom 未实现 HTMLMediaElement.pause/load，卸载 audio 元素时会打印未实现告警
    pauseSpy = vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {});
    loadSpy = vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    pauseSpy.mockRestore();
    loadSpy.mockRestore();
  });

  it('渲染固定底栏且包含关闭与下载按钮', () => {
    const file = dummyFile({ id: 'f1', name: 'sample.txt' });
    const onDownload = vi.fn();
    const onClose = vi.fn();

    render(
      <FilePreviewModal
        file={file}
        allFiles={[file]}
        t={DICTIONARY.zh!}
        locale="zh"
        onClose={onClose}
        onDownload={onDownload}
        canDownload
      />
    );

    const downloadBtn = screen.getByRole('button', {
      name: DICTIONARY.zh!.files.actionDownload,
    });
    expect(downloadBtn).toBeTruthy();

    // 底部操作栏具有 shrink-0 与 border-t，保证吸底固定
    const footer = downloadBtn.closest('div');
    expect(footer?.className).toContain('shrink-0');
    expect(footer?.className).toContain('border-t');

    // 弹窗同时具有顶栏 X 按钮与底栏「关闭」按钮
    const closeButtons = screen.getAllByRole('button', {
      name: DICTIONARY.zh!.files.closeDetail,
    });
    expect(closeButtons.length).toBe(2);

    const footerCloseBtn = within(footer!).getByRole('button', {
      name: DICTIONARY.zh!.files.closeDetail,
    });
    expect(footerCloseBtn).toBeTruthy();

    fireEvent.click(downloadBtn);
    expect(onDownload).toHaveBeenCalledWith(file);

    fireEvent.click(footerCloseBtn);
    expect(onClose).toHaveBeenCalled();
  });

  it('支持自定义操作文案（例如下载页的「打开」）', () => {
    const file = dummyFile({ id: 'f2', name: 'song.mp3', category: 'audio' });
    const onDownload = vi.fn();

    render(
      <FilePreviewModal
        file={file}
        allFiles={[file]}
        t={DICTIONARY.zh!}
        locale="zh"
        onClose={vi.fn()}
        onDownload={onDownload}
        canDownload
        actionLabel="系统打开"
      />
    );

    const actionBtn = screen.getByRole('button', { name: '系统打开' });
    expect(actionBtn).toBeTruthy();
  });

  it('当 canDownload 为 false 时隐藏下载按钮但保留关闭按钮', () => {
    const file = dummyFile({ id: 'f3', name: 'image.png', category: 'image' });

    render(
      <FilePreviewModal
        file={file}
        allFiles={[file]}
        t={DICTIONARY.zh!}
        locale="zh"
        onClose={vi.fn()}
        onDownload={vi.fn()}
        canDownload={false}
      />
    );

    expect(
      screen.queryByRole('button', { name: DICTIONARY.zh!.files.actionDownload })
    ).toBeNull();
    const closeButtons = screen.getAllByRole('button', {
      name: DICTIONARY.zh!.files.closeDetail,
    });
    expect(closeButtons.length).toBe(2);
  });
});
