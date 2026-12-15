import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import type { ConnectionStatus, FileItem, Locale, VolumeInfo } from '../types';
import {
  buildBreadcrumbs,
  buildPathById,
  computeDirectorySizes,
  searchFilesRecursively,
  sortFileItems,
} from '../utils/fsLogic';
import type { Translations } from '../utils/i18n';
import type { ShortcutMap } from '../utils/shortcuts';
import { sourcesFromFiles, type UploadSource } from '../utils/uploadPlan';
import { runViewTransition } from '../utils/viewTransition';
import { useFilesViewPrefs } from '../hooks/useFilesViewPrefs';
import { useFilesKeyboard } from '../hooks/useFilesKeyboard';
import { useFilesDragDrop } from '../hooks/useFilesDragDrop';
import { useInterruptibleViewSpring } from './ui';
import { FilesDialogs } from './FilesDialogs';
import { FilesContent } from './files/FilesContent';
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

  useEffect(() => {
    const timer = window.setTimeout(() => setSearchTerm(searchQuery), 200);
    return () => window.clearTimeout(timer);
  }, [searchQuery]);

  const breadcrumbs = useMemo(
    () => buildBreadcrumbs(files, activeVolumeId, p.currentFolderId),
    [files, activeVolumeId, p.currentFolderId]
  );
  const pathById = useMemo(() => buildPathById(files), [files]);
  const currentDirPath = useMemo(() => {
    if (!p.currentFolderId) return '/';
    return pathById.get(p.currentFolderId) ?? '/';
  }, [pathById, p.currentFolderId]);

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
  const upOneLevel = useCallback(() => {
    if (!p.currentFolderId) return;
    openFolder(files.find((f) => f.id === p.currentFolderId)?.parentId ?? null);
  }, [p.currentFolderId, files, openFolder]);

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
  const resetSearch = useCallback(() => {
    setSearchQuery('');
    setCurrentPage(1);
  }, []);

  const { onListKeyDown, ariaKeyShortcuts } = useFilesKeyboard({
    pageItems,
    currentFolderId: p.currentFolderId,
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
    onPreviewFile: p.onPreviewFile,
    onOpenEdit: openEdit,
    onRequestDelete: setDeleteIds,
    onResetSearch: resetSearch,
  });

  const {
    dropTargetId,
    clearDropTarget,
    onContainerDragOver,
    onDropFiles,
    onDragStartItem,
    onFolderDragOver,
    onFolderDragLeave,
    onFolderDrop,
  } = useFilesDragDrop({
    files,
    activeVolumeId,
    currentFolderId: p.currentFolderId,
    selectedIdsRef,
    dropReadFailedMsg: t.files.dropReadFailed,
    onUploadSources: p.onUploadSources,
    onMoveItems: p.onMoveItems,
    onNotifyError: p.onNotifyError,
  });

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

  return (
    <div className="stagger space-y-4" onDragOver={onContainerDragOver} onDrop={onDropFiles}>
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
          onClearDropTarget={clearDropTarget}
          onFolderDrop={onFolderDrop}
          onSearchChange={(val) => {
            setSearchQuery(val);
            setCurrentPage(1);
          }}
          onClearSearch={resetSearch}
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

        <FilesContent
          t={t}
          locale={locale}
          connectionStatus={p.connectionStatus}
          loading={p.loading}
          totalFilesCount={files.length}
          visibleCount={visibleItems.length}
          pageItems={pageItems}
          viewMode={viewMode}
          listRef={listRef}
          springStyle={springStyle}
          onListKeyDown={onListKeyDown}
          ariaKeyShortcuts={ariaKeyShortcuts}
          selectedIds={selectedIds}
          cursorId={cursorId}
          dropTargetId={dropTargetId}
          allPageSelected={allPageSelected}
          somePageSelected={somePageSelected}
          directorySizes={directorySizes}
          pathById={pathById}
          searchTerm={searchTerm}
          showFullPath={searchTerm.trim().length > 0}
          canDownload={p.canDownload}
          safePage={safePage}
          totalPages={totalPages}
          onToggleSelectPage={toggleSelectPage}
          onToggleSelectOne={toggleSelectOne}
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
          onPrevPage={() => setCurrentPage((n) => Math.max(1, n - 1))}
          onNextPage={() => setCurrentPage((n) => Math.min(totalPages, n + 1))}
        />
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
      p.onUploadSources(sourcesFromFiles(e.target.files), activeVolumeId, p.currentFolderId);
      e.target.value = '';
    }
  }
};
