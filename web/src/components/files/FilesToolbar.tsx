import React from 'react';
import {
  ArrowDown,
  ArrowUp,
  CornerLeftUp,
  Database,
  FolderPlus,
  LayoutGrid,
  List,
  Plus,
  RefreshCw,
  Search,
  Trash2,
  X,
} from 'lucide-react';
import { motion } from 'motion/react';
import type { FileItem, Locale, SortField, SortOrder, VolumeInfo } from '../../types';
import { volumeDisplayName } from '../../utils/fsLogic';
import { formatNumber, formatPlural, type Translations } from '../../utils/i18n';
import { PAGE_SIZE_OPTIONS } from '../../hooks/useFilesViewPrefs';
import { Button, Input, IOS_BOUNCE_SPRING, Select } from '../ui';
import { UploadMenu } from '../UploadMenu';

interface FilesVolumeBarProps {
  t: Translations;
  volumes: VolumeInfo[];
  activeVolumeId: string;
  currentVolume?: VolumeInfo;
  refreshing: boolean;
  rebuilding: boolean;
  canCreateVolume: boolean;
  canDeleteVolume: boolean;
  hasRebuild: boolean;
  onSelectVolume: (volumeId: string) => void;
  onRefresh: () => void;
  onOpenRebuild: () => void;
  onOpenCreate: () => void;
  onOpenDelete: () => void;
}

export const FilesVolumeBar: React.FC<FilesVolumeBarProps> = ({
  t,
  volumes,
  activeVolumeId,
  currentVolume,
  refreshing,
  rebuilding,
  canCreateVolume,
  canDeleteVolume,
  hasRebuild,
  onSelectVolume,
  onRefresh,
  onOpenRebuild,
  onOpenCreate,
  onOpenDelete,
}) => (
  <div className="flex flex-wrap items-center gap-2">
    <label htmlFor="volume-select-control" className="text-xs font-medium text-zinc-500 dark:text-zinc-400 shrink-0">
      {t.files.volumeSelectorLabel}
    </label>
    <Select
      id="volume-select-control"
      value={activeVolumeId}
      onChange={(e) => onSelectVolume(e.target.value)}
      className="min-w-0 max-w-[55%] sm:max-w-none sm:w-auto font-semibold"
    >
      {volumes.map((v) => (
        <option key={v.id} value={v.id} className="bg-white dark:bg-zinc-900 text-zinc-900 dark:text-zinc-100">
          {volumeDisplayName(v.name, v.title)}
        </option>
      ))}
    </Select>
    <Button type="button" variant="outline" disabled={refreshing} onClick={onRefresh} aria-label={t.files.refreshBtn} title={t.files.refreshBtn}>
      <RefreshCw className={`w-3.5 h-3.5 ${refreshing ? 'animate-spin' : ''}`} />
      <span>{t.files.refreshBtn}</span>
    </Button>
    {hasRebuild && (
      <Button type="button" variant="outline" disabled={rebuilding || !activeVolumeId} onClick={onOpenRebuild} aria-label={t.files.rebuildBtn} title={t.files.rebuildBtn}>
        <Database className={`w-3.5 h-3.5 ${rebuilding ? 'animate-pulse' : ''}`} />
        <span>{t.files.rebuildBtn}</span>
      </Button>
    )}
    {canCreateVolume && (
      <Button type="button" variant="outline" onClick={onOpenCreate}>
        <Plus className="w-3.5 h-3.5" />
        <span>{t.volume.createBtn}</span>
      </Button>
    )}
    {canDeleteVolume && currentVolume && (
      <Button type="button" variant="outline" onClick={onOpenDelete} className="border-red-300/80 text-red-600 dark:border-red-500/40 dark:text-red-400 hover:bg-red-500/10">
        <Trash2 className="w-3.5 h-3.5" />
        <span>{t.volume.deleteBtn}</span>
      </Button>
    )}
  </div>
);

interface FilesToolbarProps {
  t: Translations;
  locale: Locale;
  currentVolume?: VolumeInfo;
  currentFolderId: string | null;
  breadcrumbs: FileItem[];
  dropTargetId: string | null;
  searchInputRef: React.RefObject<HTMLInputElement | null>;
  searchQuery: string;
  sortField: SortField;
  sortOrder: SortOrder;
  pageSize: number;
  viewMode: 'list' | 'grid';
  canPaste: boolean;
  onUpOneLevel: () => void;
  onOpenFolder: (folderId: string | null) => void;
  onFolderDragOver: (e: React.DragEvent, folderId: string) => void;
  onClearDropTarget: () => void;
  onFolderDrop: (e: React.DragEvent, folderId: string | null) => void;
  onSearchChange: (value: string) => void;
  onClearSearch: () => void;
  onSortFieldChange: (field: SortField) => void;
  onToggleSortOrder: () => void;
  onPickFile: () => void;
  onPickFolder: () => void;
  onNewText: () => void;
  onPasteClipboard: () => void;
  onOpenNewFolder: () => void;
  onPageSizeChange: (size: number) => void;
  onViewModeChange: (mode: 'list' | 'grid') => void;
}

const crumbClass = (active: boolean, dropping: boolean) =>
  `h-8 px-2.5 rounded-md text-xs font-mono truncate max-w-[160px] transition-colors cursor-pointer ${dropping ? 'drop-target ' : ''}${
    active
      ? 'font-semibold text-blue-600 dark:text-blue-400 bg-blue-500/10'
      : 'text-zinc-600 dark:text-zinc-400 hover:text-zinc-950 dark:hover:text-white'
  }`;

export const FilesToolbar: React.FC<FilesToolbarProps> = ({
  t,
  locale,
  currentVolume,
  currentFolderId,
  breadcrumbs,
  dropTargetId,
  searchInputRef,
  searchQuery,
  sortField,
  sortOrder,
  pageSize,
  viewMode,
  canPaste,
  onUpOneLevel,
  onOpenFolder,
  onFolderDragOver,
  onClearDropTarget,
  onFolderDrop,
  onSearchChange,
  onClearSearch,
  onSortFieldChange,
  onToggleSortOrder,
  onPickFile,
  onPickFolder,
  onNewText,
  onPasteClipboard,
  onOpenNewFolder,
  onPageSizeChange,
  onViewModeChange,
}) => (
  <div className="p-3 sm:px-4 flex flex-col lg:flex-row lg:items-center justify-between gap-3 border-b border-zinc-200/80 dark:border-zinc-800/80">
    <nav aria-label="Breadcrumb" className="flex flex-wrap items-center gap-1 min-w-0">
      {currentFolderId !== null && (
        <Button type="button" variant="secondary" size="sm" onClick={onUpOneLevel} className="me-1">
          <CornerLeftUp className="w-3.5 h-3.5" />
          <span>{t.files.upOneLevel}</span>
        </Button>
      )}
      <motion.button
        type="button"
        dir="ltr"
        whileTap={{ scale: 0.91 }}
        transition={IOS_BOUNCE_SPRING}
        onClick={() => onOpenFolder(null)}
        onDragOver={(e) => onFolderDragOver(e, '__root__')}
        onDragLeave={onClearDropTarget}
        onDrop={(e) => onFolderDrop(e, null)}
        className={crumbClass(currentFolderId === null, dropTargetId === '__root__')}
      >
        /{currentVolume?.name || t.files.rootCrumb}
      </motion.button>
      {breadcrumbs.map((crumb) => (
        <React.Fragment key={crumb.id}>
          <span className="text-zinc-400 text-xs font-mono" aria-hidden="true">
            /
          </span>
          <motion.button
            type="button"
            dir="ltr"
            whileTap={{ scale: 0.91 }}
            transition={IOS_BOUNCE_SPRING}
            onClick={() => onOpenFolder(crumb.id)}
            onDragOver={(e) => onFolderDragOver(e, crumb.id)}
            onDragLeave={onClearDropTarget}
            onDrop={(e) => onFolderDrop(e, crumb.id)}
            className={crumbClass(crumb.id === currentFolderId, dropTargetId === crumb.id)}
          >
            {crumb.name}
          </motion.button>
        </React.Fragment>
      ))}
    </nav>

    <div className="flex flex-wrap items-center gap-2 min-w-0">
      <div className="relative flex-1 sm:w-56 min-w-[160px]">
        <label htmlFor="recursive-file-search" className="sr-only">
          {t.files.searchPlaceholder}
        </label>
        <Search className="w-3.5 h-3.5 text-zinc-400 absolute start-3 top-1/2 -translate-y-1/2 pointer-events-none" />
        <Input
          id="recursive-file-search"
          ref={searchInputRef}
          type="search"
          value={searchQuery}
          onChange={(e) => onSearchChange(e.target.value)}
          placeholder={t.files.searchPlaceholder}
          className="ps-8 pe-8 text-xs h-8"
        />
        {searchQuery && (
          <button
            type="button"
            onClick={onClearSearch}
            aria-label={t.files.clearSearch}
            className="w-8 h-8 absolute end-0 top-1/2 -translate-y-1/2 inline-flex items-center justify-center text-zinc-400 hover:text-zinc-700 dark:hover:text-zinc-200 cursor-pointer"
          >
            <X className="w-3.5 h-3.5" />
          </button>
        )}
      </div>

      <div className="flex flex-wrap items-center gap-1.5 min-w-0">
        <label htmlFor="sort-field-select" className="sr-only">
          {t.files.sortByLabel}
        </label>
        <Select id="sort-field-select" value={sortField} onChange={(e) => onSortFieldChange(e.target.value as SortField)} className="h-8 text-xs shrink-0">
          <option value="name" className="bg-white dark:bg-zinc-900">{t.files.sortName}</option>
          <option value="size" className="bg-white dark:bg-zinc-900">{t.files.sortSize}</option>
          <option value="updatedAt" className="bg-white dark:bg-zinc-900">{t.files.sortTime}</option>
        </Select>
        <Button type="button" variant="outline" size="icon" onClick={onToggleSortOrder} aria-label={sortOrder === 'asc' ? t.files.sortAsc : t.files.sortDesc} title={sortOrder === 'asc' ? t.files.sortAsc : t.files.sortDesc}>
          {sortOrder === 'asc' ? <ArrowUp className="w-4 h-4" /> : <ArrowDown className="w-4 h-4" />}
        </Button>
        <div className="flex items-center gap-1.5">
          <UploadMenu
            t={t}
            onPickFile={onPickFile}
            onPickFolder={onPickFolder}
            onNewText={onNewText}
            onPasteClipboard={onPasteClipboard}
            canPaste={canPaste}
          />
          <Button type="button" variant="outline" size="icon" onClick={onOpenNewFolder} aria-label={t.files.newFolderBtn} title={t.files.newFolderBtn}>
            <FolderPlus className="w-4 h-4" />
          </Button>
        </div>
        <label htmlFor="page-size-select" className="sr-only">
          {t.files.pageSize}
        </label>
        <Select id="page-size-select" value={String(pageSize)} onChange={(e) => onPageSizeChange(Number(e.target.value))} className="h-8 text-xs" title={t.files.pageSize}>
          {PAGE_SIZE_OPTIONS.map((n) => (
            <option key={n} value={n} className="bg-white dark:bg-zinc-900">
              {t.files.pageSizeOption.replace('{n}', formatNumber(n, locale))}
            </option>
          ))}
        </Select>
        <div className="inline-flex items-center p-0.5 rounded-lg bg-zinc-100 dark:bg-zinc-800/80">
          {(['list', 'grid'] as const).map((mode) => {
            const active = viewMode === mode;
            return (
              <motion.button
                key={mode}
                type="button"
                whileTap={{ scale: 0.86 }}
                transition={IOS_BOUNCE_SPRING}
                onClick={() => onViewModeChange(mode)}
                aria-label={mode === 'list' ? t.a11y.listView : t.a11y.gridView}
                title={mode === 'list' ? t.a11y.listView : t.a11y.gridView}
                className={`w-7 h-7 rounded-md inline-flex items-center justify-center transition-colors cursor-pointer ${
                  active ? 'bg-white dark:bg-zinc-900 text-zinc-950 dark:text-white shadow-2xs' : 'text-zinc-500 hover:text-zinc-900 dark:hover:text-white'
                }`}
              >
                {mode === 'list' ? <List className="w-3.5 h-3.5" /> : <LayoutGrid className="w-3.5 h-3.5" />}
              </motion.button>
            );
          })}
        </div>
      </div>
    </div>
  </div>
);

interface SelectionBatchBarProps {
  t: Translations;
  locale: Locale;
  count: number;
  onBatchMove: () => void;
  onBatchDelete: () => void;
  onClearSelection: () => void;
}

export const SelectionBatchBar: React.FC<SelectionBatchBarProps> = ({
  t,
  locale,
  count,
  onBatchMove,
  onBatchDelete,
  onClearSelection,
}) => (
  <div className="flex flex-wrap items-center justify-between gap-3 px-4 py-2.5 bg-blue-500/10 border-b border-blue-500/20">
    <span className="text-xs font-medium text-blue-700 dark:text-blue-300 tabular-nums">
      {formatPlural(count, t.plurals.selectedItems, locale)}
    </span>
    <div className="flex flex-wrap items-center gap-2">
      <Button type="button" variant="outline" size="sm" onClick={onBatchMove}>{t.files.batchMoveBtn}</Button>
      <Button type="button" variant="destructive" size="sm" onClick={onBatchDelete}>{t.files.batchDeleteBtn}</Button>
      <Button type="button" variant="ghost" size="sm" onClick={onClearSelection}>{t.files.clearSelectionBtn}</Button>
    </div>
  </div>
);
