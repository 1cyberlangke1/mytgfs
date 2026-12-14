import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { AlertTriangle, ChevronLeft, ChevronRight, HardDrive } from 'lucide-react';
import { motion } from 'motion/react';
import type { ConnectionStatus, FileItem, Locale, VolumeInfo } from '../types';
import {
  buildBreadcrumbs,
  buildPathById,
  canMoveItemsToFolder,
  computeDirectorySizes,
  searchFilesRecursively,
  sortFileItems,
} from '../utils/fsLogic';
import { interpolate, type Translations } from '../utils/i18n';
import {
  matchesShortcut,
  matchesShortcutWithShift,
  SHORTCUT_ACTIONS,
  type ShortcutMap,
} from '../utils/shortcuts';
import { collectDroppedFiles } from '../utils/dropEntries';
import { sourcesFromFiles, type UploadSource } from '../utils/uploadPlan';
import { runViewTransition } from '../utils/viewTransition';
import { useFilesViewPrefs } from '../hooks/useFilesViewPrefs';
import { Button, useInterruptibleViewSpring } from './ui';
import { FilesDialogs } from './FilesDialogs';
import { FileCard, FileRow } from './files/FileItemViews';
import { FilesToolbar, FilesVolumeBar, SelectionBatchBar } from './files/FilesToolbar';

interface FilesViewProps {
  t: Translations;
  locale: Locale;
  volumes: VolumeInfo[];
  activeVolumeId: string;
  onChangeVolume: (volId: string) => void;
  currentFolderId: string | null;
  onNavigateFolder: (folderId: string | null) => void;
  files: FileItem[];
  loading?: boolean;
  connectionStatus: ConnectionStatus;
  onUploadSources: (sources: UploadSource[], volumeId: string, parentId: string | null) => void;
  onImportFiles?: (volumeId: string, dir: string) => void;
  onImportFolder?: (volumeId: string, dir: string) => void;
  canPickPaths?: boolean;
  onNewTextFile: () => void;
  onPasteClipboard: () => void;
  onNotifyError: (msg: string) => void;
  onCreateFolder: (volumeId: string, parentId: string | null, name: string) => void;
  onRenameMoveItem: (itemId: string, newName: string, targetParentId: string | null) => void;
  onBatchMoveItems: (itemIds: string[], targetParentId: string | null) => void;
  onMoveItems: (itemIds: string[], targetParentId: string | null) => void;
  onDeleteItems: (itemIds: string[]) => void;
  onDownloadFile: (file: FileItem) => void;
  onPreviewFile: (file: FileItem) => void;
  canDownload: boolean;
  canPaste: boolean;
  canCreateVolume: boolean;
  canDeleteVolume: boolean;
  canAttachVolume: boolean;
  canListChannels: boolean;
  onCreateVolume: (name: string, title: string) => void;
  onAttachVolume: (name: string, chatId: number) => void;
  onDeleteVolume: (name: string) => void;
  onRefresh: () => Promise<void>;
  onRebuildVolume?: (volumeId: string) => Promise<void>;
  shortcuts: ShortcutMap;
}

/** 站内拖拽载荷 MIME：与「从系统拖文件进来上传」区分开 */
const DRAG_MIME = 'application/x-mytgfs-ids';

export const FilesView: React.FC<FilesViewProps> = (p) => {
  const { t, locale, volumes, activeVolumeId, files, shortcuts } = p;
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const dirInputRef = useRef<HTMLInputElement | null>(null);
  const searchInputRef = useRef<HTMLInputElement | null>(null);
  const listRef = useRef<HTMLDivElement | null>(null);

  const { viewMode, setViewMode, sortField, setSortField, sortOrder, setSortOrder, pageSize, setPageSize } =
    useFilesViewPrefs();

  const [searchQuery, setSearchQuery] = useState('');
  const [searchTerm, setSearchTerm] = useState('');
  const [currentPage, setCurrentPage] = useState(1);
  const [selectedIds, setSelectedIds] = useState<Set<string>>(new Set());
  const selectedIdsRef = useRef(selectedIds);
  selectedIdsRef.current = selectedIds;
  const [cursorId, setCursorId] = useState<string | null>(null);
  const [dropTargetId, setDropTargetId] = useState<string | null>(null);

  // 弹窗打开态：表单草稿态下沉到 FilesDialogs 子组件内部，敲字不重渲染整棵文件列表
  const [showNewFolder, setShowNewFolder] = useState(false);
  const [editingItem, setEditingItem] = useState<FileItem | null>(null);
  const [showBatchMove, setShowBatchMove] = useState(false);
  const [deleteIds, setDeleteIds] = useState<string[] | null>(null);

  const [refreshing, setRefreshing] = useState(false);
  const [rebuilding, setRebuilding] = useState(false);
  const [showRebuild, setShowRebuild] = useState(false);
  const [showCreate, setShowCreate] = useState(false);
  const [showDelete, setShowDelete] = useState(false);

  const currentVolume = volumes.find((v) => v.id === activeVolumeId) || volumes[0];

  // 搜索防抖：每次敲键都重排整个卷太浪费，200ms 静默后再过滤
  useEffect(() => {
    const timer = window.setTimeout(() => setSearchTerm(searchQuery), 200);
    return () => window.clearTimeout(timer);
  }, [searchQuery]);

  const breadcrumbs = useMemo(
    () => buildBreadcrumbs(files, activeVolumeId, p.currentFolderId),
    [files, activeVolumeId, p.currentFolderId]
  );
  // 路径一次建表：行内查表代替逐行回溯父链的 getItemFullPath
  const pathById = useMemo(() => buildPathById(files), [files]);
  const currentDirPath = useMemo(() => {
    if (!p.currentFolderId) return '/';
    return pathById.get(p.currentFolderId) ?? '/';
  }, [pathById, p.currentFolderId]);

  // 目录大小单遍线性汇总并缓存：同时供行渲染与 sortFileItems 复用
  const directorySizes = useMemo(() => computeDirectorySizes(files), [files]);
  const volumeDirectories = useMemo(
    () => files.filter((f) => f.volumeId === activeVolumeId && f.isDir),
    [files, activeVolumeId]
  );

  const visibleItems = useMemo(
    () =>
      sortFileItems(
        searchFilesRecursively(files, activeVolumeId, searchTerm, p.currentFolderId),
        sortField,
        sortOrder,
        files,
        locale,
        directorySizes
      ),
    [files, activeVolumeId, searchTerm, p.currentFolderId, sortField, sortOrder, locale, directorySizes]
  );
  const totalPages = Math.max(1, Math.ceil(visibleItems.length / pageSize));
  const safePage = Math.min(currentPage, totalPages);
  const pageItems = useMemo(
    () => visibleItems.slice((safePage - 1) * pageSize, safePage * pageSize),
    [visibleItems, safePage, pageSize]
  );

  const springStyle = useInterruptibleViewSpring(
    `${activeVolumeId}-${p.currentFolderId ?? 'root'}-${viewMode}-${safePage}`
  );

  const allPageSelected = pageItems.length > 0 && pageItems.every((i) => selectedIds.has(i.id));
  const somePageSelected = pageItems.some((i) => selectedIds.has(i.id));
  const clearSelection = useCallback(() => {
    setSelectedIds(new Set());
    setCursorId(null);
  }, []);
  const toggleSelectOne = useCallback(
    (id: string) =>
      setSelectedIds((prev) => {
        const next = new Set(prev);
        if (next.has(id)) next.delete(id);
        else next.add(id);
        return next;
      }),
    []
  );
  const toggleSelectPage = () => {
    const ids = pageItems.map((i) => i.id);
    setSelectedIds((prev) => {
      const next = new Set(prev);
      if (allPageSelected) ids.forEach((id) => next.delete(id));
      else ids.forEach((id) => next.add(id));
      return next;
    });
  };

  const openFolder = useCallback(
    (folderId: string | null) =>
      runViewTransition(() => {
        p.onNavigateFolder(folderId);
        clearSelection();
        setCurrentPage(1);
        setSearchQuery('');
      }),
    [p.onNavigateFolder, clearSelection]
  );
  const upOneLevel = () => {
    if (!p.currentFolderId) return;
    openFolder(files.find((f) => f.id === p.currentFolderId)?.parentId ?? null);
  };

  // Esc 统一在 document 上监听：空目录里列表容器不渲染，挂在容器上就按不到
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.defaultPrevented || !matchesShortcut(e, shortcuts.back)) return;
      if (document.querySelector('dialog[open]')) return;
      const tag = (e.target as HTMLElement | null)?.tagName ?? '';
      if (tag === 'INPUT' || tag === 'TEXTAREA' || tag === 'SELECT') {
        if (searchInputRef.current && e.target === searchInputRef.current) {
          e.preventDefault();
          setSearchQuery('');
          setCurrentPage(1);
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
      if (!p.currentFolderId) return;
      e.preventDefault();
      upOneLevel();
    };
    document.addEventListener('keydown', onKey);
    return () => document.removeEventListener('keydown', onKey);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [selectedIds, cursorId, p.currentFolderId, files, shortcuts]);

  // 键盘游标移出视口时把目标行带回来
  useEffect(() => {
    if (!cursorId) return;
    document.querySelector(`[data-file-id="${CSS.escape(cursorId)}"]`)?.scrollIntoView({ block: 'nearest' });
  }, [cursorId]);

  // 进入文件页把焦点交给列表：纯键盘用户切过来就能直接按方向键
  useEffect(() => {
    const el = listRef.current;
    if (!el) return;
    const active = document.activeElement as HTMLElement | null;
    if ((!active || active === document.body || !active.closest('#main')) && !document.querySelector('dialog[open]')) {
      el.focus({ preventScroll: true });
    }
  }, []);

  const onDropFiles = (e: React.DragEvent<HTMLDivElement>) => {
    if (e.dataTransfer.types.includes(DRAG_MIME)) return;
    e.preventDefault();
    void collectDroppedFiles(e.dataTransfer)
      .then((sources) => {
        if (sources.length > 0) p.onUploadSources(sources, activeVolumeId, p.currentFolderId);
      })
      .catch(() => p.onNotifyError(t.files.dropReadFailed));
  };
  const onDragStartItem = useCallback((e: React.DragEvent, item: FileItem) => {
    const curSelected = selectedIdsRef.current;
    const ids = curSelected.has(item.id) ? Array.from(curSelected) : [item.id];
    e.dataTransfer.setData(DRAG_MIME, JSON.stringify(ids));
    e.dataTransfer.effectAllowed = 'move';
  }, []);
  const onFolderDragOver = useCallback((e: React.DragEvent, folderId: string) => {
    if (!e.dataTransfer.types.includes(DRAG_MIME)) return;
    e.preventDefault();
    e.stopPropagation();
    e.dataTransfer.dropEffect = 'move';
    setDropTargetId(folderId);
  }, []);
  const onFolderDragLeave = useCallback(() => setDropTargetId(null), []);
  const onFolderDrop = useCallback(
    (e: React.DragEvent, folderId: string | null) => {
      if (!e.dataTransfer.types.includes(DRAG_MIME)) return;
      e.preventDefault();
      e.stopPropagation();
      setDropTargetId(null);
      let ids: string[] = [];
      try {
        ids = JSON.parse(e.dataTransfer.getData(DRAG_MIME)) as string[];
      } catch {
        return;
      }
      if (ids.length > 0 && (!folderId || canMoveItemsToFolder(files, ids, folderId))) {
        p.onMoveItems(ids, folderId);
      }
    },
    [files, p.onMoveItems]
  );
  const handleCursor = useCallback((id: string) => setCursorId(id), []);
  const handleNameAction = useCallback(
    (item: FileItem) => {
      if (item.isDir) openFolder(item.id);
      else p.onPreviewFile(item);
    },
    [openFolder, p.onPreviewFile]
  );
  const handleDeleteRow = useCallback((id: string) => setDeleteIds([id]), []);
  const openEdit = useCallback((item: FileItem) => setEditingItem(item), []);

  // 列表键盘操作：↑↓ 移动、全选、勾选、打开、改名、删除
  const onListKeyDown = (e: React.KeyboardEvent) => {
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
      // 首/末项继续外走时不拦截，让页面级方向键把焦点移出列表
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
      else p.onPreviewFile(current);
    } else if (matchesShortcut(e, shortcuts.rename)) {
      e.preventDefault();
      openEdit(current);
    } else if (matchesShortcut(e, shortcuts.delete)) {
      e.preventDefault();
      setDeleteIds(selectedIds.size > 0 ? [...selectedIds] : [current.id]);
    }
  };

  const handleSubmitNewFolder = (rawName: string): boolean => {
    const name = rawName.trim();
    if (!name) return false;
    if (/[\\/]/.test(name) || name === '.' || name === '..') {
      p.onNotifyError(t.files.nameNoSeparator);
      return false;
    }
    if (new TextEncoder().encode(name).length > 255) {
      p.onNotifyError(t.files.nameTooLong);
      return false;
    }
    p.onCreateFolder(activeVolumeId, p.currentFolderId, name);
    return true;
  };
  const handleSubmitRename = (item: FileItem, name: string, targetFolderId: string | null) => {
    p.onRenameMoveItem(item.id, name, targetFolderId);
  };
  const handleSubmitBatchMove = (targetFolderId: string | null) => {
    const ids = Array.from(selectedIds);
    if (ids.length === 0) return;
    p.onBatchMoveItems(ids, targetFolderId);
    clearSelection();
  };
  const confirmDelete = () => {
    if (!deleteIds || deleteIds.length === 0) return;
    p.onDeleteItems(deleteIds);
    setSelectedIds((prev) => {
      const next = new Set(prev);
      deleteIds.forEach((id) => next.delete(id));
      return next;
    });
    setDeleteIds(null);
  };

  const ariaKeyShortcuts = SHORTCUT_ACTIONS.map((a) => shortcuts[a].replace(/^Ctrl\+/, 'Control+')).join(' ');
  const showRowCv = pageItems.length > 120;
  const showFullPath = searchTerm.trim().length > 0;

  return (
    <div
      className="stagger space-y-4"
      onDragOver={(e) => {
        // 只对外部文件放行：站内拖拽由行/面包屑自己处理
        if (e.dataTransfer.types.includes('Files')) e.preventDefault();
      }}
      onDrop={onDropFiles}
    >
      <input ref={fileInputRef} type="file" multiple onChange={onPickInput} className="hidden" aria-label={t.files.uploadFileBtn} />
      <input
        ref={dirInputRef}
        type="file"
        // @ts-expect-error webkitdirectory is supported for directory upload
        webkitdirectory=""
        directory=""
        multiple
        onChange={onPickInput}
        className="hidden"
        aria-label={t.files.uploadDirBtn}
      />

      <FilesVolumeBar
        t={t}
        volumes={volumes}
        activeVolumeId={activeVolumeId}
        currentVolume={currentVolume}
        refreshing={refreshing}
        rebuilding={rebuilding}
        canCreateVolume={p.canCreateVolume}
        canDeleteVolume={p.canDeleteVolume}
        hasRebuild={Boolean(p.onRebuildVolume)}
        onSelectVolume={(volId) => {
          p.onChangeVolume(volId);
          clearSelection();
          setCurrentPage(1);
          setSearchQuery('');
        }}
        onRefresh={onRefresh}
        onOpenRebuild={() => setShowRebuild(true)}
        onOpenCreate={() => setShowCreate(true)}
        onOpenDelete={() => setShowDelete(true)}
      />

      <div className="surface-card rounded-xl overflow-hidden">
        <FilesToolbar
          t={t}
          locale={locale}
          currentVolume={currentVolume}
          currentFolderId={p.currentFolderId}
          breadcrumbs={breadcrumbs}
          dropTargetId={dropTargetId}
          searchInputRef={searchInputRef}
          searchQuery={searchQuery}
          sortField={sortField}
          sortOrder={sortOrder}
          pageSize={pageSize}
          viewMode={viewMode}
          canPaste={p.canPaste}
          onUpOneLevel={upOneLevel}
          onOpenFolder={openFolder}
          onFolderDragOver={onFolderDragOver}
          onClearDropTarget={() => setDropTargetId(null)}
          onFolderDrop={onFolderDrop}
          onSearchChange={(val) => {
            setSearchQuery(val);
            setCurrentPage(1);
          }}
          onClearSearch={() => {
            setSearchQuery('');
            setCurrentPage(1);
          }}
          onSortFieldChange={setSortField}
          onToggleSortOrder={() => setSortOrder((o) => (o === 'asc' ? 'desc' : 'asc'))}
          onPickFile={() => (p.canPickPaths && p.onImportFiles ? p.onImportFiles(activeVolumeId, currentDirPath) : fileInputRef.current?.click())}
          onPickFolder={() => (p.canPickPaths && p.onImportFolder ? p.onImportFolder(activeVolumeId, currentDirPath) : dirInputRef.current?.click())}
          onNewText={p.onNewTextFile}
          onPasteClipboard={p.onPasteClipboard}
          onOpenNewFolder={() => setShowNewFolder(true)}
          onPageSizeChange={(n) => {
            setPageSize(n);
            setCurrentPage(1);
          }}
          onViewModeChange={setViewMode}
        />

        {selectedIds.size > 0 && (
          <SelectionBatchBar
            t={t}
            locale={locale}
            count={selectedIds.size}
            onBatchMove={() => setShowBatchMove(true)}
            onBatchDelete={() => setDeleteIds(Array.from(selectedIds))}
            onClearSelection={clearSelection}
          />
        )}

        {p.connectionStatus === 'invalid_credentials' ? (
          <div className="p-12 text-center space-y-2">
            <AlertTriangle className="w-7 h-7 text-red-500 mx-auto" />
            <h3 className="text-sm font-semibold text-zinc-900 dark:text-zinc-100">{t.files.connErrorEmptyTitle}</h3>
            <p className="text-xs text-zinc-500 dark:text-zinc-400 max-w-md mx-auto">{t.files.connErrorEmptyDesc}</p>
          </div>
        ) : p.loading && files.length === 0 ? (
          <div className="p-4 space-y-3" aria-busy="true" aria-live="polite">
            {Array.from({ length: 6 }, (_, i) => (
              <div key={i} className="flex items-center gap-3">
                <div className="skeleton w-9 h-9 rounded-lg shrink-0" />
                <div className="flex-1 space-y-2">
                  <div className="skeleton h-3 rounded w-1/3" />
                  <div className="skeleton h-2.5 rounded w-1/5" />
                </div>
                <div className="skeleton h-3 rounded w-16" />
              </div>
            ))}
          </div>
        ) : visibleItems.length === 0 ? (
          <div className="p-12 text-center space-y-2">
            <HardDrive className="w-8 h-8 text-zinc-400 mx-auto" />
            <h3 className="text-sm font-semibold text-zinc-900 dark:text-zinc-100">
              {searchTerm.trim() ? t.files.emptySearchTitle : t.files.emptyDirTitle}
            </h3>
          </div>
        ) : viewMode === 'grid' ? (
          <motion.div
            ref={listRef}
            style={springStyle}
            tabIndex={0}
            onKeyDown={onListKeyDown}
            aria-keyshortcuts={ariaKeyShortcuts}
            aria-label={t.files.colName}
            className="stagger p-4 grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4 will-change-transform outline-none focus-visible:ring-2 focus-visible:ring-blue-500/40 rounded-lg"
          >
            {pageItems.map((item) => (
              <FileCard
                key={item.id}
                item={item}
                t={t}
                locale={locale}
                isSelected={selectedIds.has(item.id)}
                isCursor={cursorId === item.id}
                isDropTarget={dropTargetId === item.id}
                displaySize={item.isDir ? (directorySizes.get(item.id) ?? 0) : item.size}
                searchTerm={searchTerm}
                canDownload={p.canDownload}
                selectLabel={interpolate(t.a11y.selectItem, { name: item.name }, locale)}
                onToggleSelect={toggleSelectOne}
                onCursor={handleCursor}
                onNameAction={handleNameAction}
                onPreview={p.onPreviewFile}
                onDownload={p.onDownloadFile}
                onEdit={openEdit}
                onDelete={handleDeleteRow}
                onDragStart={onDragStartItem}
                onFolderDragOver={onFolderDragOver}
                onFolderDragLeave={onFolderDragLeave}
                onFolderDrop={onFolderDrop}
              />
            ))}
          </motion.div>
        ) : (
          <motion.div
            ref={listRef}
            style={springStyle}
            tabIndex={0}
            onKeyDown={onListKeyDown}
            aria-keyshortcuts={ariaKeyShortcuts}
            aria-label={t.files.colName}
            className="will-change-transform outline-none focus-visible:ring-2 focus-visible:ring-blue-500/40 rounded-lg"
          >
            <div className="hidden md:grid md:grid-cols-12 items-center px-4 py-2.5 bg-zinc-50/80 dark:bg-zinc-900/50 border-b border-zinc-200/80 dark:border-zinc-800/80 text-xs font-medium text-zinc-500 dark:text-zinc-400">
              <div className="col-span-5 flex items-center gap-3">
                <label className="w-6 h-6 inline-flex items-center justify-center cursor-pointer">
                  <input
                    type="checkbox"
                    aria-label={t.a11y.selectAllPage}
                    checked={allPageSelected}
                    ref={(el) => {
                      // 半选态只能走 DOM 属性，React 没有对应受控 prop
                      if (el) el.indeterminate = somePageSelected && !allPageSelected;
                    }}
                    onChange={toggleSelectPage}
                    className="w-4 h-4 rounded border-zinc-300 text-blue-600 focus:ring-blue-500 cursor-pointer"
                  />
                </label>
                <span>{t.files.colName}</span>
              </div>
              <div className="col-span-2 text-end pe-4">{t.files.colSize}</div>
              <div className="col-span-2 text-end pe-4">{t.files.colUpdated}</div>
              <div className="col-span-3 text-end">{t.files.colActions}</div>
            </div>
            <div className="stagger divide-y divide-zinc-200/70 dark:divide-zinc-800/70">
              {pageItems.map((item) => (
                <FileRow
                  key={item.id}
                  item={item}
                  t={t}
                  locale={locale}
                  isSelected={selectedIds.has(item.id)}
                  isCursor={cursorId === item.id}
                  isDropTarget={dropTargetId === item.id}
                  showRowCv={showRowCv}
                  displaySize={item.isDir ? (directorySizes.get(item.id) ?? 0) : item.size}
                  fullPath={pathById.get(item.id)}
                  showFullPath={showFullPath}
                  searchTerm={searchTerm}
                  canDownload={p.canDownload}
                  selectLabel={interpolate(t.a11y.selectItem, { name: item.name }, locale)}
                  onToggleSelect={toggleSelectOne}
                  onCursor={handleCursor}
                  onNameAction={handleNameAction}
                  onPreview={p.onPreviewFile}
                  onDownload={p.onDownloadFile}
                  onEdit={openEdit}
                  onDelete={handleDeleteRow}
                  onDragStart={onDragStartItem}
                  onFolderDragOver={onFolderDragOver}
                  onFolderDragLeave={onFolderDragLeave}
                  onFolderDrop={onFolderDrop}
                />
              ))}
            </div>
          </motion.div>
        )}

        <div className="px-4 py-3 bg-zinc-50/70 dark:bg-zinc-900/40 border-t border-zinc-200/80 dark:border-zinc-800/80 flex flex-col sm:flex-row sm:items-center sm:justify-end gap-3">
          <div className="flex items-center justify-between sm:justify-end gap-3 shrink-0">
            <span className="text-xs tabular-nums text-zinc-500 dark:text-zinc-400">
              {interpolate(t.files.pageInfo, { page: safePage, total: totalPages, count: visibleItems.length }, locale)}
            </span>
            <div className="flex items-center gap-1.5">
              <Button type="button" variant="outline" size="sm" disabled={safePage <= 1} onClick={() => setCurrentPage((n) => Math.max(1, n - 1))}>
                <ChevronLeft className="w-3.5 h-3.5" />
                <span>{t.files.pagePrev}</span>
              </Button>
              <Button type="button" variant="outline" size="sm" disabled={safePage >= totalPages} onClick={() => setCurrentPage((n) => Math.min(totalPages, n + 1))}>
                <span>{t.files.pageNext}</span>
                <ChevronRight className="w-3.5 h-3.5" />
              </Button>
            </div>
          </div>
        </div>
      </div>

      <FilesDialogs
        t={t}
        locale={locale}
        files={files}
        volumeDirectories={volumeDirectories}
        currentVolume={currentVolume}
        activeVolumeId={activeVolumeId}
        showNewFolderModal={showNewFolder}
        onCloseNewFolder={() => setShowNewFolder(false)}
        onSubmitNewFolder={handleSubmitNewFolder}
        editingItem={editingItem}
        onCloseEdit={() => setEditingItem(null)}
        onSubmitRenameMove={handleSubmitRename}
        showBatchMoveModal={showBatchMove}
        initialBatchTargetFolderId={p.currentFolderId}
        selectedIds={selectedIds}
        onCloseBatchMove={() => setShowBatchMove(false)}
        onSubmitBatchMove={handleSubmitBatchMove}
        deleteConfirmIds={deleteIds}
        onCloseDeleteConfirm={() => setDeleteIds(null)}
        onConfirmDelete={confirmDelete}
        showCreateVolume={showCreate}
        canAttachVolume={p.canAttachVolume}
        canListChannels={p.canListChannels}
        onCloseCreateVolume={() => setShowCreate(false)}
        onCreateVolume={p.onCreateVolume}
        onAttachVolume={p.onAttachVolume}
        showDeleteVolume={showDelete}
        onCloseDeleteVolume={() => setShowDelete(false)}
        onDeleteVolume={p.onDeleteVolume}
        showRebuildConfirm={showRebuild}
        onCloseRebuildConfirm={() => setShowRebuild(false)}
        onRebuildVolume={p.onRebuildVolume}
        rebuilding={rebuilding}
        setRebuilding={setRebuilding}
        onNotifyError={p.onNotifyError}
      />
    </div>
  );

  async function onRefresh() {
    setRefreshing(true);
    try {
      await p.onRefresh();
    } finally {
      setRefreshing(false);
    }
  }

  function onPickInput(e: React.ChangeEvent<HTMLInputElement>) {
    if (e.target.files && e.target.files.length > 0) {
      // 目录选择靠 webkitRelativePath 保留层级；清空 value 以便重复选同一批文件
      p.onUploadSources(sourcesFromFiles(e.target.files), activeVolumeId, p.currentFolderId);
      e.target.value = '';
    }
  }
};
