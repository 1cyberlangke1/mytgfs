// Shared JSON payload types matching the Go backend API schema.

export interface ApiFile {
  id: string;
  volumeId: string;
  parentId: string | null;
  name: string;
  isDir: boolean;
  size: number;
  updatedAt: string;
  category: string;
  path: string;
  thumbnailUrl?: string;
  previewUrl?: string;
}

interface ApiVolume {
  id: string;
  name: string;
  title?: string;
  entries: number;
  used: number;
  cover?: string;
}

export interface ApiTransfer {
  path: string;
  done: number;
  total: number;
  kind?: string;
}

export interface ApiQueueItem {
  id: number;
  volume: string;
  kind: string;
  name: string;
  state: string;
  attempt: number;
  error?: string;
  done?: number;
  size?: number;
}

export interface ApiState {
  volumes: ApiVolume[];
  login_ready?: boolean;
  caps?: {
    createVolume?: boolean;
    deleteVolume?: boolean;
    attachVolume?: boolean;
    listChannels?: boolean;
    login?: boolean;
    autostart?: boolean;
    cover?: boolean;
    rebuild?: boolean;
  };
  status?: { state?: string; state_code?: string; transfers?: ApiTransfer[]; queue?: ApiQueueItem[] };
}

interface ApiSettingDef {
  key: string;
  kind: 'string' | 'int' | 'bool';
  min?: number;
  max?: number;
  options?: string[];
}

export interface ApiProgress {
  state_code?: string;
  transfers?: ApiTransfer[];
  queue?: ApiQueueItem[];
  downloadTasks?: ApiDownloadTask[];
}

export interface ApiSettings {
  schema: ApiSettingDef[];
  values: Record<string, string>;
  rawConfigText: string;
  notify_transfer_complete?: boolean;
  notify_android_progress?: boolean;
  backfill_thumb_on_download?: boolean;
  lightweight_mode?: boolean;
}

export interface ApiAutostart {
  enabled: boolean;
}

interface ApiDownload {
  name: string;
  size: number;
  mod: string;
  path: string;
}

export interface ApiDownloadTask {
  id: string;
  name: string;
  vol: string;
  path: string;
  size: number;
  done: number;
  state: 'running' | 'paused' | 'failed';
  error?: string;
}

export interface ApiDownloads {
  dir: string;
  files: ApiDownload[];
  tasks?: ApiDownloadTask[];
}

export interface ApiCredentials {
  api_id: number;
  api_hash_set: boolean;
  bot_token_set: boolean;
  bot_session: boolean;
  user_session: boolean;
}

export interface ApiIdentity {
  id: number;
  username: string;
  name: string;
  bot: boolean;
}
