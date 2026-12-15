import type { FileItem, Locale, SortField, SortOrder } from '../types';
import { collectRecursiveDeleteIds, computeDirectorySizes } from './fsTree';
import { getLocaleMeta } from './i18n';

/**
 * Sorts files with directories ALWAYS first, then by the chosen field and order,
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
      ? (precomputedDirSizes ??
          (allFilesForDirSizes ? computeDirectorySizes(allFilesForDirSizes) : new Map<string, number>()))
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
