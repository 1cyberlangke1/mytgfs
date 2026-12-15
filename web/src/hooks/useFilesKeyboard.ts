import { useCallback, useEffect, useMemo, type Dispatch, type KeyboardEvent, type RefObject, type SetStateAction } from 'react';
import type { FileItem } from '../types';
import {
  matchesShortcut,
  matchesShortcutWithShift,
  SHORTCUT_ACTIONS,
  type ShortcutMap,
} from '../utils/shortcuts';

interface UseFilesKeyboardParams {
  pageItems: FileItem[];
  currentFolderId: string | null;
  shortcuts: ShortcutMap;
  selectedIds: Set<string>;
  setSelectedIds: Dispatch<SetStateAction<Set<string>>>;
  cursorId: string | null;
  setCursorId: Dispatch<SetStateAction<string | null>>;
  searchInputRef: RefObject<HTMLInputElement | null>;
  listRef: RefObject<HTMLDivElement | null>;
  clearSelection: () => void;
  toggleSelectOne: (id: string) => void;
  openFolder: (folderId: string | null) => void;
  upOneLevel: () => void;
  onPreviewFile: (file: FileItem) => void;
  onOpenEdit: (item: FileItem) => void;
  onRequestDelete: (ids: string[]) => void;
  onResetSearch: () => void;
}

export function useFilesKeyboard(p: UseFilesKeyboardParams) {
  const {
    pageItems,
    currentFolderId,
    shortcuts,
    selectedIds,
    setSelectedIds,
    cursorId,
    setCursorId,
    searchInputRef,
    listRef,
    clearSelection,
    toggleSelectOne,
    openFolder,
    upOneLevel,
    onPreviewFile,
    onOpenEdit,
    onRequestDelete,
    onResetSearch,
  } = p;

  // Listen for back/Escape on document so it still works when the list container is not rendered (empty folder).
  useEffect(() => {
    const onKey = (e: globalThis.KeyboardEvent) => {
      if (e.defaultPrevented || !matchesShortcut(e, shortcuts.back)) return;
      if (document.querySelector('dialog[open]')) return;
      const tag = (e.target as HTMLElement | null)?.tagName ?? '';
      if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') {
        if (searchInputRef.current && e.target === searchInputRef.current) {
          e.preventDefault();
          onResetSearch();
          searchInputRef.current.blur();
          listRef.current?.focus();
        }
        return;
      }
      if (selectedIds.size > 0 || cursorId) {
        e.preventDefault();
        clearSelection();
        return;
      }
      if (!currentFolderId) return;
      e.preventDefault();
      upOneLevel();
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
  }, [selectedIds, cursorId, currentFolderId, shortcuts, clearSelection, upOneLevel, onResetSearch, searchInputRef, listRef]);

  // Keep the keyboard cursor row scrolled into view.
  useEffect(() => {
    if (!cursorId) return;
    document.querySelector(`[data-file-id="${CSS.escape(cursorId)}"]`)?.scrollIntoView({ block: 'nearest' });
  }, [cursorId]);

  // Focus the list container on entering FilesView so keyboard users can immediately navigate.
  useEffect(() => {
    const el = listRef.current;
    if (!el) return;
    const active = document.activeElement as HTMLElement | null;
    if ((!active || active === document.body || !active.closest('#main')) && !document.querySelector('dialog[open]')) {
      el.focus({ preventScroll: true });
    }
  }, [listRef]);

  const onListKeyDown = useCallback(
    (e: KeyboardEvent) => {
      if (pageItems.length === 0) return;
      if (matchesShortcut(e, shortcuts.selectAll)) {
        e.preventDefault();
        setSelectedIds(new Set(pageItems.map((i) => i.id)));
        return;
      }
      const down = matchesShortcutWithShift(e, shortcuts.moveDown);
      const up = matchesShortcutWithShift(e, shortcuts.moveUp);
      if (down || up) {
        const step = down ? 1 : -1;
        const at = pageItems.findIndex((i) => i.id === cursorId);
        // Do not swallow boundary arrows so page-level navigation can move focus out of the list.
        if (at >= 0 && ((down && at === pageItems.length - 1) || (up && at === 0))) return;
        e.preventDefault();
        const next = at < 0 ? (step > 0 ? 0 : pageItems.length - 1) : Math.min(pageItems.length - 1, Math.max(0, at + step));
        const target = pageItems[next];
        if (!target) return;
        setCursorId(target.id);
        if (e.shiftKey) setSelectedIds((prev) => new Set(prev).add(target.id));
        return;
      }
      const current = pageItems.find((i) => i.id === cursorId);
      if (!current) return;
      if (matchesShortcut(e, shortcuts.toggleSelect)) {
        e.preventDefault();
        toggleSelectOne(current.id);
      } else if (matchesShortcut(e, shortcuts.confirm)) {
        e.preventDefault();
        if (current.isDir) openFolder(current.id);
        else onPreviewFile(current);
      } else if (matchesShortcut(e, shortcuts.rename)) {
        e.preventDefault();
        onOpenEdit(current);
      } else if (matchesShortcut(e, shortcuts.delete)) {
        e.preventDefault();
        onRequestDelete(selectedIds.size > 0 ? [...selectedIds] : [current.id]);
      }
    },
    [
      pageItems,
      shortcuts,
      cursorId,
      selectedIds,
      setSelectedIds,
      setCursorId,
      toggleSelectOne,
      openFolder,
      onPreviewFile,
      onOpenEdit,
      onRequestDelete,
    ]
  );

  const ariaKeyShortcuts = useMemo(
    () => SHORTCUT_ACTIONS.map((a) => shortcuts[a].replace(/^Ctrl\+/, 'Control+')).join(' '),
    [shortcuts]
  );

  return { onListKeyDown, ariaKeyShortcuts };
}
