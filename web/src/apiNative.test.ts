// @vitest-environment jsdom
//
// 安卓原生文件、目录与封面导入（Java 桥）上下文与异步回调回归测试。
//
// 输入：卷名与目录路径；
// 输出：{ uploaded, failed, failedNames } 或 boolean；
// 预期：1. 必须保留 Java 桥对象的 this 上下文（receiver）；
//       2. WebView 从系统选择器恢复焦点/可见后，若 Java 仍在后台执行 >1.5s 的 SAF 拷贝/抽帧/封面上传，
//          不得提前按取消结算并删掉回调，必须等待 Java 显式回调完成。
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { importFileNative, importFolderNative, pickCoverNative, type MytgfsNativeBridge } from './api';

describe('安卓原生文件与目录选择器 (Java Bridge 上下文与长耗时回调)', () => {
  let nativeBridge: MytgfsNativeBridge;

  beforeEach(() => {
    nativeBridge = {
      pickFileImport(this: MytgfsNativeBridge, _vol: string, _dir: string) {
        if (this !== nativeBridge) {
          throw new Error("Java bridge method can't be invoked on a non-injected object");
        }
        setTimeout(() => {
          const w = window as unknown as {
            _mytgfsFileImport?: (ok: number, failed: number, failedNames?: string[]) => void;
          };
          if (w._mytgfsFileImport) {
            w._mytgfsFileImport(1, 0, []);
          }
        }, 0);
      },
      pickFolderImport(this: MytgfsNativeBridge, _vol: string, _dir: string) {
        if (this !== nativeBridge) {
          throw new Error("Java bridge method can't be invoked on a non-injected object");
        }
        setTimeout(() => {
          const w = window as unknown as {
            _mytgfsFolderImport?: (ok: number, failed: number, failedNames?: string[]) => void;
          };
          if (w._mytgfsFolderImport) {
            w._mytgfsFolderImport(3, 0, []);
          }
        }, 0);
      },
      pickCover(this: MytgfsNativeBridge, _vol: string) {
        if (this !== nativeBridge) {
          throw new Error("Java bridge method can't be invoked on a non-injected object");
        }
        setTimeout(() => {
          const w = window as unknown as {
            _mytgfsCoverPicked?: (ok: boolean) => void;
          };
          if (w._mytgfsCoverPicked) {
            w._mytgfsCoverPicked(true);
          }
        }, 0);
      },
    };

    (window as unknown as { mytgfsNative?: typeof nativeBridge }).mytgfsNative = nativeBridge;
  });

  afterEach(() => {
    vi.useRealTimers();
    const w = window as unknown as {
      mytgfsNative?: unknown;
      _mytgfsFileImport?: unknown;
      _mytgfsFolderImport?: unknown;
      _mytgfsCoverPicked?: unknown;
    };
    delete w.mytgfsNative;
    delete w._mytgfsFileImport;
    delete w._mytgfsFolderImport;
    delete w._mytgfsCoverPicked;
  });

  it('importFileNative 触发文件导入时保留原生对象的 this 上下文', async () => {
    const result = await importFileNative('v1', '/');
    expect(result).toEqual({ uploaded: 1, failed: 0, failedNames: [] });
  });

  it('importFolderNative 触发目录导入时保留原生对象的 this 上下文', async () => {
    const result = await importFolderNative('v1', '/');
    expect(result).toEqual({ uploaded: 3, failed: 0, failedNames: [] });
  });

  it('WebView 恢复焦点后 SAF 文件导入超过 1.5s 时不得提前按取消结算或删除回调', async () => {
    vi.useFakeTimers();
    nativeBridge.pickFileImport = function (this: MytgfsNativeBridge) {
      if (this !== nativeBridge) throw new Error('lost receiver');
      // 模拟用户选完大视频后系统选择器立即关闭（WebView 恢复焦点），但 Java 后台抽帧 + adopt 耗时 5s
      setTimeout(() => {
        window.dispatchEvent(new Event('focus'));
        document.dispatchEvent(new Event('visibilitychange'));
      }, 50);
      setTimeout(() => {
        const w = window as unknown as {
          _mytgfsFileImport?: (ok: number, failed: number, failedNames?: string[]) => void;
        };
        w._mytgfsFileImport?.(2, 0, []);
      }, 5000);
    };

    let settled = false;
    const promise = importFileNative('v1', '/').then((res) => {
      settled = true;
      return res;
    });

    await vi.advanceTimersByTimeAsync(3000);
    expect(settled).toBe(false);
    expect(typeof (window as unknown as { _mytgfsFileImport?: unknown })._mytgfsFileImport).toBe('function');

    await vi.advanceTimersByTimeAsync(2000);
    await expect(promise).resolves.toEqual({ uploaded: 2, failed: 0, failedNames: [] });
    expect((window as unknown as { _mytgfsFileImport?: unknown })._mytgfsFileImport).toBeUndefined();
  });

  it('WebView 恢复焦点后封面上传超过 1.5s 时不得提前按 false 结算或删除回调', async () => {
    vi.useFakeTimers();
    nativeBridge.pickCover = function (this: MytgfsNativeBridge) {
      if (this !== nativeBridge) throw new Error('lost receiver');
      setTimeout(() => {
        window.dispatchEvent(new Event('focus'));
        document.dispatchEvent(new Event('visibilitychange'));
      }, 50);
      setTimeout(() => {
        const w = window as unknown as {
          _mytgfsCoverPicked?: (ok: boolean) => void;
        };
        w._mytgfsCoverPicked?.(true);
      }, 4000);
    };

    let settled = false;
    const promise = pickCoverNative('v1').then((ok) => {
      settled = true;
      return ok;
    });

    await vi.advanceTimersByTimeAsync(3000);
    expect(settled).toBe(false);
    expect(typeof (window as unknown as { _mytgfsCoverPicked?: unknown })._mytgfsCoverPicked).toBe('function');

    await vi.advanceTimersByTimeAsync(1000);
    await expect(promise).resolves.toBe(true);
    expect((window as unknown as { _mytgfsCoverPicked?: unknown })._mytgfsCoverPicked).toBeUndefined();
  });
});
