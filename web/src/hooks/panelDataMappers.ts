import type { AppSettings, ConnectionStatus, FileCategory, FileItem, TransferTask, VolumeInfo } from '../types';
import type { ApiFile, ApiQueueItem, ApiSettings, ApiState, ApiTransfer } from '../api';
import { inferFileCategory } from '../utils/fsLogic';

interface PanelCaps {
  createVolume: boolean;
  deleteVolume: boolean;
  attachVolume: boolean;
  listChannels: boolean;
  login: boolean;
  autostart: boolean;
  cover: boolean;
  rebuild: boolean;
}

export const EMPTY_SETTINGS: AppSettings = {
  schema: [],
  values: {},
  notify_transfer_complete: false,
  notify_android_progress: false,
  backfill_thumb_on_download: true,
  lightweight_mode: false,
};

export const EMPTY_CAPS: PanelCaps = {
  createVolume: false,
  deleteVolume: false,
  attachVolume: false,
  listChannels: false,
  login: false,
  autostart: false,
  cover: false,
  rebuild: false,
};

const parseBool = (value: unknown): boolean => value === true || value === 'true';
const parseBoolDefaultTrue = (value: unknown): boolean =>
  value === undefined || value === null || value === '' ? true : value === true || value === 'true';

export const toFileItem = (f: ApiFile): FileItem => ({
  id: f.id,
  volumeId: f.volumeId,
  parentId: f.parentId,
  name: f.name,
  isDir: f.isDir,
  size: f.size,
  updatedAt: f.updatedAt,
  category: f.category as FileCategory,
  thumbnailUrl: f.thumbnailUrl,
  previewUrl: f.previewUrl,
});

function transferFromServer(t: ApiTransfer, index: number): TransferTask {
  const at = t.path.indexOf(':');
  const volumeId = at > 0 ? t.path.slice(0, at) : '';
  const name = at > 0 ? t.path.slice(at + 1) : t.path;
  return {
    id: `dl-${index}-${t.path}`,
    fileName: name.split('/').pop() || name,
    volumeId,
    targetParentId: null,
    direction: 'download',
    size: t.total,
    transferredBytes: t.done,
    state: 'transferring',
    speedBps: 0,
    isChunkedResume: false,
    chunkSize: 0,
    currentChunk: 0,
    totalChunks: 0,
    createdAt: new Date().toISOString(),
    category: inferFileCategory(name, false),
    opKind: 'download',
  };
}

export function sampleServerDownloads(
  items: ApiTransfer[],
  speedSamples: Map<string, { bytes: number; at: number }>,
  now = performance.now()
): TransferTask[] {
  const seen = new Set<string>();
  const out = items
    .filter((t) => t.kind !== 'stream')
    .map((t, i) => {
      const task = transferFromServer(t, i);
      seen.add(task.id);
      const prev = speedSamples.get(task.id);
      if (prev && now > prev.at && task.transferredBytes >= prev.bytes) {
        task.speedBps = ((task.transferredBytes - prev.bytes) * 1000) / (now - prev.at);
      }
      speedSamples.set(task.id, { bytes: task.transferredBytes, at: now });
      return task;
    });
  for (const id of speedSamples.keys()) if (!seen.has(id)) speedSamples.delete(id);
  return out;
}

export function createTrailingThrottle(ms: number, run: () => void): { fire: () => void; stop: () => void } {
  let timer = 0;
  let trailing = false;
  const fire = () => {
    if (timer !== 0) {
      trailing = true;
      return;
    }
    run();
    timer = window.setTimeout(() => {
      timer = 0;
      if (trailing) {
        trailing = false;
        fire();
      }
    }, ms);
  };
  return { fire, stop: () => window.clearTimeout(timer) };
}

export function queueFromServer(q: ApiQueueItem, index: number): TransferTask {
  const raw = q.kind || 'upload';
  const opKind: TransferTask['opKind'] =
    raw === 'upload' || raw === 'copy' || raw === 'download'
      ? raw
      : raw === 'mkdir'
        ? 'mkdir'
        : raw === 'rename'
          ? 'rename'
          : raw === 'remove'
            ? 'remove'
            : 'other';
  const state: TransferTask['state'] =
    q.state === 'done'
      ? 'completed'
      : q.state === 'failed'
        ? 'failed'
        : q.state === 'cancelled'
          ? 'cancelled'
          : q.state === 'running'
            ? 'transferring'
            : 'queued';
  return {
    id: `q-${index}-${q.id}`,
    fileName: q.name.split('/').pop() || q.name,
    volumeId: q.volume || '',
    targetParentId: null,
    direction: opKind === 'download' ? 'download' : 'upload',
    size: q.size ?? 0,
    transferredBytes: q.done ?? 0,
    state,
    speedBps: 0,
    phase: 'remote',
    isChunkedResume: false,
    chunkSize: 0,
    currentChunk: 0,
    totalChunks: 0,
    createdAt: new Date().toISOString(),
    category: inferFileCategory(q.name, false),
    errorMessage: q.error,
    opKind,
    queueVolume: q.volume,
    queueJobId: q.id,
  };
}

export const connOf = (st?: ApiState['status']): ConnectionStatus => {
  switch (st?.state_code) {
    case 'reconnecting':
      return 'reconnecting';
    case 'auth_lost':
      return 'invalid_credentials';
    case 'connecting':
    case 'starting':
      return 'connecting';
    default:
      return 'connected';
  }
};

export function mapCaps(caps?: ApiState['caps']): PanelCaps {
  return {
    createVolume: Boolean(caps?.createVolume),
    deleteVolume: Boolean(caps?.deleteVolume),
    attachVolume: Boolean(caps?.attachVolume),
    listChannels: Boolean(caps?.listChannels),
    login: Boolean(caps?.login),
    autostart: Boolean(caps?.autostart),
    cover: Boolean(caps?.cover),
    rebuild: Boolean(caps?.rebuild),
  };
}

export function mergeSettings(prev: AppSettings, s: ApiSettings): AppSettings {
  const values = s.values ?? {};
  return {
    ...prev,
    schema: s.schema ?? [],
    values,
    notify_transfer_complete:
      typeof s.notify_transfer_complete === 'boolean'
        ? s.notify_transfer_complete
        : parseBool(values.notify_transfer_complete ?? values['notify.notify_transfer_complete']),
    notify_android_progress:
      typeof s.notify_android_progress === 'boolean'
        ? s.notify_android_progress
        : parseBool(values.notify_android_progress ?? values['notify.notify_android_progress']),
    backfill_thumb_on_download:
      typeof s.backfill_thumb_on_download === 'boolean'
        ? s.backfill_thumb_on_download
        : parseBoolDefaultTrue(
            values.backfill_thumb_on_download ??
              values['downloads.backfill_thumb_on_download'] ??
              values['thumb.backfill_thumb_on_download']
          ),
    lightweight_mode:
      typeof s.lightweight_mode === 'boolean'
        ? s.lightweight_mode
        : parseBool(values.lightweight_mode ?? values['tray.lightweight_mode']),
  };
}

export function volumesEqual(a: VolumeInfo[], b: VolumeInfo[]): boolean {
  if (a.length !== b.length) return false;
  return a.every((v, i) => {
    const n = b[i];
    return (
      !!n &&
      v.id === n.id &&
      v.name === n.name &&
      (v.title ?? '') === (n.title ?? '') &&
      (v.cover ?? '') === (n.cover ?? '')
    );
  });
}

export function capsEqual(a: PanelCaps, b: PanelCaps): boolean {
  return (
    a.createVolume === b.createVolume &&
    a.deleteVolume === b.deleteVolume &&
    a.attachVolume === b.attachVolume &&
    a.listChannels === b.listChannels &&
    a.login === b.login &&
    a.autostart === b.autostart &&
    a.cover === b.cover &&
    a.rebuild === b.rebuild
  );
}

export function tasksEqual(a: TransferTask[], b: TransferTask[]): boolean {
  if (a.length !== b.length) return false;
  return a.every((t, i) => {
    const n = b[i];
    return (
      !!n &&
      t.id === n.id &&
      t.fileName === n.fileName &&
      t.volumeId === n.volumeId &&
      t.direction === n.direction &&
      t.size === n.size &&
      t.transferredBytes === n.transferredBytes &&
      t.state === n.state &&
      t.speedBps === n.speedBps &&
      t.errorMessage === n.errorMessage &&
      t.category === n.category &&
      t.opKind === n.opKind &&
      t.queueVolume === n.queueVolume &&
      t.queueJobId === n.queueJobId &&
      t.phase === n.phase
    );
  });
}
