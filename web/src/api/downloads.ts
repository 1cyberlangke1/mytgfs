import { isAndroid, openNativeFile } from '../platform';
import { json, request } from './client';
import type { ApiDownloads, ApiDownloadTask } from './types';

export const localFileURL = (name: string) => `/api/downloads/file?name=${encodeURIComponent(name)}`;

export async function openDownloadedFile(name: string): Promise<{ opened: boolean }> {
  const res = await request<{ opened: boolean; path?: string }>(`/api/downloads/open-file?name=${encodeURIComponent(name)}`, {
    method: 'POST',
  });
  if (!res.opened && isAndroid && res.path) {
    openNativeFile(res.path);
    return { opened: true };
  }
  return { opened: res.opened };
}

export const getDownloads = () => request<ApiDownloads>('/api/downloads');

export const startDownload = (volume: string, path: string) =>
  request<{ task: ApiDownloadTask }>('/api/downloads', json('POST', { vol: volume, path }));

export const pauseDownload = (id: string) =>
  request<{ ok: boolean }>('/api/downloads/task', json('POST', { id, action: 'pause' }));

export const resumeDownload = (id: string) =>
  request<{ ok: boolean }>('/api/downloads/task', json('POST', { id, action: 'resume' }));

export const cancelDownload = (id: string) =>
  request<{ removed: boolean }>(`/api/downloads?id=${encodeURIComponent(id)}`, { method: 'DELETE' });

export const removeDownload = (name: string) =>
  request<{ removed: boolean }>(`/api/downloads?name=${encodeURIComponent(name)}`, { method: 'DELETE' });

export const openDownloads = () => request<{ opened: boolean }>('/api/downloads/open', { method: 'POST' });
