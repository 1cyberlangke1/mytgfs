import type { FileCategory, FileItem, TransferTask, VolumeInfo } from '../types';

/**
 * Splits 100 integer percent points across parts so the visible total is exactly 100
 * using the largest remainder method.
 */
export function apportionPercents(parts: number[]): number[] {
  const total = parts.reduce((acc, p) => acc + Math.max(0, p), 0);
  if (total <= 0) return parts.map(() => 0);
  const exact = parts.map((p) => (Math.max(0, p) / total) * 100);
  const base = exact.map((v) => Math.floor(v));
  let left = 100 - base.reduce((acc, v) => acc + v, 0);
  const order = exact
    .map((v, i) => ({ i, frac: v - Math.floor(v) }))
    .sort((a, b) => b.frac - a.frac || a.i - b.i);
  const out = base.slice();
  for (let k = 0; k < order.length && left > 0; k += 1) {
    const item = order[k];
    if (!item) break;
    out[item.i] = (out[item.i] ?? 0) + 1;
    left -= 1;
  }
  return out;
}

/**
 * Builds the label shown for a volume: "title (name)" when the Telegram channel
 * has a title, otherwise just the volume name.
 */
export function volumeDisplayName(name: string, title?: string): string {
  const t = (title ?? '').trim();
  if (!t || t === name) {
    return name;
  }
  return `${t} (${name})`;
}

/**
 * Picks which volume the panel should show after a state refresh.
 * Prefers the explicitly selected volume over the current state volume, then falls back to the first volume.
 */
export function pickActiveVolume(preferred: string, current: string, names: string[]): string {
  if (preferred && names.includes(preferred)) return preferred;
  if (current && names.includes(current)) return current;
  return names[0] ?? '';
}

/**
 * Aggregates per-volume totals for the overview cards.
 */
type VolumeCategoryBytes = Record<Exclude<FileCategory, 'folder'>, number>;

const emptyCategoryBytes = (): VolumeCategoryBytes => ({
  archive: 0,
  video: 0,
  audio: 0,
  image: 0,
  pdf: 0,
  document: 0,
});

export function computeOverviewSummary(volumes: VolumeInfo[], files: FileItem[]) {
  const byVol = new Map<
    string,
    { fileCount: number; folderCount: number; totalBytes: number; categoryBytes: VolumeCategoryBytes }
  >();
  for (const vol of volumes) {
    byVol.set(vol.id, { fileCount: 0, folderCount: 0, totalBytes: 0, categoryBytes: emptyCategoryBytes() });
  }

  for (const item of files) {
    const bucket = byVol.get(item.volumeId);
    if (!bucket) continue;
    if (item.isDir) {
      bucket.folderCount += 1;
    } else {
      bucket.fileCount += 1;
      bucket.totalBytes += item.size;
      if (item.category !== 'folder') {
        bucket.categoryBytes[item.category] = (bucket.categoryBytes[item.category] ?? 0) + item.size;
      }
    }
  }

  const perVolume = volumes.map((vol) => {
    const bucket = byVol.get(vol.id)!;
    return {
      volume: vol,
      fileCount: bucket.fileCount,
      folderCount: bucket.folderCount,
      totalBytes: bucket.totalBytes,
      categoryBytes: bucket.categoryBytes,
    };
  });

  const totalVolumes = volumes.length;
  const totalFiles = perVolume.reduce((acc, v) => acc + v.fileCount, 0);
  const totalBytes = perVolume.reduce((acc, v) => acc + v.totalBytes, 0);
  const pcts = apportionPercents(perVolume.map((v) => v.totalBytes));

  return {
    totalVolumes,
    totalFiles,
    totalBytes,
    perVolume: perVolume.map((v, i) => ({ ...v, sharePct: pcts[i] ?? 0 })),
  };
}

/**
 * Summarizes the most recent batch upload progress (returns null when fewer than 2 files are in the batch).
 */
export function summarizeUploadBatch(
  tasks: TransferTask[]
): { files: number; done: number; total: number } | null {
  let newest: TransferTask | undefined;
  for (const task of tasks) {
    if (task.direction !== 'upload' || !task.batchId) continue;
    if (!newest || task.createdAt > newest.createdAt) newest = task;
  }
  if (!newest?.batchId) return null;
  const batch = tasks.filter((task) => task.batchId === newest.batchId);
  if (batch.length < 2) return null;
  let done = 0;
  let total = 0;
  for (const task of batch) {
    total += task.size;
    done += Math.min(task.transferredBytes, task.size);
  }
  return { files: batch.length, done, total };
}
