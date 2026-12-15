import React, { useEffect, type DragEvent, type KeyboardEvent, type RefObject } from 'react';
import { AlertTriangle, ChevronLeft, ChevronRight, HardDrive } from 'lucide-react';
import { motion, type MotionStyle } from 'motion/react';
import { useVirtualWindow } from '../../hooks/useVirtualWindow';
import type { ConnectionStatus, FileItem, Locale } from '../../types';
import { interpolate, type Translations } from '../../utils/i18n';
import { Button } from '../ui';
import { FileCard, FileRow } from './FileItemViews';

const VIRTUAL_THRESHOLD = 40;
const LIST_ROW_HEIGHT = 56;
const GRID_ROW_HEIGHT = 252;

function resolveGridColumns(viewportWidth: number): number {
  const width = viewportWidth > 0 ? viewportWidth : typeof window !== 'undefined' ? window.innerWidth : 1024;
  if (width >= 1024) return 3;
  if (width >= 640) return 2;
  return 1;
}

interface FilesContentProps {
  t: Translations;
  locale: Locale;
  connectionStatus: ConnectionStatus;
  loading?: boolean;
  totalFilesCount: number;
  visibleCount: number;
  pageItems: FileItem[];
  viewMode: 'list' | 'grid';
  listRef: RefObject<HTMLDivElement | null>;
  springStyle: MotionStyle;
  onListKeyDown: (e: KeyboardEvent) => void;
  ariaKeyShortcuts: string;
  selectedIds: Set<string>;
  cursorId: string | null;
  dropTargetId: string | null;
  allPageSelected: boolean;
  somePageSelected: boolean;
  directorySizes: Map<string, number>;
  pathById: Map<string, string>;
  searchTerm: string;
  showFullPath: boolean;
  canDownload: boolean;
  safePage: number;
  totalPages: number;
  onToggleSelectPage: () => void;
  onToggleSelectOne: (id: string) => void;
  onCursor: (id: string) => void;
  onNameAction: (item: FileItem) => void;
  onPreview: (item: FileItem) => void;
  onDownload: (item: FileItem) => void;
  onEdit: (item: FileItem) => void;
  onDelete: (id: string) => void;
  onDragStart: (e: DragEvent, item: FileItem) => void;
  onFolderDragOver: (e: DragEvent, folderId: string) => void;
  onFolderDragLeave: () => void;
  onFolderDrop: (e: DragEvent, folderId: string | null) => void;
  onPrevPage: () => void;
  onNextPage: () => void;
}

export const FilesContent: React.FC<FilesContentProps> = (p) => {
  const { t, locale, pageItems, selectedIds, directorySizes, pathById } = p;
  const isGrid = p.viewMode === 'grid';

  const virtual = useVirtualWindow({
    itemCount: pageItems.length,
    rowHeight: isGrid ? GRID_ROW_HEIGHT : LIST_ROW_HEIGHT,
    columns: isGrid ? resolveGridColumns : 1,
    overscan: isGrid ? 4 : 8,
    threshold: VIRTUAL_THRESHOLD,
    externalRef: p.listRef,
    resetKey: `${p.viewMode}-${p.connectionStatus}-${p.visibleCount > 0 ? 1 : 0}`,
  });

  const visibleSlice = virtual.isVirtualized
    ? pageItems.slice(virtual.startIndex, virtual.endIndex)
    : pageItems;
  const needsScrollContainer = pageItems.length >= VIRTUAL_THRESHOLD;
  const showRowCv = !virtual.isVirtualized && pageItems.length > 120;

  const { isVirtualized, startIndex, endIndex, scrollToIndex } = virtual;
  useEffect(() => {
    if (!isVirtualized || !p.cursorId) return;
    const idx = pageItems.findIndex((item) => item.id === p.cursorId);
    if (idx >= 0 && (idx < startIndex || idx >= endIndex)) {
      scrollToIndex(idx);
    }
  }, [isVirtualized, p.cursorId, pageItems, startIndex, endIndex, scrollToIndex]);

  return (
    <>
      {p.connectionStatus === 'invalid_credentials' ? (
        <div className="p-12 text-center space-y-2">
          <AlertTriangle className="w-7 h-7 text-red-500 mx-auto" />
          <h3 className="text-sm font-semibold text-zinc-900 dark:text-zinc-100">{t.files.connErrorEmptyTitle}</h3>
          <p className="text-xs text-zinc-500 dark:text-zinc-400 max-w-md mx-auto">{t.files.connErrorEmptyDesc}</p>
        </div>
      ) : p.loading && p.totalFilesCount === 0 ? (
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
      ) : p.visibleCount === 0 ? (
        <div className="p-12 text-center space-y-2">
          <HardDrive className="w-8 h-8 text-zinc-400 mx-auto" />
          <h3 className="text-sm font-semibold text-zinc-900 dark:text-zinc-100">
            {p.searchTerm.trim() ? t.files.emptySearchTitle : t.files.emptyDirTitle}
          </h3>
        </div>
      ) : p.viewMode === 'grid' ? (
        <div
          ref={p.listRef}
          tabIndex={0}
          onKeyDown={p.onListKeyDown}
          aria-keyshortcuts={p.ariaKeyShortcuts}
          aria-label={t.files.colName}
          data-virtualized={virtual.isVirtualized ? 'true' : 'false'}
          className={`${needsScrollContainer ? 'max-h-[70vh] overflow-y-auto ' : ''}md:max-h-none md:flex-1 md:min-h-0 md:overflow-y-auto md:overscroll-y-contain custom-scrollbar outline-none focus-visible:ring-2 focus-visible:ring-blue-500/40 rounded-lg`}
        >
          <motion.div style={virtual.isVirtualized ? undefined : p.springStyle}>
            {virtual.topSpacerHeight > 0 && <div aria-hidden="true" style={{ height: virtual.topSpacerHeight }} />}
            <div className={`${virtual.isVirtualized ? '' : 'stagger '}p-4 grid grid-cols-1 sm:grid-cols-2 lg:grid-cols-3 gap-4`}>
              {visibleSlice.map((item) => (
                <FileCard
                  key={item.id}
                  item={item}
                  t={t}
                  locale={locale}
                  isSelected={selectedIds.has(item.id)}
                  isCursor={p.cursorId === item.id}
                  isDropTarget={p.dropTargetId === item.id}
                  displaySize={item.isDir ? (directorySizes.get(item.id) ?? 0) : item.size}
                  searchTerm={p.searchTerm}
                  canDownload={p.canDownload}
                  selectLabel={interpolate(t.a11y.selectItem, { name: item.name }, locale)}
                  onToggleSelect={p.onToggleSelectOne}
                  onCursor={p.onCursor}
                  onNameAction={p.onNameAction}
                  onPreview={p.onPreview}
                  onDownload={p.onDownload}
                  onEdit={p.onEdit}
                  onDelete={p.onDelete}
                  onDragStart={p.onDragStart}
                  onFolderDragOver={p.onFolderDragOver}
                  onFolderDragLeave={p.onFolderDragLeave}
                  onFolderDrop={p.onFolderDrop}
                />
              ))}
            </div>
            {virtual.bottomSpacerHeight > 0 && <div aria-hidden="true" style={{ height: virtual.bottomSpacerHeight }} />}
          </motion.div>
        </div>
      ) : (
        <div
          ref={p.listRef}
          tabIndex={0}
          onKeyDown={p.onListKeyDown}
          aria-keyshortcuts={p.ariaKeyShortcuts}
          aria-label={t.files.colName}
          data-virtualized={virtual.isVirtualized ? 'true' : 'false'}
          className={`${needsScrollContainer ? 'max-h-[70vh] overflow-y-auto ' : ''}md:max-h-none md:flex-1 md:min-h-0 md:overflow-y-auto md:overscroll-y-contain custom-scrollbar outline-none focus-visible:ring-2 focus-visible:ring-blue-500/40 rounded-lg`}
        >
          <div className="sticky top-0 z-10 hidden md:grid md:grid-cols-12 items-center px-4 py-2.5 bg-zinc-50 dark:bg-zinc-900 border-b border-zinc-200/80 dark:border-zinc-800/80 text-xs font-medium text-zinc-500 dark:text-zinc-400">
            <div className="col-span-5 flex items-center gap-3">
              <label className="w-6 h-6 inline-flex items-center justify-center cursor-pointer">
                <input
                  type="checkbox"
                  aria-label={t.a11y.selectAllPage}
                  checked={p.allPageSelected}
                  ref={(el) => {
                    if (el) el.indeterminate = p.somePageSelected && !p.allPageSelected;
                  }}
                  onChange={p.onToggleSelectPage}
                  className="w-4 h-4 rounded border-zinc-300 text-blue-600 focus:ring-blue-500 cursor-pointer"
                />
              </label>
              <span>{t.files.colName}</span>
            </div>
            <div className="col-span-2 text-end pe-4">{t.files.colSize}</div>
            <div className="col-span-2 text-end pe-4">{t.files.colUpdated}</div>
            <div className="col-span-3 text-end">{t.files.colActions}</div>
          </div>
          <motion.div style={virtual.isVirtualized ? undefined : p.springStyle} className={virtual.isVirtualized ? undefined : 'stagger'}>
            {virtual.topSpacerHeight > 0 && <div aria-hidden="true" style={{ height: virtual.topSpacerHeight }} />}
            {visibleSlice.map((item) => (
              <FileRow
                key={item.id}
                item={item}
                t={t}
                locale={locale}
                isSelected={selectedIds.has(item.id)}
                isCursor={p.cursorId === item.id}
                isDropTarget={p.dropTargetId === item.id}
                showRowCv={showRowCv}
                displaySize={item.isDir ? (directorySizes.get(item.id) ?? 0) : item.size}
                fullPath={pathById.get(item.id)}
                showFullPath={p.showFullPath}
                searchTerm={p.searchTerm}
                canDownload={p.canDownload}
                selectLabel={interpolate(t.a11y.selectItem, { name: item.name }, locale)}
                onToggleSelect={p.onToggleSelectOne}
                onCursor={p.onCursor}
                onNameAction={p.onNameAction}
                onPreview={p.onPreview}
                onDownload={p.onDownload}
                onEdit={p.onEdit}
                onDelete={p.onDelete}
                onDragStart={p.onDragStart}
                onFolderDragOver={p.onFolderDragOver}
                onFolderDragLeave={p.onFolderDragLeave}
                onFolderDrop={p.onFolderDrop}
              />
            ))}
            {virtual.bottomSpacerHeight > 0 && <div aria-hidden="true" style={{ height: virtual.bottomSpacerHeight }} />}
          </motion.div>
        </div>
      )}

      <div className="shrink-0 px-4 py-3 bg-zinc-50/70 dark:bg-zinc-900/40 border-t border-zinc-200/80 dark:border-zinc-800/80 flex flex-col sm:flex-row sm:items-center sm:justify-end gap-3">
        <div className="flex items-center justify-between sm:justify-end gap-3 shrink-0">
          <span className="text-xs tabular-nums text-zinc-500 dark:text-zinc-400">
            {interpolate(t.files.pageInfo, { page: p.safePage, total: p.totalPages, count: p.visibleCount }, locale)}
          </span>
          <div className="flex items-center gap-1.5">
            <Button type="button" variant="outline" size="sm" disabled={p.safePage <= 1} onClick={p.onPrevPage}>
              <ChevronLeft className="w-3.5 h-3.5" />
              <span>{t.files.pagePrev}</span>
            </Button>
            <Button type="button" variant="outline" size="sm" disabled={p.safePage >= p.totalPages} onClick={p.onNextPage}>
              <span>{t.files.pageNext}</span>
              <ChevronRight className="w-3.5 h-3.5" />
            </Button>
          </div>
        </div>
      </div>
    </>
  );
};
