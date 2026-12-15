import React from 'react';
import { Download, Eye, Pencil, Trash2 } from 'lucide-react';
import type { FileItem, Locale } from '../../types';
import { formatBytes } from '../../utils/fsLogic';
import { formatDateTime, type Translations } from '../../utils/i18n';
import { PlainButton } from '../ui';
import { FileThumb, RichFileTypeEmblem } from '../VisualAssets';

/** 搜索命中高亮：把命中的子串包进 mark，其余原文直出。 */
function highlightText(text: string, searchTerm: string): React.ReactNode {
  const needle = searchTerm.trim().toLowerCase();
  if (!needle) return <>{text}</>;
  const lower = text.toLowerCase();
  const out: React.ReactNode[] = [];
  let from = 0;
  for (;;) {
    const at = lower.indexOf(needle, from);
    if (at < 0) {
      if (from < text.length) out.push(text.slice(from));
      break;
    }
    if (at > from) out.push(text.slice(from, at));
    out.push(
      <mark className="hit" key={at}>
        {text.slice(at, at + needle.length)}
      </mark>
    );
    from = at + needle.length;
  }
  return <>{out}</>;
}

function categoryVisual(item: FileItem, size: 'sm' | 'lg') {
  return item.category === 'image' || item.category === 'video' ? (
    <FileThumb name={item.name} category={item.category} thumbnailUrl={item.thumbnailUrl} size={size === 'lg' ? 'lg' : undefined} />
  ) : (
    <RichFileTypeEmblem category={item.category} size={size} />
  );
}

function categoryLabelText(t: Translations, item: FileItem): string {
  return item.isDir ? t.files.dirBadge : t.categories[item.category] || item.category;
}

interface FileRowHandlers {
  onToggleSelect: (id: string) => void;
  onCursor: (id: string) => void;
  onNameAction: (item: FileItem) => void;
  onPreview: (item: FileItem) => void;
  onDownload: (item: FileItem) => void;
  onEdit: (item: FileItem) => void;
  onDelete: (id: string) => void;
  onDragStart: (e: React.DragEvent, item: FileItem) => void;
  onFolderDragOver: (e: React.DragEvent, folderId: string) => void;
  onFolderDragLeave: () => void;
  onFolderDrop: (e: React.DragEvent, folderId: string | null) => void;
}

interface RowActionsProps {
  item: FileItem;
  t: Translations;
  canDownload: boolean;
  withTitle: boolean;
  onPreview: (item: FileItem) => void;
  onDownload: (item: FileItem) => void;
  onEdit: (item: FileItem) => void;
  onDelete: (id: string) => void;
}

/**
 * 行内图标按钮组：高频渲染，故意用 PlainButton 而非带弹簧的 Button，
 * 避免每行挂数个 useSpring 实例。aria-label/title/回调与旧 Button 版一致。
 */
function RowActions({ item, t, canDownload, withTitle, onPreview, onDownload, onEdit, onDelete }: RowActionsProps) {
  const title = (text: string) => (withTitle ? text : undefined);
  return (
    <>
      {!item.isDir && (
        <>
          <PlainButton type="button" onClick={() => onPreview(item)} aria-label={`${t.files.actionPreview} ${item.name}`} title={title(t.files.actionPreview)}>
            <Eye className="w-3.5 h-3.5" />
          </PlainButton>
          {canDownload && (
            <PlainButton type="button" onClick={() => onDownload(item)} aria-label={`${t.files.actionDownload} ${item.name}`} title={title(t.files.actionDownload)}>
              <Download className="w-3.5 h-3.5" />
            </PlainButton>
          )}
        </>
      )}
      <PlainButton type="button" onClick={() => onEdit(item)} aria-label={`${t.files.actionRenameMove} ${item.name}`} title={title(t.files.actionRenameMove)}>
        <Pencil className="w-3.5 h-3.5" />
      </PlainButton>
      <PlainButton type="button" onClick={() => onDelete(item.id)} aria-label={`${t.files.actionDelete} ${item.name}`} title={title(t.files.actionDelete)} className="hover:text-red-600 dark:hover:text-red-400">
        <Trash2 className="w-3.5 h-3.5" />
      </PlainButton>
    </>
  );
}

interface FileRowProps extends FileRowHandlers {
  item: FileItem;
  t: Translations;
  locale: Locale;
  isSelected: boolean;
  isCursor: boolean;
  isDropTarget: boolean;
  showRowCv: boolean;
  displaySize: number;
  fullPath: string | undefined;
  showFullPath: boolean;
  searchTerm: string;
  canDownload: boolean;
  selectLabel: string;
}

/** 列表行：memo 隔离使游标/选中等局部状态变化不重渲染整页兄弟行。 */
export const FileRow = React.memo(function FileRow(p: FileRowProps) {
  const { item, t, locale } = p;
  return (
    <div
      data-file-id={item.id}
      draggable
      onDragStart={(e) => p.onDragStart(e, item)}
      onDragOver={item.isDir ? (e) => p.onFolderDragOver(e, item.id) : undefined}
      onDragLeave={item.isDir ? () => p.onFolderDragLeave() : undefined}
      onDrop={item.isDir ? (e) => p.onFolderDrop(e, item.id) : undefined}
      onMouseDown={() => p.onCursor(item.id)}
      className={`[contain:layout_style_paint] border-b border-zinc-200/70 dark:border-zinc-800/70 p-3 md:px-4 md:py-0 md:h-14 flex flex-col md:grid md:grid-cols-12 md:items-center gap-2.5 transition-colors ${
        p.isSelected ? 'bg-blue-500/[0.06] dark:bg-blue-500/[0.09]' : 'hover:bg-zinc-50/80 dark:hover:bg-white/[0.02]'
      } ${item.isDir && p.isDropTarget ? 'drop-target' : ''} ${
        p.isCursor ? 'ring-2 ring-inset ring-[#007AFF]/70 dark:ring-[#0A84FF]/70' : ''
      } ${p.showRowCv ? 'row-cv' : ''}`}
    >
      <div className="md:col-span-5 flex items-center gap-3 min-w-0">
        <label className="w-6 h-6 inline-flex items-center justify-center shrink-0 cursor-pointer">
          <input
            type="checkbox"
            aria-label={p.selectLabel}
            checked={p.isSelected}
            onChange={() => p.onToggleSelect(item.id)}
            className="w-4 h-4 rounded border-zinc-300 text-blue-600 focus:ring-blue-500 cursor-pointer"
          />
        </label>
        {categoryVisual(item, 'sm')}
        <div className="min-w-0 flex-1">
          <button
            type="button"
            dir="ltr"
            onClick={() => p.onNameAction(item)}
            className="text-start text-sm font-medium text-zinc-900 dark:text-zinc-100 hover:text-blue-600 dark:hover:text-blue-400 truncate block w-full cursor-pointer"
          >
            {highlightText(item.name, p.searchTerm)}
          </button>
          <div className="flex flex-wrap items-center gap-1.5 text-xs tabular-nums text-zinc-500 dark:text-zinc-400 mt-0.5">
            <span>{categoryLabelText(t, item)}</span>
            {p.showFullPath && (
              <>
                <span aria-hidden="true">·</span>
                <span dir="ltr" className="truncate max-w-[180px] font-mono">{p.fullPath}</span>
              </>
            )}
            <span className="md:hidden" aria-hidden="true">·</span>
            <span dir="ltr" className="md:hidden">{formatBytes(p.displaySize, 2, locale)}</span>
            <span className="md:hidden" aria-hidden="true">·</span>
            <span className="md:hidden">{formatDateTime(item.updatedAt, locale)}</span>
          </div>
        </div>
      </div>
      <div dir="ltr" className="hidden md:block md:col-span-2 text-end pe-4 font-mono tabular-nums text-xs text-zinc-700 dark:text-zinc-300">
        {formatBytes(p.displaySize, 2, locale)}
      </div>
      <div className="hidden md:block md:col-span-2 text-end pe-4 font-mono tabular-nums text-xs text-zinc-500 dark:text-zinc-400">
        {formatDateTime(item.updatedAt, locale)}
      </div>
      <div className="md:col-span-3 flex items-center justify-end gap-1">
        <RowActions item={item} t={t} canDownload={p.canDownload} withTitle onPreview={p.onPreview} onDownload={p.onDownload} onEdit={p.onEdit} onDelete={p.onDelete} />
      </div>
    </div>
  );
});

interface FileCardProps extends FileRowHandlers {
  item: FileItem;
  t: Translations;
  locale: Locale;
  isSelected: boolean;
  isCursor: boolean;
  isDropTarget: boolean;
  displaySize: number;
  searchTerm: string;
  canDownload: boolean;
  selectLabel: string;
}

/** 网格卡：与 FileRow 同为 memo 子组件，行内按钮同用 PlainButton。 */
export const FileCard = React.memo(function FileCard(p: FileCardProps) {
  const { item, t, locale } = p;
  return (
    <div
      data-file-id={item.id}
      draggable
      onDragStart={(e) => p.onDragStart(e, item)}
      onDragOver={item.isDir ? (e) => p.onFolderDragOver(e, item.id) : undefined}
      onDragLeave={item.isDir ? () => p.onFolderDragLeave() : undefined}
      onDrop={item.isDir ? (e) => p.onFolderDrop(e, item.id) : undefined}
      onMouseDown={() => p.onCursor(item.id)}
      className={`[contain:layout_style_paint] rounded-xl border border-zinc-200/80 dark:border-zinc-800/80 bg-zinc-50/40 dark:bg-zinc-900/40 overflow-hidden flex flex-col justify-between transition-colors duration-150 hover:border-zinc-300 dark:hover:border-zinc-700 ${
        p.isSelected ? 'ring-2 ring-blue-500' : ''
      } ${item.isDir && p.isDropTarget ? 'drop-target' : ''} ${
        p.isCursor ? 'ring-2 ring-[#007AFF]/70 dark:ring-[#0A84FF]/70' : ''
      }`}
    >
      <div>
        <div
          onClick={() => p.onNameAction(item)}
          className="relative h-32 bg-zinc-900/5 dark:bg-black/40 flex items-center justify-center overflow-hidden border-b border-zinc-200/60 dark:border-zinc-800/60 cursor-pointer"
        >
          {categoryVisual(item, 'lg')}
          <label
            onClick={(e) => e.stopPropagation()}
            className="absolute top-2 start-2 w-8 h-8 inline-flex items-center justify-center cursor-pointer"
          >
            <input
              type="checkbox"
              aria-label={p.selectLabel}
              checked={p.isSelected}
              onChange={() => p.onToggleSelect(item.id)}
              className="w-4 h-4 rounded border-zinc-300 text-blue-600 focus:ring-blue-500 cursor-pointer"
            />
          </label>
        </div>
        <div className="p-3.5">
          <button
            type="button"
            dir="ltr"
            onClick={() => p.onNameAction(item)}
            className="text-start text-sm font-medium text-zinc-900 dark:text-zinc-100 hover:text-blue-600 dark:hover:text-blue-400 truncate block w-full cursor-pointer"
          >
            {highlightText(item.name, p.searchTerm)}
          </button>
          <div className="flex items-center gap-1.5 text-xs tabular-nums text-zinc-500 dark:text-zinc-400 mt-1">
            <span>{categoryLabelText(t, item)}</span>
            <span aria-hidden="true">·</span>
            <span dir="ltr">{formatBytes(p.displaySize, 2, locale)}</span>
          </div>
        </div>
      </div>
      <div className="px-3 pb-3 flex items-center justify-end gap-1">
        <RowActions item={item} t={t} canDownload={p.canDownload} withTitle onPreview={p.onPreview} onDownload={p.onDownload} onEdit={p.onEdit} onDelete={p.onDelete} />
      </div>
    </div>
  );
});
