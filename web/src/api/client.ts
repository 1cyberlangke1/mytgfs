// Transport layer for JSON API requests between the web UI and the local Go service.
// All requests are same-origin; on Android, /api/* requests are forwarded through
// Wails service method mytgfs/internal/web.Bridge.Do.
import { isAndroid } from '../platform';
import { wailsRuntime } from '../runtime';

/** ApiError carries a human-readable backend error message and HTTP status code. */
export class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number
  ) {
    super(message);
    this.name = 'ApiError';
  }
}

export function isAbortError(err: unknown): boolean {
  if (err instanceof DOMException && err.name === 'AbortError') return true;
  if (err instanceof ApiError && err.status === 0 && err.message === 'aborted') return true;
  return err instanceof Error && err.name === 'AbortError';
}

export interface ApiPathFailure {
  path: string;
  error: string;
}

function formatFailedList(failed: unknown): string {
  if (!Array.isArray(failed) || failed.length === 0) return '';
  const parts: string[] = [];
  for (const item of failed) {
    if (!item || typeof item !== 'object') continue;
    const path = 'path' in item && typeof item.path === 'string' ? item.path : '';
    const err = 'error' in item && typeof item.error === 'string' ? item.error : '';
    if (path && err) parts.push(`${path}: ${err}`);
    else if (err) parts.push(err);
    else if (path) parts.push(path);
  }
  return parts.join('; ');
}

/** Extracts an error message from {error:{message}}, {error:"..."}, or batch {failed:[{path,error}]}. */
export function asMessage(payload: unknown): string {
  if (!payload || typeof payload !== 'object') return '';
  const obj = payload as { error?: unknown; failed?: unknown };
  const err = obj.error;
  if (err) {
    if (typeof err === 'string') return err;
    if (typeof err === 'object' && 'message' in err) return String((err as { message: unknown }).message);
  }
  return formatFailedList(obj.failed);
}

interface BridgeReply {
  status?: number;
  type?: string;
  body?: string;
}

async function bridgeFetch(path: string, init?: RequestInit): Promise<Response> {
  const call = wailsRuntime()?.Call?.ByName;
  if (!call) throw new ApiError('desktop runtime unavailable', 0);
  const method = (init?.method ?? 'GET').toUpperCase();
  const raw = init?.body ?? null;
  if (raw !== null && typeof raw !== 'string') throw new ApiError('binary body must not use the text bridge', 0);
  const pending = call('mytgfs/internal/web.Bridge.Do', { method, path, body: raw ?? '' }) as Promise<unknown> & {
    cancel?: () => void;
  };
  const signal = init?.signal;
  const onAbort = () => pending.cancel?.();
  if (signal) {
    if (signal.aborted) {
      pending.cancel?.();
      throw new ApiError('aborted', 0);
    }
    signal.addEventListener('abort', onAbort, { once: true });
  }
  try {
    const reply = (await pending) as BridgeReply;
    const status = reply.status ?? 200;
    const headers = new Headers();
    if (reply.type) headers.set('Content-Type', reply.type);
    const text = reply.body ?? '';
    const noBody = status === 204 || status === 205 || status === 304 || text === '';
    return new Response(noBody ? null : text, { status, headers });
  } catch (err) {
    if (signal?.aborted) throw new ApiError('aborted', 0);
    throw err;
  } finally {
    signal?.removeEventListener('abort', onAbort);
  }
}

/** Platform-dispatched fetch: Android uses the text bridge, other platforms use standard fetch. */
export function rawFetch(path: string, init?: RequestInit): Promise<Response> {
  return isAndroid ? bridgeFetch(path, init) : fetch(path, init);
}

/** Executes a JSON request and parses the response; throws ApiError on non-2xx status. */
export async function request<T>(path: string, init?: RequestInit): Promise<T> {
  const res = await rawFetch(path, init);
  const text = await res.text();
  let payload: unknown = null;
  if (text) {
    try {
      payload = JSON.parse(text);
    } catch {
      payload = null;
    }
  }
  if (!res.ok) throw new ApiError(asMessage(payload) || `${res.status} ${res.statusText}`, res.status);
  return payload as T;
}

export const json = (method: string, body: unknown, signal?: AbortSignal): RequestInit => ({
  method,
  headers: { 'Content-Type': 'application/json' },
  body: JSON.stringify(body),
  signal,
});
