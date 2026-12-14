// @vitest-environment jsdom
//
// 批量移动/删除在 502 全失败与 200 部分失败下保留 failed 明细的回归测试。
import { afterEach, describe, expect, it, vi } from 'vitest';
import { moveItems, removeItems } from './api';

describe('批量移动与删除错误明细透传', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it('removeItems 遇 502 全失败时在错误消息中保留 failed 路径与原因', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(
            JSON.stringify({
              removed: 0,
              failed: [{ path: '/locked.txt', error: 'locked' }],
            }),
            { status: 502, statusText: 'Bad Gateway' }
          )
      )
    );

    await expect(removeItems('demo', ['/locked.txt'])).rejects.toThrow('/locked.txt: locked');
  });

  it('moveItems 遇 502 全失败时在错误消息中保留 failed 路径与原因', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(
            JSON.stringify({
              moved: 0,
              failed: [{ path: '/a.txt', error: 'target exists' }],
            }),
            { status: 502, statusText: 'Bad Gateway' }
          )
      )
    );

    await expect(moveItems('demo', ['/a.txt'], '/dest')).rejects.toThrow('/a.txt: target exists');
  });

  it('removeItems 遇 200 部分失败时原样返回 failed 明细', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(
            JSON.stringify({
              removed: 1,
              failed: [{ path: '/locked.txt', error: 'locked' }],
            }),
            { status: 200 }
          )
      )
    );

    await expect(removeItems('demo', ['/ok.txt', '/locked.txt'])).resolves.toEqual({
      removed: 1,
      failed: [{ path: '/locked.txt', error: 'locked' }],
    });
  });
});
