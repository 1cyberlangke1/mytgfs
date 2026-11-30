// @vitest-environment jsdom

import { cleanup, renderHook } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { useDesktopDrop } from './useDesktopDrop';

// fireFakeDrag 造一个带 Files 类型的 DragEvent 替身并记录 stopPropagation。
// 输入：dt 待携带的 DataTransfer；输出：派发到 window 的事件对象
// 预期：capture 监听与冒泡监听都能收到，可用于验证捕获阶段先截断传播
function fireFakeDrag(dt: DataTransfer) {
  const event = new Event('dragover', { bubbles: true, cancelable: true }) as DragEvent;
  Object.defineProperty(event, 'dataTransfer', { value: dt });
  const stop = vi.spyOn(event, 'stopPropagation');
  window.dispatchEvent(event);
  return { event, stop };
}

// filesDT 造一个只带 Files 类型的 DataTransfer 替身。
// 输入：无；输出：DataTransfer 替身；预期：types 含 Files，满足外部文件拖放判据
function filesDT(): DataTransfer {
  return {
    types: ['Files'],
    items: [],
    files: [new File([new Uint8Array(1)], 'a.txt')],
  } as unknown as DataTransfer;
}

describe('useDesktopDrop', () => {
  afterEach(() => {
    // 卸载 hook 清掉 window 监听，避免用例之间串扰
    cleanup();
    vi.restoreAllMocks();
  });

  it('外部文件拖放时捕获阶段调用 stopPropagation 截断 Wails 冒泡监听', () => {
    renderHook(() => useDesktopDrop({ onSources: () => {}, notifyError: () => {} }));
    const { event, stop } = fireFakeDrag(filesDT());
    expect(event.defaultPrevented).toBe(true);
    expect(stop).toHaveBeenCalled();
  });

  it('非文件拖放不拦截，站内拖拽照常放行', () => {
    renderHook(() => useDesktopDrop({ onSources: () => {}, notifyError: () => {} }));
    const dt = { types: ['application/x-mytgfs-ids'], items: [], files: [] } as unknown as DataTransfer;
    const { event, stop } = fireFakeDrag(dt);
    expect(event.defaultPrevented).toBe(false);
    expect(stop).not.toHaveBeenCalled();
  });

  it('drop 外部文件后把展开的来源回调给 onSources', async () => {
    const onSources = vi.fn();
    renderHook(() => useDesktopDrop({ onSources, notifyError: () => {} }));
    const dt = {
      types: ['Files'],
      items: [{ kind: 'file', webkitGetAsEntry: () => null, getAsFile: () => new File([new Uint8Array(1)], 'a.txt') }],
      files: [],
    } as unknown as DataTransfer;
    const event = new Event('drop', { bubbles: true, cancelable: true }) as DragEvent;
    Object.defineProperty(event, 'dataTransfer', { value: dt });
    window.dispatchEvent(event);
    await vi.waitFor(() => expect(onSources).toHaveBeenCalledTimes(1));
    const sources = onSources.mock.calls[0]![0];
    expect(sources[0].file.name).toBe('a.txt');
  });
});
