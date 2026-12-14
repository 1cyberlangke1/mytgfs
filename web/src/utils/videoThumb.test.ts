// @vitest-environment jsdom
//
// 缩略图缩放比例与图片/视频统一抽帧入口的回归测试。
//
// 输入：各种原图尺寸、8K 图片、带 EXIF 旋转的 JPEG 与视频 File
// 输出：thumbScale 比例、makeImageThumb / makeUploadThumb 返回的 JPEG Blob
// 预期：比例不超过 1、最长边 <= 320px 且保持宽高比、8K 图片在解码阶段降采样、
//       createImageBitmap 超时与 TypeError 均有安全保护、EXIF 5-8 方向交换宽高、失败静默返回 null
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

// buildJpegWithExif 构造带可选 EXIF 方向标签（0x0112）和 SOF0 宽高的最小 JPEG 文件头。
function buildJpegWithExif(
  width: number,
  height: number,
  orientation?: number,
  littleEndian = true
): Uint8Array<ArrayBuffer> {
  const parts: number[] = [0xff, 0xd8]; // SOI
  if (orientation !== undefined) {
    // APP1: length(2) + "Exif\0\0"(6) + TIFF header(8) + IFD0 count(2) + 1 entry(12) + nextIFD(4) = 34 bytes
    const app1 = new ArrayBuffer(36);
    const b = new Uint8Array(app1);
    const v = new DataView(app1);
    b[0] = 0xff;
    b[1] = 0xe1;
    v.setUint16(2, 34, false);
    b.set([0x45, 0x78, 0x69, 0x66, 0x00, 0x00], 4); // "Exif\0\0"
    const tiff = 10;
    if (littleEndian) {
      b[tiff] = 0x49;
      b[tiff + 1] = 0x49;
    } else {
      b[tiff] = 0x4d;
      b[tiff + 1] = 0x4d;
    }
    v.setUint16(tiff + 2, 0x002a, littleEndian);
    v.setUint32(tiff + 4, 8, littleEndian); // IFD0 offset = 8
    const ifd = tiff + 8;
    v.setUint16(ifd, 1, littleEndian); // 1 entry
    v.setUint16(ifd + 2, 0x0112, littleEndian); // Orientation tag
    v.setUint16(ifd + 4, 3, littleEndian); // SHORT
    v.setUint32(ifd + 6, 1, littleEndian); // count = 1
    v.setUint16(ifd + 10, orientation, littleEndian);
    v.setUint32(ifd + 14, 0, littleEndian); // next IFD = 0
    parts.push(...b);
  }
  // SOF0: FF C0, length=11, precision=8, height(2), width(2), components=1, comp(3)
  const sof = new ArrayBuffer(13);
  const sb = new Uint8Array(sof);
  const sv = new DataView(sof);
  sb[0] = 0xff;
  sb[1] = 0xc0;
  sv.setUint16(2, 11, false);
  sb[4] = 8;
  sv.setUint16(5, height, false);
  sv.setUint16(7, width, false);
  sb[9] = 1;
  parts.push(...sb, 0xff, 0xd9); // EOI
  return new Uint8Array(parts);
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
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  const mockCanvas = () => {
    const drawImage = vi.fn();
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
    return {
      drawImage,
      size: () => ({ width: canvasWidth, height: canvasHeight }),
    };
  };

  it('8K 图片 (7680x4320) 优先使用 createImageBitmap 解码阶段降采样到 <=320px 且保持 16:9', async () => {
    const canvas = mockCanvas();
    const close = vi.fn();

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
    const { width: canvasWidth, height: canvasHeight } = canvas.size();
    expect(Math.max(canvasWidth, canvasHeight)).toBeLessThanOrEqual(320);
    expect(canvasWidth).toBe(320);
    expect(canvasHeight).toBe(180);
    expect(Math.abs(canvasWidth / canvasHeight - 7680 / 4320)).toBeLessThan(0.01);
    expect(canvas.drawImage).toHaveBeenCalledTimes(1);
    expect(close).toHaveBeenCalledTimes(1);
  });

  it('createImageBitmap 超时时在 THUMB_TIMEOUT_MS 后返回 null 并在延迟解析后释放位图', async () => {
    vi.useFakeTimers();
    const close = vi.fn();
    const resolvers: Array<(bmp: { width: number; height: number; close: () => void }) => void> = [];
    vi.stubGlobal(
      'createImageBitmap',
      vi.fn(
        () =>
          new Promise((resolve) => {
            resolvers.push(resolve);
          })
      )
    );

    const file = new File([buildPngHeader(4000, 3000)], 'slow.png', { type: 'image/png' });
    const promise = makeImageThumb(file);
    await vi.advanceTimersByTimeAsync(6000);
    await expect(promise).resolves.toBeNull();

    // 迟到的解码结果也应被及时 close，不泄漏内存
    resolvers[0]?.({ width: 320, height: 240, close });
    await Promise.resolve();
    expect(close).toHaveBeenCalledTimes(1);
  });

  it('createImageBitmap(file, opts) 抛 TypeError 时不对 8K 大图回退无保护全尺寸解码', async () => {
    const createImageBitmapMock = vi.fn(async (_src: unknown, opts?: ImageBitmapOptions) => {
      if (opts) throw new TypeError('resizeWidth not supported');
      return { width: 7680, height: 4320, close: vi.fn() };
    });
    vi.stubGlobal('createImageBitmap', createImageBitmapMock);

    const file = new File([buildPngHeader(7680, 4320)], 'huge-8k.png', { type: 'image/png' });
    await expect(makeImageThumb(file)).resolves.toBeNull();
    expect(createImageBitmapMock).toHaveBeenCalledTimes(1);
  });

  it('JPEG 含 EXIF 方向 5-8 时交换宽高以保持竖图比例', async () => {
    const canvas = mockCanvas();
    const close = vi.fn();
    const createImageBitmapMock = vi.fn(async (_src: unknown, opts?: ImageBitmapOptions) => ({
      width: opts?.resizeWidth ?? 3000,
      height: opts?.resizeHeight ?? 4000,
      close,
    }));
    vi.stubGlobal('createImageBitmap', createImageBitmapMock);

    // 原始编码 4000x3000，EXIF orientation=6（顺时针 90 度）显示为 3000x4000 竖图
    const leFile = new File([buildJpegWithExif(4000, 3000, 6, true)], 'portrait-le.jpg', { type: 'image/jpeg' });
    const leBlob = await makeImageThumb(leFile);
    expect(leBlob).toBeInstanceOf(Blob);
    expect(createImageBitmapMock).toHaveBeenNthCalledWith(1, leFile, {
      resizeWidth: 240,
      resizeHeight: 320,
      resizeQuality: 'medium',
    });
    expect(canvas.size()).toEqual({ width: 240, height: 320 });

    // 大端序 EXIF orientation=8（逆时针 90 度）同样应交换宽高
    const beFile = new File([buildJpegWithExif(4000, 3000, 8, false)], 'portrait-be.jpg', { type: 'image/jpeg' });
    const beBlob = await makeImageThumb(beFile);
    expect(beBlob).toBeInstanceOf(Blob);
    expect(createImageBitmapMock).toHaveBeenNthCalledWith(2, beFile, {
      resizeWidth: 240,
      resizeHeight: 320,
      resizeQuality: 'medium',
    });
  });

  it('无法探测尺寸的大体积文件直接返回 null，避免无界解码超长图', async () => {
    const createImageBitmapMock = vi.fn();
    vi.stubGlobal('createImageBitmap', createImageBitmapMock);

    // 10 MiB 的未知格式头图片（无法 probe 出尺寸）
    const bigUnknown = new File([new Uint8Array(10 << 20)], 'tall-huge.avif', { type: 'image/avif' });
    await expect(makeImageThumb(bigUnknown)).resolves.toBeNull();
    expect(createImageBitmapMock).not.toHaveBeenCalled();
  });

  it('无法探测尺寸的小图解码后若高度超限，canvas 重绘在双轴均缩放到 <=320px', async () => {
    const canvas = mockCanvas();
    const close = vi.fn();
    const createImageBitmapMock = vi.fn(async () => ({
      width: 320,
      height: 6400,
      close,
    }));
    vi.stubGlobal('createImageBitmap', createImageBitmapMock);

    const smallTall = new File(['unknown-header'], 'tall-small.avif', { type: 'image/avif' });
    const blob = await makeImageThumb(smallTall);

    expect(blob).toBeInstanceOf(Blob);
    expect(canvas.size().width).toBe(16);
    expect(canvas.size().height).toBe(320);
    expect(close).toHaveBeenCalledTimes(1);
  });

  it('无 createImageBitmap 时降级到 HTMLImageElement + canvas.toBlob 并释放 ObjectURL', async () => {
    vi.stubGlobal('createImageBitmap', undefined);
    const createObjectURL = vi.fn(() => 'blob:mock-image');
    const revokeObjectURL = vi.fn();
    vi.stubGlobal('URL', { createObjectURL, revokeObjectURL });

    const canvas = mockCanvas();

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
    expect(canvas.size().width).toBe(320);
    expect(canvas.size().height).toBe(180);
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
