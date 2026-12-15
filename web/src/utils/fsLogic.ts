import type { FileCategory, Locale } from '../types';
import { getLocaleMeta } from './i18n';

// MAX_SINGLE_FILE_BYTES matches backend telegramstore.MaxFileSize (2_097_152_000).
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

export {
  buildBreadcrumbs,
  buildPathById,
  canMoveItemsToFolder,
  collectRecursiveDeleteIds,
  computeDirectorySizes,
  computeDirectoryStats,
  getItemFullPath,
} from './fsTree';

export { searchFilesRecursively, sortFileItems } from './fsSearch';

export {
  apportionPercents,
  computeOverviewSummary,
  pickActiveVolume,
  summarizeUploadBatch,
  volumeDisplayName,
} from './fsSummary';
