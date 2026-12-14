// @vitest-environment jsdom
//
// 上传分片直发 Blob 与图片/视频缩略图上传的回归测试（Wails #6530）。
//
// 输入：大于一个分片（4 MiB）的 File，以及 8K 图片与视频 File
// 输出：每片的请求体、进度回调与 PUT /api/upload/thumb 请求
// 预期：XHR 收到的是 Blob 而非 ArrayBuffer，不做整块拷贝；
//       图片与视频均走 makeUploadThumb 并触发 PUT /api/upload/thumb；
//       缩略图瞬时失败按 150ms/300ms 重试最多 2 次，4xx 不重试，最终失败也不得中止或丢弃主上传；进度最终到达 1
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const makeUploadThumbMock = vi.fn(async (_file: File) => new Blob(['thumb'], { type: 'image/jpeg' }));

vi.mock('./utils/videoThumb', () => ({
  makeVideoThumb: vi.fn(async () => new Blob(['video-thumb'], { type: 'image/jpeg' })),
  makeUploadThumb: (file: File) => makeUploadThumbMock(file),
  thumbScale: () => 1,
  THUMB_MAX_PIXELS: 1,
}));

import { uploadFile } from './api';

interface FetchCall {
  url: string;
  init?: RequestInit;
}

// FakeXHR 只记录请求体并回一个确认 offset；进度按整片 loaded 触发一次
class FakeXHR {
  static instances: FakeXHR[] = [];

  method = '';
  url = '';
  headers: Record<string, string> = {};
  body: unknown = null;
  status = 0;
  responseText = '';
  onload: (() => void) | null = null;
  onerror: (() => void) | null = null;
  onabort: (() => void) | null = null;
  upload: { onprogress: ((ev: { lengthComputable: boolean; loaded: number }) => void) | null } = { onprogress: null };

  open(method: string, url: string): void {
    this.method = method;
    this.url = url;
  }

  setRequestHeader(key: string, value: string): void {
    this.headers[key] = value;
  }

  send(body: unknown): void {
    this.body = body;
    FakeXHR.instances.push(this);
    const size = body instanceof Blob ? body.size : 0;
    const offset = Number(new URLSearchParams(this.url.split('?')[1] ?? '').get('offset') ?? 0);
    this.status = 200;
    this.responseText = JSON.stringify({ offset: offset + size });
    this.upload.onprogress?.({ lengthComputable: true, loaded: size });
    queueMicrotask(() => this.onload?.());
  }

  abort(): void {
    this.onabort?.();
  }
}

describe('uploadFile 分片直发 Blob 与缩略图上传', () => {
  const fetchCalls: FetchCall[] = [];

  beforeEach(() => {
    FakeXHR.instances = [];
    fetchCalls.length = 0;
    makeUploadThumbMock.mockClear();
    vi.stubGlobal('XMLHttpRequest', FakeXHR);
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        fetchCalls.push({ url, init });
        if (url.includes('/api/upload/init')) return new Response(JSON.stringify({ id: 'sess-1' }), { status: 200 });
        if (url.includes('/api/upload/commit')) return new Response(JSON.stringify({ path: 'v1/big.bin', job: 0 }), { status: 200 });
        return new Response(JSON.stringify({}), { status: 200 });
      })
    );
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('每片都以 Blob 发送而不是 ArrayBuffer 整块拷贝', async () => {
    const chunkSize = 4 << 20;
    const file = new File([new Uint8Array(chunkSize + 10)], 'big.bin', { type: 'application/octet-stream' });
    const onProgress = vi.fn();

    const result = await uploadFile('v1', '/', '', 'big.bin', file, onProgress);

    expect(result.path).toBe('v1/big.bin');
    expect(FakeXHR.instances).toHaveLength(2);
    for (const xhr of FakeXHR.instances) {
      expect(xhr.method).toBe('PUT');
      expect(xhr.body).toBeInstanceOf(Blob);
      expect(xhr.body instanceof ArrayBuffer).toBe(false);
    }
    expect((FakeXHR.instances[0]!.body as Blob).size).toBe(chunkSize);
    expect((FakeXHR.instances[1]!.body as Blob).size).toBe(10);
    expect(onProgress).toHaveBeenCalledWith(1);
  });

  it('视频上传调用 makeUploadThumb 并以 Blob 发送 PUT /api/upload/thumb', async () => {
    const file = new File(['abc'], 'clip.mp4', { type: 'video/mp4' });

    await uploadFile('v1', '/', '', 'clip.mp4', file);

    expect(makeUploadThumbMock).toHaveBeenCalledWith(file);
    const thumb = fetchCalls.find((c) => c.url.includes('/api/upload/thumb'));
    expect(thumb).toBeDefined();
    expect(thumb!.init?.method).toBe('PUT');
    expect(thumb!.init?.body).toBeInstanceOf(Blob);
    expect((thumb!.init!.body as Blob).size).toBe(5);
  });

  it('图片上传调用 makeUploadThumb 并触发 PUT /api/upload/thumb', async () => {
    const file = new File(['8k-image-bytes'], 'landscape-8k.jpg', { type: 'image/jpeg' });

    const res = await uploadFile('v1', '/', '', 'landscape-8k.jpg', file);

    expect(makeUploadThumbMock).toHaveBeenCalledWith(file);
    expect(res.thumb).toBeInstanceOf(Blob);
    const thumb = fetchCalls.find((c) => c.url.includes('/api/upload/thumb'));
    expect(thumb).toBeDefined();
    expect(thumb!.init?.method).toBe('PUT');
    expect(thumb!.init?.body).toBeInstanceOf(Blob);
  });

  it('putChunk 在分片完成与中止时对等清理 abort 监听', async () => {
    const chunkSize = 4 << 20;
    const file = new File([new Uint8Array(chunkSize + 10)], 'big.bin', { type: 'application/octet-stream' });
    const ctl = new AbortController();
    const addSpy = vi.spyOn(ctl.signal, 'addEventListener');
    const removeSpy = vi.spyOn(ctl.signal, 'removeEventListener');

    await uploadFile('v1', '/', '', 'big.bin', file, undefined, ctl.signal);

    expect(addSpy).toHaveBeenCalledTimes(2);
    expect(removeSpy).toHaveBeenCalledTimes(2);
    expect(removeSpy.mock.calls[0]?.[0]).toBe('abort');
    expect(removeSpy.mock.calls[0]?.[1]).toBe(addSpy.mock.calls[0]?.[1]);
    expect(removeSpy.mock.calls[1]?.[1]).toBe(addSpy.mock.calls[1]?.[1]);
  });

  it('缩略图上传遇网络错误或 5xx 时按短退避重试最多 2 次并最终成功', async () => {
    vi.useFakeTimers();
    let thumbAttempts = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        fetchCalls.push({ url, init });
        if (url.includes('/api/upload/init')) return new Response(JSON.stringify({ id: 'sess-retry' }), { status: 200 });
        if (url.includes('/api/upload/thumb')) {
          thumbAttempts += 1;
          if (thumbAttempts === 1) throw new TypeError('Failed to fetch');
          if (thumbAttempts === 2) return new Response(JSON.stringify({ error: 'temporary' }), { status: 503 });
          return new Response(JSON.stringify({ ok: true }), { status: 200 });
        }
        if (url.includes('/api/upload/commit')) return new Response(JSON.stringify({ path: 'v1/clip.mp4', job: 1 }), { status: 200 });
        return new Response(JSON.stringify({}), { status: 200 });
      })
    );

    const file = new File(['abc'], 'clip.mp4', { type: 'video/mp4' });
    const uploadPromise = uploadFile('v1', '/', '', 'clip.mp4', file);
    await vi.runAllTimersAsync();
    const res = await uploadPromise;

    expect(res.path).toBe('v1/clip.mp4');
    expect(thumbAttempts).toBe(3);
    expect(fetchCalls.some((c) => c.init?.method === 'DELETE' && c.url.includes('/api/upload'))).toBe(false);
  });

  it('缩略图上传返回 4xx 时不重试且不中止或丢弃主文件上传', async () => {
    let thumbAttempts = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        fetchCalls.push({ url, init });
        if (url.includes('/api/upload/init')) return new Response(JSON.stringify({ id: 'sess-4xx' }), { status: 200 });
        if (url.includes('/api/upload/thumb')) {
          thumbAttempts += 1;
          return new Response(JSON.stringify({ error: 'bad image' }), { status: 400 });
        }
        if (url.includes('/api/upload/commit')) return new Response(JSON.stringify({ path: 'v1/photo.jpg', job: 2 }), { status: 200 });
        return new Response(JSON.stringify({}), { status: 200 });
      })
    );

    const file = new File(['abc'], 'photo.jpg', { type: 'image/jpeg' });
    const res = await uploadFile('v1', '/', '', 'photo.jpg', file);

    expect(res.path).toBe('v1/photo.jpg');
    expect(thumbAttempts).toBe(1);
    expect(fetchCalls.some((c) => c.url.includes('/api/upload/commit'))).toBe(true);
    expect(fetchCalls.some((c) => c.init?.method === 'DELETE' && c.url.includes('/api/upload'))).toBe(false);
  });

  it('缩略图重试耗尽后仍失败时静默吞掉，主文件照常提交且不调用 discardUpload', async () => {
    vi.useFakeTimers();
    let thumbAttempts = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        fetchCalls.push({ url, init });
        if (url.includes('/api/upload/init')) return new Response(JSON.stringify({ id: 'sess-500' }), { status: 200 });
        if (url.includes('/api/upload/thumb')) {
          thumbAttempts += 1;
          return new Response(JSON.stringify({ error: 'server error' }), { status: 500 });
        }
        if (url.includes('/api/upload/commit')) return new Response(JSON.stringify({ path: 'v1/movie.mp4', job: 3 }), { status: 200 });
        return new Response(JSON.stringify({}), { status: 200 });
      })
    );

    const file = new File(['abc'], 'movie.mp4', { type: 'video/mp4' });
    const uploadPromise = uploadFile('v1', '/', '', 'movie.mp4', file);
    await vi.runAllTimersAsync();
    const res = await uploadPromise;

    expect(res.path).toBe('v1/movie.mp4');
    expect(thumbAttempts).toBe(3);
    expect(fetchCalls.some((c) => c.url.includes('/api/upload/commit'))).toBe(true);
    expect(fetchCalls.some((c) => c.init?.method === 'DELETE' && c.url.includes('/api/upload'))).toBe(false);
  });
});
