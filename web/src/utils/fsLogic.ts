import {
  FileCategory,
  FileItem,
  Locale,
  SortField,
  SortOrder,
  TransferTask,
  VolumeInfo,
} from '../types';
import { getLocaleMeta } from './i18n';

// MAX_SINGLE_FILE_BYTES 与后端 telegramstore.MaxFileSize 保持一致（2_097_152_000）。
// 前端比后端宽会让文件通过预检后才在服务端被拒，白等一轮上传。
export const MAX_SINGLE_FILE_BYTES = 2_097_152_000;
const CHUNK_RESUME_THRESHOLD_BYTES = 8 * 1024 * 1024; // 8 MB threshold for chunked resumable upload
export const DEFAULT_UPLOAD_CHUNK_BYTES = 4 * 1024 * 1024; // 4 MB per chunk when > 8MB

/**
 * Formats byte count into human-readable string with locale-aware numbers and units.
 * When `locale` is omitted, defaults to standard English/ASCII dot formatting for unit tests.
 */
export function formatBytes(bytes: number, decimals = 2, locale?: Locale): string {
  const units = locale ? getLocaleMeta(locale).byteUnits : ['B', 'KB', 'MB', 'GB', 'TB'];
  if (!Number.isFinite(bytes) || bytes <= 0) return `0 ${units[0]}`;
  const k = 1024;
  const dm = decimals < 0 ? 0 : decimals;
  const i = Math.min(Math.floor(Math.log(bytes) / Math.log(k)), units.length - 1);
  const val = bytes / Math.pow(k, i);

  if (!locale) {
    return `${i === 0 ? Math.round(val) : val.toFixed(dm)} ${units[i]}`;
  }

  const meta = getLocaleMeta(locale);
  try {
    const formatted = new Intl.NumberFormat(meta.htmlLang, {
      minimumFractionDigits: i === 0 ? 0 : dm,
      maximumFractionDigits: i === 0 ? 0 : dm,
    }).format(i === 0 ? Math.round(val) : val);
    return `${formatted} ${units[i]}`;
  } catch {
    return `${i === 0 ? Math.round(val) : val.toFixed(dm)} ${units[i]}`;
  }
}

/**
 * Determines file category from filename or MIME type.
 */
export function inferFileCategory(fileName: string, isDir = false): FileCategory {
  if (isDir) return 'folder';
  const ext = fileName.split('.').pop()?.toLowerCase() || '';
  if (['jpg', 'jpeg', 'png', 'webp', 'gif', 'avif', 'svg', 'bmp'].includes(ext)) {
    return 'image';
  }
  if (['mp4', 'mkv', 'webm', 'mov', 'avi'].includes(ext)) {
    return 'video';
  }
  if (['mp3', 'flac', 'wav', 'ogg', 'm4a', 'aac'].includes(ext)) {
    return 'audio';
  }
  if (ext === 'pdf') {
    return 'pdf';
  }
  if (['zip', 'tar', 'gz', '7z', 'rar', 'tgz', 'xz', 'zst'].includes(ext)) {
    return 'archive';
  }
  return 'document';
}

/**
 * Validates file upload against the 2GB single-file limit and determines chunking strategy.
 */
export interface UploadValidationResult {
  valid: boolean;
  errorCode?: 'FILE_TOO_LARGE' | 'EMPTY_NAME';
  isChunkedResume: boolean;
  chunkSize: number;
  totalChunks: number;
}

export function validateAndPlanUpload(fileName: string, sizeBytes: number): UploadValidationResult {
  if (!fileName || !fileName.trim()) {
    return {
      valid: false,
      errorCode: 'EMPTY_NAME',
      isChunkedResume: false,
      chunkSize: sizeBytes,
      totalChunks: 1,
    };
  }
  if (sizeBytes > MAX_SINGLE_FILE_BYTES) {
    return {
      valid: false,
      errorCode: 'FILE_TOO_LARGE',
      isChunkedResume: false,
      chunkSize: DEFAULT_UPLOAD_CHUNK_BYTES,
      totalChunks: 0,
    };
  }
  const isChunkedResume = sizeBytes > CHUNK_RESUME_THRESHOLD_BYTES;
  const chunkSize = isChunkedResume ? DEFAULT_UPLOAD_CHUNK_BYTES : Math.max(sizeBytes, 1);
  const totalChunks = isChunkedResume ? Math.ceil(sizeBytes / DEFAULT_UPLOAD_CHUNK_BYTES) : 1;

  return {
    valid: true,
    isChunkedResume,
    chunkSize,
    totalChunks,
  };
}

/**
 * Computes recursive size and file count for a directory or volume.
 */
export function computeDirectoryStats(
  allFiles: FileItem[],
  volumeId: string,
  rootFolderId: string | null = null
): { fileCount: number; folderCount: number; totalBytes: number } {
  const volumeItems = allFiles.filter((f) => f.volumeId === volumeId);

  if (rootFolderId === null) {
    let fileCount = 0;
    let folderCount = 0;
    let totalBytes = 0;
    for (const item of volumeItems) {
      if (item.isDir) {
        folderCount++;
      } else {
        fileCount++;
        totalBytes += item.size;
      }
    }
    return { fileCount, folderCount, totalBytes };
  }

  // BFS/DFS from rootFolderId
  const childrenMap = new Map<string | null, FileItem[]>();
  for (const item of volumeItems) {
    const list = childrenMap.get(item.parentId) || [];
    list.push(item);
    childrenMap.set(item.parentId, list);
  }

  let fileCount = 0;
  let folderCount = 0;
  let totalBytes = 0;
  const stack: string[] = [rootFolderId];

  while (stack.length > 0) {
    const currentId = stack.pop()!;
    const children = childrenMap.get(currentId) || [];
    for (const child of children) {
      if (child.isDir) {
        folderCount++;
        stack.push(child.id);
      } else {
        fileCount++;
        totalBytes += child.size;
      }
    }
  }

  return { fileCount, folderCount, totalBytes };
}

/**
 * computeDirectorySizes 一次汇总每个目录的子树文件总字节数。
 *
 * 输入：全部条目；vol 可选，传入时只统计该卷目录。
 * 输出：目录 id 到其全部后代文件字节数之和的 Map；空目录为 0，非目录不入表。
 * 预期：与 computeDirectoryStats(files, vol, dirId).totalBytes 逐目录一致；
 *       父子环只按断环边计一次，不死循环；单遍建表 + 后序传播，整体线性。
 */
export function computeDirectorySizes(allFiles: FileItem[], vol?: string): Map<string, number> {
  const dirsById = new Map<string, FileItem>();
  const subtree = new Map<string, number>();
  for (const item of allFiles) {
    if (vol !== undefined && item.volumeId !== vol) continue;
    if (item.isDir) {
      dirsById.set(item.id, item);
      subtree.set(item.id, 0);
    }
  }
  if (dirsById.size === 0) return subtree;

  // Build directory-only adjacency list and accumulate direct leaf file sizes into parent directories.
  const dirChildren = new Map<string, FileItem[]>();
  const roots: FileItem[] = [];
  for (const item of allFiles) {
    if (vol !== undefined && item.volumeId !== vol) continue;
    const parent = item.parentId ? dirsById.get(item.parentId) : undefined;
    const sameVolParent = parent && parent.volumeId === item.volumeId ? parent : undefined;
    if (item.isDir) {
      if (sameVolParent) {
        const list = dirChildren.get(sameVolParent.id);
        if (list) list.push(item);
        else dirChildren.set(sameVolParent.id, [item]);
      } else {
        roots.push(item);
      }
    } else if (sameVolParent) {
      subtree.set(sameVolParent.id, (subtree.get(sameVolParent.id) ?? 0) + item.size);
    }
  }

  const VISITING = 1;
  const DONE = 2;
  const state = new Map<string, number>();
  const broken = new Set<string>();
  const order: FileItem[] = [];

  const visit = (start: FileItem): void => {
    const stack: { item: FileItem; index: number }[] = [{ item: start, index: 0 }];
    state.set(start.id, VISITING);
    while (stack.length > 0) {
      const frame = stack[stack.length - 1]!;
      const kids = dirChildren.get(frame.item.id);
      if (kids && frame.index < kids.length) {
        const child = kids[frame.index++]!;
        const s = state.get(child.id) ?? 0;
        if (s === DONE) continue;
        if (s === VISITING) {
          broken.add(child.id);
          continue;
        }
        state.set(child.id, VISITING);
        stack.push({ item: child, index: 0 });
      } else {
        state.set(frame.item.id, DONE);
        order.push(frame.item);
        stack.pop();
      }
    }
  };

  for (const root of roots) {
    if ((state.get(root.id) ?? 0) !== DONE) visit(root);
  }
  for (const dir of dirsById.values()) {
    if ((state.get(dir.id) ?? 0) !== DONE) visit(dir);
  }

  for (let i = 0; i < order.length; i += 1) {
    const dir = order[i]!;
    if (broken.has(dir.id)) continue;
    const parent = dir.parentId ? dirsById.get(dir.parentId) : undefined;
    if (parent && parent.volumeId === dir.volumeId) {
      subtree.set(parent.id, (subtree.get(parent.id) ?? 0) + (subtree.get(dir.id) ?? 0));
    }
  }

  return subtree;
}

/**
 * buildPathById 一次构建 id 到完整路径的映射。
 *
 * 输入：全部条目（任意顺序）。
 * 输出：每个条目 id 的完整路径，与逐个调用 getItemFullPath 结果完全一致。
 * 预期：无环时目录路径记忆化复用、每个目录只展开一次；父子环或通向环的
 *       条目走与 getItemFullPath 相同的断环直算，环外节点仍可复用记忆。
 */
export function buildPathById(allFiles: FileItem[]): Map<string, string> {
  const dirsById = new Map<string, FileItem>();
  for (const item of allFiles) {
    if (item.isDir) dirsById.set(item.id, item);
  }

  const keyOf = (item: FileItem): string => `${item.volumeId}\u0000${item.id}`;
  const dirPathMemo = new Map<string, string>();
  const tainted = new Set<string>();
  const result = new Map<string, string>();

  // Direct ancestor walk identical to getItemFullPath: same-volume dirs only, visited breaks cycles.
  const directPath = (item: FileItem): string => {
    const names: string[] = [];
    let cursor: string | null = item.parentId;
    const visited = new Set<string>();
    while (cursor && !visited.has(cursor)) {
      visited.add(cursor);
      const folder = dirsById.get(cursor);
      if (!folder || folder.volumeId !== item.volumeId) break;
      names.push(folder.name);
      cursor = folder.parentId;
    }
    if (names.length === 0) return `/${item.name}`;
    names.reverse();
    return `/${names.join('/')}/${item.name}`;
  };

  for (const item of allFiles) {
    if (!item.parentId) {
      const path = `/${item.name}`;
      if (item.isDir) dirPathMemo.set(keyOf(item), path);
      result.set(item.id, path);
      continue;
    }

    if (item.isDir) {
      const memo = dirPathMemo.get(keyOf(item));
      if (memo !== undefined) {
        result.set(item.id, memo);
        continue;
      }
    }

    // Fast path: parent directory is already memoized (avoids allocating up[] and visited Set).
    const directParent = dirsById.get(item.parentId);
    if (!directParent || directParent.volumeId !== item.volumeId) {
      const path = `/${item.name}`;
      if (item.isDir) dirPathMemo.set(keyOf(item), path);
      result.set(item.id, path);
      continue;
    }
    const parentMemo = dirPathMemo.get(keyOf(directParent));
    if (parentMemo !== undefined) {
      const path = `${parentMemo}/${item.name}`;
      if (item.isDir) dirPathMemo.set(keyOf(item), path);
      result.set(item.id, path);
      continue;
    }

    const up: FileItem[] = [];
    const visited = new Set<string>();
    let cursor: string | null = item.parentId;
    let base = '';
    let hitCycle = false;
    while (cursor) {
      if (visited.has(cursor)) {
        hitCycle = true;
        break;
      }
      visited.add(cursor);
      const anc = dirsById.get(cursor);
      if (!anc || anc.volumeId !== item.volumeId) break;
      const ancKey = keyOf(anc);
      if (tainted.has(ancKey)) {
        hitCycle = true;
        break;
      }
      const memo = dirPathMemo.get(ancKey);
      if (memo !== undefined) {
        base = memo;
        break;
      }
      up.push(anc);
      cursor = anc.parentId;
    }

    let path: string;
    if (hitCycle) {
      path = directPath(item);
      if (item.isDir) tainted.add(keyOf(item));
      for (const anc of up) tainted.add(keyOf(anc));
    } else {
      let prefix = base;
      for (let i = up.length - 1; i >= 0; i -= 1) {
        const anc = up[i]!;
        prefix = prefix ? `${prefix}/${anc.name}` : `/${anc.name}`;
        dirPathMemo.set(keyOf(anc), prefix);
      }
      path = prefix ? `${prefix}/${item.name}` : `/${item.name}`;
      if (item.isDir) dirPathMemo.set(keyOf(item), path);
    }
    result.set(item.id, path);
  }
  return result;
}

/**
 * Returns all descendant IDs (including the target IDs themselves) for recursive deletion in O(N) time.
 */
export function collectRecursiveDeleteIds(allFiles: FileItem[], targetIds: string[]): Set<string> {
  const toDelete = new Set<string>(targetIds);
  if (toDelete.size === 0 || allFiles.length === 0) return toDelete;

  const childrenByParent = new Map<string, string[]>();
  for (const item of allFiles) {
    if (!item.parentId) continue;
    const list = childrenByParent.get(item.parentId);
    if (list) list.push(item.id);
    else childrenByParent.set(item.parentId, [item.id]);
  }

  const stack = Array.from(toDelete);
  while (stack.length > 0) {
    const id = stack.pop()!;
    const children = childrenByParent.get(id);
    if (!children) continue;
    for (let i = 0; i < children.length; i += 1) {
      const childId = children[i]!;
      if (!toDelete.has(childId)) {
        toDelete.add(childId);
        stack.push(childId);
      }
    }
  }
  return toDelete;
}

/**
 * Checks if moving a folder into targetParentId would create a cycle (moving into itself or its own descendant).
 */
export function canMoveItemsToFolder(
  allFiles: FileItem[],
  movingIds: string[],
  targetParentId: string | null
): boolean {
  if (targetParentId === null) return true;
  const forbiddenTargets = collectRecursiveDeleteIds(allFiles, movingIds);
  return !forbiddenTargets.has(targetParentId);
}

/**
 * Sorts files with directories ALWAYS first ("目录在前"), then by the chosen field and order,
 * using locale-aware Intl.Collator (e.g. Pinyin for zh-CN, Kana for ja-JP, Cyrillic for ru-RU).
 */
export function sortFileItems(
  items: FileItem[],
  field: SortField,
  order: SortOrder,
  allFilesForDirSizes?: FileItem[],
  locale?: Locale,
  precomputedDirSizes?: Map<string, number>
): FileItem[] {
  const dirSizeCache =
    field === 'size'
      ? (precomputedDirSizes ?? (allFilesForDirSizes ? computeDirectorySizes(allFilesForDirSizes) : new Map<string, number>()))
      : new Map<string, number>();

  const timeCache = new Map<string, number>();
  if (field === 'updatedAt') {
    for (const item of items) {
      timeCache.set(item.id, new Date(item.updatedAt).getTime());
    }
  }

  const collatorLocale = locale ? getLocaleMeta(locale).collatorLocale : undefined;
  const collator = new Intl.Collator(collatorLocale, {
    numeric: true,
    sensitivity: 'base',
  });

  return [...items].sort((a, b) => {
    // Directories ALWAYS come before regular files
    if (a.isDir !== b.isDir) {
      return a.isDir ? -1 : 1;
    }

    let cmp = 0;
    if (field === 'name') {
      cmp = collator.compare(a.name, b.name);
    } else if (field === 'size') {
      const sizeA = a.isDir ? (dirSizeCache.get(a.id) ?? 0) : a.size;
      const sizeB = b.isDir ? (dirSizeCache.get(b.id) ?? 0) : b.size;
      cmp = sizeA - sizeB;
    } else if (field === 'updatedAt') {
      cmp = (timeCache.get(a.id) ?? 0) - (timeCache.get(b.id) ?? 0);
    }

    if (cmp === 0) {
      cmp = collator.compare(a.name, b.name);
    }

    return order === 'asc' ? cmp : -cmp;
  });
}

/**
 * Recursively searches files within a volume (optionally scoped under a starting directory).
 */
export function searchFilesRecursively(
  allFiles: FileItem[],
  volumeId: string,
  query: string,
  startParentId: string | null = null
): FileItem[] {
  const trimmed = query.trim().toLowerCase();
  if (!trimmed) {
    return allFiles.filter((f) => f.volumeId === volumeId && f.parentId === startParentId);
  }

  if (startParentId === null) {
    return allFiles.filter((f) => f.volumeId === volumeId && f.name.toLowerCase().includes(trimmed));
  }

  const volumeFiles = allFiles.filter((f) => f.volumeId === volumeId);
  const descendantIds = collectRecursiveDeleteIds(volumeFiles, [startParentId]);
  descendantIds.delete(startParentId);
  return volumeFiles.filter(
    (f) => descendantIds.has(f.id) && f.name.toLowerCase().includes(trimmed)
  );
}

/**
 * Builds the breadcrumb trail from root to the given folder ID in O(N) time.
 */
export function buildBreadcrumbs(
  allFiles: FileItem[],
  volumeId: string,
  currentFolderId: string | null
): FileItem[] {
  const trail: FileItem[] = [];
  if (!currentFolderId) return trail;

  const byId = new Map<string, FileItem>();
  for (const item of allFiles) {
    if (item.volumeId === volumeId && item.isDir) {
      byId.set(item.id, item);
    }
  }

  let cursor: string | null = currentFolderId;
  const visited = new Set<string>();
  while (cursor && !visited.has(cursor)) {
    visited.add(cursor);
    const folder = byId.get(cursor);
    if (!folder) break;
    trail.push(folder);
    cursor = folder.parentId;
  }
  trail.reverse();
  return trail;
}

/**
 * Builds human-readable full path for an item inside its volume.
 */
export function getItemFullPath(allFiles: FileItem[], item: FileItem): string {
  const crumbs = buildBreadcrumbs(allFiles, item.volumeId, item.parentId);
  const prefix = crumbs.map((c) => c.name).join('/');
  return prefix ? `/${prefix}/${item.name}` : `/${item.name}`;
}

/**
 * Splits 100 integer percent points across parts so the visible total is exactly 100.
 *
 * Input: byte counts (non-negative); all-zero input is allowed.
 * Output: integer percentages with the same length, summing to 100 (all zeros when empty).
 * Expected: largest remainder method — floor every exact share, then give the
 * leftover points to the biggest fractional parts. 99.6% therefore shows as 99%,
 * and the points are taken from the smallest shares instead of rounding up to 100%.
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
 *
 * 输入：preferred 用户显式选过的卷（URL 参数 / localStorage / 点击），
 *       current 当前 state 里的卷，names 本次服务端返回的卷名列表。
 * 输出：仍然存在的卷名；列表为空时返回空串。
 * 预期：preferred 优先于 current —— 卷是异步挂载的，首屏可能只回来一部分，
 * 不能因为偏好卷暂时缺席就把它顶掉；只有偏好卷消失才回退到 current，再回退首卷。
 */
export function pickActiveVolume(preferred: string, current: string, names: string[]): string {
  if (preferred && names.includes(preferred)) return preferred;
  if (current && names.includes(current)) return current;
  return names[0] ?? '';
}

/**
 * Aggregates per-volume totals for the overview cards.
 */
export type VolumeCategoryBytes = Record<Exclude<FileCategory, 'folder'>, number>;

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
  // 百分比用最大余数法分配，保证所有卷加起来正好 100
  const pcts = apportionPercents(perVolume.map((v) => v.totalBytes));

  return {
    totalVolumes,
    totalFiles,
    totalBytes,
    perVolume: perVolume.map((v, i) => ({ ...v, sharePct: pcts[i] ?? 0 })),
  };
}

// summarizeUploadBatch 汇总最近一次批量上传的整批进度。
//
// 输入：当前任务列表（顺序不限）
// 输出：{files,done,total}；同一批次不足 2 个文件时返回 null（单文件不显示汇总条）
// 预期：批次按 createdAt 最晚的那条判定；已完成任务按 size 封顶，进度不会超过 100%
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
