import { ApiError, json, rawFetch, request } from './client';
import type { ApiDownloadTask, ApiProgress, ApiState } from './types';

// State and synchronization
export const getState = (signal?: AbortSignal) => request<ApiState>('/api/state', signal ? { signal } : undefined);

// Lightweight progress endpoint with 404 fallback to getState() for older backends.
export async function fetchProgress(signal?: AbortSignal): Promise<ApiProgress> {
  try {
    const res = await request<ApiProgress & { status?: ApiState['status']; tasks?: ApiDownloadTask[] }>(
      '/api/progress',
      signal ? { signal } : undefined
    );
    return {
      state_code: res.state_code ?? res.status?.state_code,
      transfers: res.transfers ?? res.status?.transfers ?? [],
      queue: res.queue ?? res.status?.queue ?? [],
      downloadTasks: res.downloadTasks ?? res.tasks,
    };
  } catch (err) {
    if (err instanceof ApiError && err.status === 404) {
      const st = await getState(signal);
      return {
        state_code: st.status?.state_code,
        transfers: st.status?.transfers ?? [],
        queue: st.status?.queue ?? [],
      };
    }
    throw err;
  }
}

export const rebuildVolume = (volume: string, signal?: AbortSignal) =>
  request<{ files: number }>(`/api/rebuild?vol=${encodeURIComponent(volume)}`, { method: 'POST', signal });

// Volume management
export const createVolume = (name: string, title: string, signal?: AbortSignal) =>
  request<{ name: string; channel_id: number; chat_id: number }>('/api/volumes', json('POST', { name, title }, signal));

export const listChannels = () =>
  request<{ channels: { id: number; chat_id: number; title: string; username: string; creator: boolean; admin: boolean }[] }>(
    '/api/channels'
  );

export const attachVolume = (name: string, chatId: number) =>
  request<{ name: string; channel_id: number; chat_id: number; title: string }>(
    '/api/volumes/attach',
    json('POST', { name, chat_id: chatId })
  );

export const deleteVolume = (name: string) =>
  request<{ removed: boolean }>(`/api/volumes?name=${encodeURIComponent(name)}`, { method: 'DELETE' });

export const coverURL = (volume: string, version?: string) => {
  const q = new URLSearchParams({ vol: volume });
  if (version) q.set('v', version);
  return `/api/cover?${q.toString()}`;
};

export async function setCover(volume: string, file: File): Promise<void> {
  const res = await rawFetch(`/api/cover?${new URLSearchParams({ vol: volume }).toString()}`, {
    method: 'POST',
    headers: { 'Content-Type': file.type || 'application/octet-stream' },
    body: file,
  });
  if (!res.ok) throw new ApiError((await res.text()).trim() || res.statusText, res.status);
}

export async function setVolumeTitle(volume: string, title: string): Promise<void> {
  const res = await rawFetch(`/api/cover?${new URLSearchParams({ vol: volume }).toString()}`, json('PUT', { title }));
  if (!res.ok) throw new ApiError((await res.text()).trim() || res.statusText, res.status);
}

// Server queue
export const clearQueue = () => request<{ removed: number }>('/api/queue', { method: 'DELETE' });

export const cancelQueueJob = (volume: string, id: number) =>
  request<{ cancelled: boolean }>(`/api/queue/${encodeURIComponent(volume)}/${id}`, { method: 'DELETE' });
