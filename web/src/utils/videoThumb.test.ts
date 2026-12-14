// @vitest-environment jsdom
//
// 缩略图缩放比例与图片/视频统一抽帧入口的回归测试。
//
// 输入：各种原图尺寸、8K 图片与视频 File
// 输出：thumbScale 比例、makeImageThumb / makeUploadThumb 返回的 JPEG Blob
// 预期：比例不超过 1、最长边 <= 320px 且保持宽高比、8K 图片在解码阶段降采样、失败静默返回 null
import { afterEach, describe, expect, it, vi } from 'vitest';
import { THUMB_MAX_PIXELS, makeImageThumb, makeUploadThumb, makeVideoThumb, thumbScale } from './videoThumb';

// buildPngHeader 构造带指定宽高的最小 PNG 文件头（IHDR），供 8K 尺寸探测测试使用。
function buildPngHeader(width: number, height: number): Uint8Array<ArrayBuffer> {
  const buf = new ArrayBuffer(24);
  const bytes = new Uint8Array(buf);
  // PNG 签名
  bytes.set([0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a], 0);
  // IHDR chunk length (13) + type 'IHDR'
  bytes.set([0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52], 8);
  const view = new DataView(buf);
  view.setUint32(16, width, false);
  view.setUint32(20, height, false);
  return bytes;
}

describe('thumbScale', () => {
  it('小图不放大', () => {
    expect(thumbScale(320, 180)).toBe(1);
    expect(thumbScale(100, 100)).toBe(1);
  });

  it('大图按预算缩到像素上限内', () => {
    const cases: Array<[number, number]> = [
      [3840, 2160],
      [1920, 1080],
      [1080, 1920],
      [4000, 3000],
    ];
    for (const [w, h] of cases) {
      const scale = thumbScale(w, h);
      expect(scale).toBeLessThan(1);
      const tw = Math.max(1, Math.floor(w * scale));
      const th = Math.max(1, Math.floor(h * scale));
      expect(tw * th).toBeLessThanOrEqual(Math.ceil(THUMB_MAX_PIXELS));
      // 宽高比误差控制在 1% 以内
      expect(Math.abs((tw / th) / (w / h) - 1)).toBeLessThan(0.01);
    }
  });

  it('非法尺寸回落到 1', () => {
    expect(thumbScale(0, 1080)).toBe(1);
    expect(thumbScale(1920, 0)).toBe(1);
    expect(thumbScale(-1, -1)).toBe(1);
  });

  it('预算对应 32KB 与 2.5bit/px', () => {
    expect(THUMB_MAX_PIXELS).toBe((32 * 1024 * 8) / 2.5);
  });
});

describe('makeImageThumb & makeUploadThumb', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('8K 图片 (7680x4320) 优先使用 createImageBitmap 解码阶段降采样到 <=320px 且保持 16:9', async () => {
    const drawImage = vi.fn();
    const close = vi.fn();
    let canvasWidth = 0;
    let canvasHeight = 0;

    const origCreateElement = document.createElement.bind(document);
    vi.spyOn(document, 'createElement').mockImplementation((tagName: string) => {
      const el = origCreateElement(tagName);
      if (tagName === 'canvas') {
        const canvas = el as HTMLCanvasElement;
        vi.spyOn(canvas, 'getContext').mockReturnValue({
          drawImage: (...args: unknown[]) => {
            canvasWidth = canvas.width;
            canvasHeight = canvas.height;
            drawImage(...args);
          },
        } as unknown as CanvasRenderingContext2D);
        vi.spyOn(canvas, 'toBlob').mockImplementation((cb, type) => {
          cb(new Blob(['jpeg-thumb'], { type: type ?? 'image/jpeg' }));
        });
      }
      return el;
    });

    const createImageBitmapMock = vi.fn(async (_src: unknown, opts?: ImageBitmapOptions) => ({
      width: opts?.resizeWidth ?? 7680,
      height: opts?.resizeHeight ?? 4320,
      close,
    }));
    vi.stubGlobal('createImageBitmap', createImageBitmapMock);

    const file = new File([buildPngHeader(7680, 4320)], 'wall-8k.png', { type: 'image/png' });
    const blob = await makeUploadThumb(file);

    expect(blob).toBeInstanceOf(Blob);
    expect(blob?.type).toBe('image/jpeg');
    expect(createImageBitmapMock).toHaveBeenCalledTimes(1);
    expect(createImageBitmapMock).toHaveBeenCalledWith(file, {
      resizeWidth: 320,
      resizeHeight: 180,
      resizeQuality: 'medium',
    });
    expect(Math.max(canvasWidth, canvasHeight)).toBeLessThanOrEqual(320);
    expect(canvasWidth).toBe(320);
    expect(canvasHeight).toBe(180);
    expect(Math.abs(canvasWidth / canvasHeight - 7680 / 4320)).toBeLessThan(0.01);
    expect(drawImage).toHaveBeenCalledTimes(1);
    expect(close).toHaveBeenCalledTimes(1);
  });

  it('无 createImageBitmap 时降级到 HTMLImageElement + canvas.toBlob 并释放 ObjectURL', async () => {
    vi.stubGlobal('createImageBitmap', undefined);
    const createObjectURL = vi.fn(() => 'blob:mock-image');
    const revokeObjectURL = vi.fn();
    vi.stubGlobal('URL', { createObjectURL, revokeObjectURL });

    let canvasWidth = 0;
    let canvasHeight = 0;
    const origCreateElement = document.createElement.bind(document);
    vi.spyOn(document, 'createElement').mockImplementation((tagName: string) => {
      const el = origCreateElement(tagName);
      if (tagName === 'canvas') {
        const canvas = el as HTMLCanvasElement;
        vi.spyOn(canvas, 'getContext').mockReturnValue({
          drawImage: () => {
            canvasWidth = canvas.width;
            canvasHeight = canvas.height;
          },
        } as unknown as CanvasRenderingContext2D);
        vi.spyOn(canvas, 'toBlob').mockImplementation((cb, type) => {
          cb(new Blob(['fallback-thumb'], { type: type ?? 'image/jpeg' }));
        });
      }
      return el;
    });

    class FakeImage {
      naturalWidth = 7680;
      naturalHeight = 4320;
      onload: (() => void) | null = null;
      onerror: (() => void) | null = null;
      private listeners = new Map<string, Array<() => void>>();

      addEventListener(type: string, fn: () => void) {
        const list = this.listeners.get(type) ?? [];
        list.push(fn);
        this.listeners.set(type, list);
      }

      removeEventListener(type: string, fn: () => void) {
        const list = this.listeners.get(type) ?? [];
        this.listeners.set(
          type,
          list.filter((item) => item !== fn)
        );
      }

      set src(_val: string) {
        queueMicrotask(() => {
          this.onload?.();
          for (const fn of this.listeners.get('load') ?? []) fn();
        });
      }
    }
    vi.stubGlobal('Image', FakeImage);

    // 仅靠扩展名识别且 MIME 为空也应支持
    const file = new File(['raw-bytes'], 'photo.webp', { type: '' });
    const blob = await makeImageThumb(file);

    expect(blob).toBeInstanceOf(Blob);
    expect(blob?.type).toBe('image/jpeg');
    expect(canvasWidth).toBe(320);
    expect(canvasHeight).toBe(180);
    expect(createObjectURL).toHaveBeenCalledWith(file);
    expect(revokeObjectURL).toHaveBeenCalledWith('blob:mock-image');
  });

  it('图片解码失败时静默返回 null 不阻塞上传', async () => {
    vi.stubGlobal(
      'createImageBitmap',
      vi.fn(async () => {
        throw new Error('decode failed');
      })
    );
    const file = new File(['corrupt'], 'bad.jpg', { type: 'image/jpeg' });
    await expect(makeImageThumb(file)).resolves.toBeNull();
  });

  it('非图片非视频文件返回 null，且保留 makeVideoThumb 兼容导出', async () => {
    const txt = new File(['hello'], 'notes.txt', { type: 'text/plain' });
    await expect(makeUploadThumb(txt)).resolves.toBeNull();
    await expect(makeVideoThumb(txt)).resolves.toBeNull();
  });
});
