import { useEffect, useState } from 'react';
import type { SortField, SortOrder } from '../types';

const PAGE_SIZE = 50;
export const PAGE_SIZE_OPTIONS = [50, 100, 200] as const;

const VIEW_STORAGE = {
  mode: 'mytgfs_view_mode_v1',
  sortField: 'mytgfs_sort_field_v1',
  sortOrder: 'mytgfs_sort_order_v1',
  pageSize: 'mytgfs_page_size_v1',
} as const;

// 读取白名单内的视图偏好；存量的手改坏值不会把界面带进未定义状态。
function readStored<T extends string>(key: string, allowed: readonly T[], fallback: T): T {
  try {
    const raw = window.localStorage.getItem(key);
    return raw && (allowed as readonly string[]).includes(raw) ? (raw as T) : fallback;
  } catch {
    return fallback;
  }
}

function readStoredNumber(key: string, allowed: readonly number[], fallback: number): number {
  try {
    const n = Number(window.localStorage.getItem(key));
    return allowed.includes(n) ? n : fallback;
  } catch {
    return fallback;
  }
}

export function useFilesViewPrefs() {
  const [viewMode, setViewMode] = useState<'list' | 'grid'>(() =>
    readStored(VIEW_STORAGE.mode, ['list', 'grid'] as const, 'list')
  );
  const [sortField, setSortField] = useState<SortField>(() =>
    readStored(VIEW_STORAGE.sortField, ['name', 'size', 'updatedAt'] as const, 'name')
  );
  const [sortOrder, setSortOrder] = useState<SortOrder>(() =>
    readStored(VIEW_STORAGE.sortOrder, ['asc', 'desc'] as const, 'asc')
  );
  const [pageSize, setPageSize] = useState(() =>
    readStoredNumber(VIEW_STORAGE.pageSize, PAGE_SIZE_OPTIONS, PAGE_SIZE)
  );

  useEffect(() => {
    try {
      localStorage.setItem(VIEW_STORAGE.mode, viewMode);
      localStorage.setItem(VIEW_STORAGE.sortField, sortField);
      localStorage.setItem(VIEW_STORAGE.sortOrder, sortOrder);
      localStorage.setItem(VIEW_STORAGE.pageSize, String(pageSize));
    } catch {
      // 隐私模式禁用存储时忽略：偏好只在本次会话生效
    }
  }, [viewMode, sortField, sortOrder, pageSize]);

  return { viewMode, setViewMode, sortField, setSortField, sortOrder, setSortOrder, pageSize, setPageSize };
}
