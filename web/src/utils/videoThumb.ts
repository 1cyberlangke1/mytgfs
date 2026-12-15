// 上传缩略图生成：上传前在浏览器里为视频抽帧、为图片（含 8K / 大图）降采样，压成轻量 JPEG 一起发出去。
//
// 输入：用户选中的图片或视频 File
// 输出：JPEG Blob；不适用或解码失败返回 null
// 预期：图片优先经 createImageBitmap 在解码阶段按最长边 <= 320px 等比降采样，避免 8K 撑爆内存；
//       视频按 32KB 预算与最坏 bpp 算出缩放比例，质量 55%，只编码一次

const THUMB_BUDGET_BYTES = 32 << 10;
// 最坏每像素位数：质量 55% 下的高噪点画面按 2.5 bit/px 估
const THUMB_WORST_BPP = 2.5;
const THUMB_QUALITY = 0.55;
const THUMB_TIMEOUT_MS = 6000;
const IMAGE_THUMB_MAX_EDGE = 320;
const IMAGE_HEADER_PROBE_BYTES = 64 << 10;
// TypeError 回退与无法探测尺寸时的安全上限，避免在浏览器里无界解码超大/超长图片
const MAX_SAFE_FALLBACK_PIXELS = 2048 * 2048;
const MAX_SAFE_FALLBACK_BYTES = 4 << 20;
const MAX_UNKNOWN_PROBE_BYTES = 8 << 20;

// thumbScale 按预算反推等比缩放比例。
//
// 输入：原图宽高
// 输出：0..1 之间的缩放比例
// 预期：噪点大时自动缩得更狠，小视频不放大
export function thumbScale(width: number, height: number): number {
  if (width <= 0 || height <= 0) return 1;
  const maxPixels = (THUMB_BUDGET_BYTES * 8) / THUMB_WORST_BPP;
  return Math.min(1, Math.sqrt(maxPixels / (width * height)));
}

// thumbPixels 是缩放后允许的最大像素数，供测试断言用。
export const THUMB_MAX_PIXELS = (THUMB_BUDGET_BYTES * 8) / THUMB_WORST_BPP;

// imageThumbDimensions 按最长边 <= 320px 且不超过像素预算计算等比缩放目标宽高。
function imageThumbDimensions(width: number, height: number): { width: number; height: number } {
  if (width <= 0 || height <= 0) return { width: 1, height: 1 };
  const maxEdge = Math.max(width, height);
  const scale = Math.min(1, IMAGE_THUMB_MAX_EDGE / maxEdge, thumbScale(width, height));
  return {
    width: Math.max(1, Math.round(width * scale)),
    height: Math.max(1, Math.round(height * scale)),
  };
}

// isVideoFile 判断这个文件值不值得抽帧。
function isVideoFile(file: File): boolean {
  return (
    file.type.startsWith('video/') ||
    /\.(mp4|m4v|mov|mkv|webm|avi|ogv|3gp)$/i.test(file.name)
  );
}

// isImageFile 判断这个文件是否按图片生成缩略图。
function isImageFile(file: File): boolean {
  return (
    file.type.startsWith('image/') ||
    /\.(jpg|jpeg|png|gif|webp)$/i.test(file.name)
  );
}

// readExifOrientation 从 JPEG APP1 (Exif) 段中解析 TIFF IFD0 的 Orientation 标签（0x0112）。
function readExifOrientation(bytes: Uint8Array, view: DataView, segStart: number, segEnd: number): number {
  // segStart 指向段长之后的 2 字节（即 payload 起点）
  const payload = segStart + 2;
  if (payload + 14 > segEnd) return 1;
  // "Exif\0\0"
  if (
    bytes[payload] !== 0x45 ||
    bytes[payload + 1] !== 0x78 ||
    bytes[payload + 2] !== 0x69 ||
    bytes[payload + 3] !== 0x66 ||
    bytes[payload + 4] !== 0x00 ||
    bytes[payload + 5] !== 0x00
  ) {
    return 1;
  }
  const tiff = payload + 6;
  const b0 = bytes[tiff];
  const b1 = bytes[tiff + 1];
  let littleEndian: boolean;
  if (b0 === 0x49 && b1 === 0x49) littleEndian = true;
  else if (b0 === 0x4d && b1 === 0x4d) littleEndian = false;
  else return 1;

  if (view.getUint16(tiff + 2, littleEndian) !== 0x002a) return 1;
  const ifdOffset = view.getUint32(tiff + 4, littleEndian);
  const ifdStart = tiff + ifdOffset;
  if (ifdStart < tiff || ifdStart + 2 > segEnd) return 1;

  const entries = view.getUint16(ifdStart, littleEndian);
  for (let i = 0; i < entries; i += 1) {
    const entry = ifdStart + 2 + i * 12;
    if (entry + 12 > segEnd) break;
    if (view.getUint16(entry, littleEndian) === 0x0112) {
      return view.getUint16(entry + 8, littleEndian);
    }
  }
  return 1;
}

// probeImageDimensions 仅读取前 64KB 文件头解析常见图片格式（PNG/GIF/WebP/JPEG）的原始宽高，
// JPEG 还会解析 EXIF Orientation（0x0112）并对 5-8 方向交换宽高，
// 以便在 createImageBitmap 解码阶段直接传入精确的 resizeWidth/resizeHeight。
async function probeImageDimensions(file: File): Promise<{ width: number; height: number } | null> {
  try {
    const head = file.slice(0, IMAGE_HEADER_PROBE_BYTES);
    const buf = await head.arrayBuffer();
    if (buf.byteLength < 10) return null;
    const bytes = new Uint8Array(buf);
    const view = new DataView(buf);

    // PNG: 8-byte signature + IHDR chunk (width @ 16, height @ 20)
    if (
      buf.byteLength >= 24 &&
      bytes[0] === 0x89 &&
      bytes[1] === 0x50 &&
      bytes[2] === 0x4e &&
      bytes[3] === 0x47
    ) {
      const width = view.getUint32(16, false);
      const height = view.getUint32(20, false);
      return width > 0 && height > 0 ? { width, height } : null;
    }

    // GIF: "GIF87a" / "GIF89a" (width @ 6, height @ 8 little-endian)
    if (bytes[0] === 0x47 && bytes[1] === 0x49 && bytes[2] === 0x46) {
      const width = view.getUint16(6, true);
      const height = view.getUint16(8, true);
      return width > 0 && height > 0 ? { width, height } : null;
    }

    // WebP: RIFF....WEBP
    if (
      buf.byteLength >= 30 &&
      bytes[0] === 0x52 &&
      bytes[1] === 0x49 &&
      bytes[2] === 0x46 &&
      bytes[3] === 0x46 &&
      bytes[8] === 0x57 &&
      bytes[9] === 0x45 &&
      bytes[10] === 0x42 &&
      bytes[11] === 0x50
    ) {
      const chunk = String.fromCharCode(bytes[12]!, bytes[13]!, bytes[14]!, bytes[15]!);
      if (chunk === 'VP8X') {
        const width = 1 + (bytes[24]! | (bytes[25]! << 8) | (bytes[26]! << 16));
        const height = 1 + (bytes[27]! | (bytes[28]! << 8) | (bytes[29]! << 16));
        return width > 0 && height > 0 ? { width, height } : null;
      }
      if (chunk === 'VP8 ' && buf.byteLength >= 30) {
        const width = view.getUint16(26, true) & 0x3fff;
        const height = view.getUint16(28, true) & 0x3fff;
        return width > 0 && height > 0 ? { width, height } : null;
      }
      if (chunk === 'VP8L' && buf.byteLength >= 25) {
        const bits = view.getUint32(21, true);
        const width = (bits & 0x3fff) + 1;
        const height = ((bits >> 14) & 0x3fff) + 1;
        return width > 0 && height > 0 ? { width, height } : null;
      }
    }

    // JPEG: SOI (0xFF 0xD8) 后扫描 APP1 (EXIF 方向) 与 SOF0..SOF15（排除 DHT/DAC/JPG）
    if (bytes[0] === 0xff && bytes[1] === 0xd8) {
      let offset = 2;
      let orientation = 1;
      let hasExif = false;
      let dims: { width: number; height: number } | null = null;
      while (offset + 4 < buf.byteLength) {
        if (bytes[offset] !== 0xff) break;
        while (offset < buf.byteLength && bytes[offset] === 0xff) offset += 1;
        if (offset >= buf.byteLength) break;
        const marker = bytes[offset]!;
        offset += 1;
        if (marker === 0xd9 || marker === 0xda) break;
        if (offset + 2 > buf.byteLength) break;
        const segLen = view.getUint16(offset, false);
        if (segLen < 2 || offset + segLen > buf.byteLength) break;
        if (marker === 0xe1 && !hasExif) {
          orientation = readExifOrientation(bytes, view, offset, offset + segLen);
          hasExif = true;
        }
        const isSOF =
          (marker >= 0xc0 && marker <= 0xc3) ||
          (marker >= 0xc5 && marker <= 0xc7) ||
          (marker >= 0xc9 && marker <= 0xcb) ||
          (marker >= 0xcd && marker <= 0xcf);
        if (isSOF && segLen >= 7 && !dims) {
          const height = view.getUint16(offset + 3, false);
          const width = view.getUint16(offset + 5, false);
          if (width > 0 && height > 0) dims = { width, height };
        }
        if (dims && hasExif) break;
        offset += segLen;
      }
      if (dims) {
        return orientation >= 5 && orientation <= 8
          ? { width: dims.height, height: dims.width }
          : dims;
      }
    }

    return null;
  } catch {
    return null;
  }
}

// decodeBitmapWithTimeout 用 THUMB_TIMEOUT_MS 保护 createImageBitmap，超时后若迟到解析则立即 close。
function decodeBitmapWithTimeout(
  file: File,
  opts?: ImageBitmapOptions
): Promise<ImageBitmap> {
  return new Promise((resolve, reject) => {
    let settled = false;
    const timer = setTimeout(() => {
      if (settled) return;
      settled = true;
      reject(new Error('timeout'));
    }, THUMB_TIMEOUT_MS);

    const pending = opts ? createImageBitmap(file, opts) : createImageBitmap(file);
    pending.then(
      (bmp) => {
        if (settled) {
          bmp?.close?.();
          return;
        }
        settled = true;
        clearTimeout(timer);
        resolve(bmp);
      },
      (err) => {
        if (settled) return;
        settled = true;
        clearTimeout(timer);
        reject(err);
      }
    );
  });
}

// once 等一次事件；超时就 reject，避免坏文件把上传卡死。
function once(el: HTMLVideoElement, type: 'loadeddata' | 'seeked'): Promise<void> {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => {
      el.removeEventListener(type, onDone);
      el.removeEventListener('error', onError);
      reject(new Error('timeout'));
    }, THUMB_TIMEOUT_MS);
    const onDone = () => {
      clearTimeout(timer);
      el.removeEventListener('error', onError);
      resolve();
    };
    const onError = () => {
      clearTimeout(timer);
      el.removeEventListener(type, onDone);
      reject(new Error('video error'));
    };
    el.addEventListener(type, onDone, { once: true });
    el.addEventListener('error', onError, { once: true });
  });
}

// loadImageElement 用 HTMLImageElement 加载本地 ObjectURL，超时或报错即 reject。
function loadImageElement(url: string): Promise<HTMLImageElement> {
  return new Promise((resolve, reject) => {
    const img = new Image();
    const timer = setTimeout(() => {
      cleanup();
      img.src = '';
      reject(new Error('timeout'));
    }, THUMB_TIMEOUT_MS);
    const cleanup = () => {
      clearTimeout(timer);
      img.removeEventListener('load', onLoad);
      img.removeEventListener('error', onError);
    };
    const onLoad = () => {
      cleanup();
      resolve(img);
    };
    const onError = () => {
      cleanup();
      reject(new Error('image error'));
    };
    img.addEventListener('load', onLoad, { once: true });
    img.addEventListener('error', onError, { once: true });
    img.src = url;
  });
}

// canvasToBlob 按指定质量导出 JPEG。
function canvasToBlob(canvas: HTMLCanvasElement, quality: number): Promise<Blob | null> {
  return new Promise((resolve) => canvas.toBlob(resolve, 'image/jpeg', quality));
}

// drawToThumbBlob 把已解码的图像源绘制到目标尺寸的 canvas 并编码为轻量 JPEG。
async function drawToThumbBlob(
  source: CanvasImageSource,
  srcWidth: number,
  srcHeight: number
): Promise<Blob | null> {
  if (!srcWidth || !srcHeight) return null;
  const { width, height } = imageThumbDimensions(srcWidth, srcHeight);
  const canvas = document.createElement('canvas');
  canvas.width = width;
  canvas.height = height;
  const ctx = canvas.getContext('2d');
  if (!ctx) return null;
  ctx.drawImage(source, 0, 0, width, height);
  return await canvasToBlob(canvas, THUMB_QUALITY);
}

// makeImageThumb 为图片（含 8K / 最高 2 GB）生成轻量 JPEG 缩略图。
//
// 输入：图片 File（其它类型直接返回 null）
// 输出：可直接 PUT 给服务端的 JPEG Blob；失败静默返回 null
// 预期：优先用 createImageBitmap 在解码阶段降采样，避免 8K 图片撑爆内存；无此 API 时降级 HTMLImageElement
export async function makeImageThumb(file: File): Promise<Blob | null> {
  if (!isImageFile(file)) return null;

  if (typeof createImageBitmap === 'function') {
    let bitmap: ImageBitmap | null = null;
    try {
      const probed = await probeImageDimensions(file);
      // 无法探测尺寸且文件较大时直接放弃，避免仅按宽缩放导致超长图无界解码，交由服务端/原生处理
      if (!probed && file.size > MAX_UNKNOWN_PROBE_BYTES) return null;
      const target = probed ? imageThumbDimensions(probed.width, probed.height) : null;
      const opts: ImageBitmapOptions = target
        ? {
            resizeWidth: target.width,
            resizeHeight: target.height,
            resizeQuality: 'medium',
          }
        : {
            resizeWidth: IMAGE_THUMB_MAX_EDGE,
            resizeQuality: 'medium',
          };
      try {
        bitmap = await decodeBitmapWithTimeout(file, opts);
      } catch (err) {
        if (err instanceof TypeError) {
          // 仅对已确认的小图回退无 options 解码；大图或未知尺寸直接返回 null，避免 OOM
          const canSafeFallback =
            probed !== null &&
            probed.width * probed.height <= MAX_SAFE_FALLBACK_PIXELS &&
            file.size <= MAX_SAFE_FALLBACK_BYTES;
          if (!canSafeFallback) return null;
          bitmap = await decodeBitmapWithTimeout(file);
        } else {
          throw err;
        }
      }
      return await drawToThumbBlob(bitmap, bitmap.width, bitmap.height);
    } catch {
      return null;
    } finally {
      bitmap?.close?.();
    }
  }

  const url = URL.createObjectURL(file);
  try {
    const img = await loadImageElement(url);
    return await drawToThumbBlob(img, img.naturalWidth, img.naturalHeight);
  } catch {
    return null;
  } finally {
    URL.revokeObjectURL(url);
  }
}

// makeVideoThumb 抽一帧并压缩。
//
// 输入：视频 File（其它类型直接返回 null）
// 输出：可直接 PUT 给服务端的 JPEG Blob
// 预期：等比缩放到像素预算内后按 55% 编码一次，结果通常在 20~30KB
export async function makeVideoThumb(file: File): Promise<Blob | null> {
  if (!isVideoFile(file)) return null;
  const url = URL.createObjectURL(file);
  const video = document.createElement('video');
  video.preload = 'auto';
  video.muted = true;
  video.playsInline = true;
  video.src = url;
  try {
    await once(video, 'loadeddata');
    const duration = video.duration;
    const seekTo = Number.isFinite(duration) && duration > 2 ? 1 : 0;
    if (seekTo > 0) {
      video.currentTime = seekTo;
      await once(video, 'seeked');
    }
    const vw = video.videoWidth;
    const vh = video.videoHeight;
    if (!vw || !vh) return null;
    // 等比缩放：宽高同乘一个系数，比例由预算反推，不写死尺寸
    const scale = thumbScale(vw, vh);
    const canvas = document.createElement('canvas');
    canvas.width = Math.max(1, Math.floor(vw * scale));
    canvas.height = Math.max(1, Math.floor(vh * scale));
    const ctx = canvas.getContext('2d');
    if (!ctx) return null;
    ctx.drawImage(video, 0, 0, canvas.width, canvas.height);
    return await canvasToBlob(canvas, THUMB_QUALITY);
  } catch {
    return null;
  } finally {
    URL.revokeObjectURL(url);
    // 与 poster.ts 一致：摘掉 src 并 load() 让浏览器立即释放解码缓冲
    video.removeAttribute('src');
    video.load();
  }
}

// makeUploadThumb 是上传流程的统一缩略图入口：图片走 makeImageThumb，视频走 makeVideoThumb。
export async function makeUploadThumb(file: File): Promise<Blob | null> {
  if (isImageFile(file)) return makeImageThumb(file);
  if (isVideoFile(file)) return makeVideoThumb(file);
  return null;
}
