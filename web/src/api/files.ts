import { isAndroid } from '../platform';
import { makeUploadThumb } from '../utils/videoThumb';
import { ApiError, asMessage, json, rawFetch, request, type ApiPathFailure } from './client';
import type { ApiFile } from './types';

export async function listFiles(volume: string, all = false, dir = '/', signal?: AbortSignal): Promise<ApiFile[]> {
  const q = new URLSearchParams({ vol: volume });
  if (all) q.set('all', '1');
  else q.set('dir', dir);
  const res = await request<{ files: ApiFile[] }>(`/api/files?${q.toString()}`, signal ? { signal } : undefined);
  return res.files ?? [];
}

export const mkdir = (volume: string, dir: string, name: string) =>
  request<{ path: string }>('/api/files/mkdir', json('POST', { vol: volume, dir, name }));

export const moveItems = (volume: string, paths: string[], to: string, dest?: string) =>
  request<{ moved: number; failed?: ApiPathFailure[] }>('/api/files/move', json('POST', { vol: volume, paths, to, dest }));

export const removeItems = (volume: string, paths: string[]) =>
  request<{ removed: number; failed?: ApiPathFailure[] }>('/api/files/remove', json('POST', { vol: volume, paths }));

export const fileURL = (volume: string, path: string, inline = false) => {
  const q = new URLSearchParams({ vol: volume, path });
  if (inline) q.set('inline', '1');
  return `/api/file?${q.toString()}`;
};

export const thumbURL = (volume: string, path: string) =>
  `/api/thumb?${new URLSearchParams({ vol: volume, path }).toString()}`;

export async function uploadPoster(volume: string, path: string, poster: Blob): Promise<void> {
  if (isAndroid) return;
  const q = new URLSearchParams({ vol: volume, path });
  const res = await rawFetch(`/api/poster?${q.toString()}`, {
    method: 'POST',
    headers: { 'Content-Type': 'image/jpeg' },
    body: poster,
  });
  if (!res.ok) throw new ApiError((await res.text()).trim() || res.statusText, res.status);
}

// Raw-byte chunked upload (desktop webview cannot receive multipart bodies reliably).
const UPLOAD_CHUNK = 4 << 20;

/** Indicates an upload was paused by the user while the server session remains alive. */
export class UploadPaused extends Error {
  constructor(
    readonly id: string,
    readonly offset: number
  ) {
    super('paused');
    this.name = 'UploadPaused';
  }
}

export interface UploadResume {
  id: string;
  offset: number;
}

// Sends a single binary chunk via XHR directly as a Blob to avoid ArrayBuffer copies in WebView2.
function putChunk(
  id: string,
  offset: number,
  body: Blob,
  total: number,
  onProgress?: (ratio: number) => void,
  signal?: AbortSignal
): Promise<number> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new ApiError('aborted', 0));
      return;
    }
    const xhr = new XMLHttpRequest();
    const onAbort = () => xhr.abort();
    const cleanup = () => {
      signal?.removeEventListener('abort', onAbort);
      xhr.onload = null;
      xhr.onerror = null;
      xhr.onabort = null;
      xhr.upload.onprogress = null;
    };
    xhr.open('PUT', `/api/upload/chunk?${new URLSearchParams({ id, offset: String(offset) }).toString()}`);
    xhr.setRequestHeader('Content-Type', 'application/octet-stream');
    xhr.responseType = 'text';
    xhr.upload.onprogress = (ev) => {
      if (ev.lengthComputable && onProgress) onProgress(Math.min(1, (offset + ev.loaded) / Math.max(1, total)));
    };
    xhr.onerror = () => {
      cleanup();
      reject(new ApiError('network error', 0));
    };
    xhr.onabort = () => {
      cleanup();
      reject(new ApiError('aborted', 0));
    };
    xhr.onload = () => {
      const status = xhr.status;
      const responseText = xhr.responseText;
      cleanup();
      let payload: unknown = null;
      try {
        payload = JSON.parse(responseText);
      } catch {
        payload = null;
      }
      if (status >= 200 && status < 300) {
        const next = (payload as { offset?: number } | null)?.offset;
        resolve(typeof next === 'number' ? next : offset + body.size);
        return;
      }
      reject(new ApiError(asMessage(payload) || `upload failed (${status})`, status));
    };
    if (signal) {
      signal.addEventListener('abort', onAbort, { once: true });
    }
    xhr.send(body);
  });
}

export const discardUpload = (id: string): Promise<void> =>
  request(`/api/upload?id=${encodeURIComponent(id)}`, { method: 'DELETE' })
    .then(() => undefined)
    .catch(() => undefined);

const THUMB_RETRY_BACKOFF_MS = [150, 300];

function isTransientThumbError(err: unknown): boolean {
  if (err instanceof ApiError) {
    return err.status === 0 || err.status >= 500;
  }
  return true;
}

async function putUploadThumb(id: string, blob: Blob): Promise<void> {
  for (let attempt = 0; attempt <= THUMB_RETRY_BACKOFF_MS.length; attempt += 1) {
    try {
      await request(`/api/upload/thumb?id=${encodeURIComponent(id)}`, {
        method: 'PUT',
        headers: { 'Content-Type': 'image/jpeg' },
        body: blob,
      });
      return;
    } catch (err) {
      const delay = THUMB_RETRY_BACKOFF_MS[attempt];
      if (delay === undefined || !isTransientThumbError(err)) {
        throw err;
      }
      await new Promise((resolve) => setTimeout(resolve, delay));
    }
  }
}

export async function uploadFile(
  volume: string,
  dir: string,
  rel: string,
  name: string,
  file: File,
  onProgress?: (ratio: number) => void,
  signal?: AbortSignal,
  resume?: UploadResume,
  onSession?: (id: string) => void
): Promise<{ path: string; job: number; thumb?: Blob | null }> {
  const session = resume?.id
    ? { id: resume.id }
    : await request<{ id: string }>('/api/upload/init', json('POST', { vol: volume, dir, rel, name, size: file.size }));
  onSession?.(session.id);
  let extractedThumb: Blob | null = null;
  // Extract thumbnail in parallel with chunk upload; swallow optional thumbnail failures.
  const thumbTask = resume?.id
    ? Promise.resolve()
    : makeUploadThumb(file)
        .then((blob) => {
          extractedThumb = blob;
          return blob ? putUploadThumb(session.id, blob) : undefined;
        })
        .catch(() => undefined);
  let offset = resume?.offset ?? 0;
  try {
    while (offset < file.size) {
      const end = Math.min(offset + UPLOAD_CHUNK, file.size);
      const chunk = file.slice(offset, end);
      offset = await putChunk(session.id, offset, chunk, file.size, onProgress, signal);
    }
    await thumbTask;
    const done = await request<{ path: string; job?: number }>(
      `/api/upload/commit?id=${encodeURIComponent(session.id)}`,
      { method: 'POST' }
    );
    onProgress?.(1);
    return { path: done?.path ?? '', job: done?.job ?? 0, thumb: extractedThumb };
  } catch (err) {
    void thumbTask.catch(() => undefined);
    if (err instanceof ApiError && err.status === 0 && err.message === 'aborted') throw new UploadPaused(session.id, offset);
    // Reopen session once if expired on server (404).
    if (err instanceof ApiError && err.status === 404 && (resume || offset > 0)) {
      return uploadFile(volume, dir, rel, name, file, onProgress, signal);
    }
    void discardUpload(session.id);
    throw err;
  }
}
