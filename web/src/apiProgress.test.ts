// @vitest-environment jsdom
//
// 轻量进度接口、404 兼容回落、通知设置提交与文件列表缓存友好路径的单测。
import { afterEach, describe, expect, it, vi } from 'vitest';
import { fetchProgress, listFiles, saveSettings } from './api';

const jsonResponse = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });

afterEach(() => {
  vi.restoreAllMocks();
});

describe('api progress & settings', () => {
  it('fetchProgress 请求 GET /api/progress 并解析 transfers / queue / downloadTasks', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      jsonResponse({
        state_code: 'connected',
        transfers: [{ path: 'v1:/a.bin', done: 10, total: 100 }],
        queue: [{ id: 1, volume: 'v1', kind: 'upload', name: 'u.bin', state: 'running', attempt: 1, done: 50, size: 100 }],
        downloadTasks: [{ id: 'dl1', name: 'a.bin', vol: 'v1', path: '/a.bin', size: 100, done: 10, state: 'running' }],
      })
    );

    const res = await fetchProgress();

    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock).toHaveBeenCalledWith('/api/progress', undefined);
    expect(res.state_code).toBe('connected');
    expect(res.transfers).toHaveLength(1);
    expect(res.queue).toHaveLength(1);
    expect(res.downloadTasks).toHaveLength(1);
  });

  it('fetchProgress 在 /api/progress 返回 404 时平滑回落 /api/state', async () => {
    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(jsonResponse({ error: 'not found' }, 404))
      .mockResolvedValueOnce(
        jsonResponse({
          volumes: [],
          status: {
            state_code: 'connected',
            transfers: [{ path: 'v1:/legacy.bin', done: 20, total: 80 }],
            queue: [{ id: 2, volume: 'v1', kind: 'upload', name: 'old.bin', state: 'running', attempt: 1 }],
          },
        })
      );

    const res = await fetchProgress();

    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(fetchMock).toHaveBeenNthCalledWith(1, '/api/progress', undefined);
    expect(fetchMock).toHaveBeenNthCalledWith(2, '/api/state', undefined);
    expect(res.state_code).toBe('connected');
    expect(res.transfers?.[0]?.path).toBe('v1:/legacy.bin');
    expect(res.queue?.[0]?.name).toBe('old.bin');
    expect(res.downloadTasks).toBeUndefined();
  });

  it('saveSettings 支持提交布尔型通知开关到 PUT /api/settings', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(jsonResponse({ saved: true }));

    const res = await saveSettings({
      notify_transfer_complete: true,
      notify_android_progress: false,
    });

    expect(res).toEqual({ saved: true });
    expect(fetchMock).toHaveBeenCalledTimes(1);
    const [url, init] = fetchMock.mock.calls[0]!;
    expect(url).toBe('/api/settings');
    expect(init?.method).toBe('PUT');
    expect(JSON.parse(String(init?.body))).toEqual({
      values: {
        notify_transfer_complete: true,
        notify_android_progress: false,
      },
    });
  });

  it('listFiles(all=1) 请求干净路径不附带破坏 ETag/304 缓存的查询参数', async () => {
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(jsonResponse({ files: [] }));

    await listFiles('v1', true);

    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(fetchMock).toHaveBeenCalledWith('/api/files?vol=v1&all=1', undefined);
  });
});
