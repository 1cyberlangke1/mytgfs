import { json, request } from './client';
import type { ApiAutostart, ApiCredentials, ApiIdentity, ApiSettings } from './types';

// Settings and autostart
export const getSettings = (signal?: AbortSignal) =>
  request<ApiSettings>('/api/settings', signal ? { signal } : undefined);

export const saveSettings = (values: Record<string, string | boolean>) =>
  request<{ saved: boolean }>('/api/settings', json('PUT', { values }));

export const getAutostart = () => request<ApiAutostart>('/api/autostart');

export const setAutostart = (enabled: boolean) => request<ApiAutostart>('/api/autostart', json('POST', { enabled }));

// Credentials and login
export const getCredentials = () => request<ApiCredentials>('/api/credentials');

export const saveCredentials = (body: { api_id?: number; api_hash?: string; bot_token?: string }) =>
  request<{ status: ApiCredentials; restart_required: boolean }>('/api/credentials', json('PUT', body));

export const loginBot = (token: string) =>
  request<{ user: ApiIdentity; restart_required: boolean }>('/api/login/bot', json('POST', { token }));

export const startUserLogin = (phone: string) =>
  request<{ phone_code_hash: string; timeout: number }>('/api/login/user/start', json('POST', { phone }));

export const finishUserLogin = (body: { phone: string; code: string; phone_code_hash: string; password?: string }) =>
  request<{ need_password: boolean; user: ApiIdentity }>('/api/login/user/code', json('POST', body));

export const getIdentity = (kind: 'bot' | 'user') =>
  request<{ user: ApiIdentity }>(`/api/identity?kind=${kind}`);
