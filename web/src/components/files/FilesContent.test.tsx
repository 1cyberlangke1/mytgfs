// @vitest-environment jsdom
import { createRef } from 'react';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render } from '@testing-library/react';
import type { FileItem } from '../../types';
import { DICTIONARY } from '../../utils/i18n';
import { FilesContent } from './FilesContent';

function makeItems(count: number): FileItem[] {
  return Array.from({ length: count }, (_, i) => ({
    id: `item-${i}`,
    volumeId: 'demo',
    parentId: null,
    name: `file-${String(i).padStart(4, '0')}.txt`,
    isDir: false,
    size: 1024 + i,
    updatedAt: '2026-01-01T00:00:00Z',
    category: 'document',
  }));
}

function renderFilesContent(
  items: FileItem[],
  viewMode: 'list' | 'grid' = 'list',
  cursorId: string | null = null
) {
  const listRef = createRef<HTMLDivElement | null>();
  const result = render(
    <FilesContent
      t={DICTIONARY.en!}
      locale="en"
      connectionStatus="connected"
      loading={false}
      totalFilesCount={items.length}
      visibleCount={items.length}
      pageItems={items}
      viewMode={viewMode}
      listRef={listRef}
      springStyle={{}}
      onListKeyDown={vi.fn()}
      ariaKeyShortcuts="ArrowDown ArrowUp"
      selectedIds={new Set()}
      cursorId={cursorId}
      dropTargetId={null}
      allPageSelected={false}
      somePageSelected={false}
      directorySizes={new Map()}
      pathById={new Map()}
      searchTerm=""
      showFullPath={false}
      canDownload
      safePage={1}
      totalPages={1}
      onToggleSelectPage={vi.fn()}
      onToggleSelectOne={vi.fn()}
      onCursor={vi.fn()}
      onNameAction={vi.fn()}
      onPreview={vi.fn()}
      onDownload={vi.fn()}
      onEdit={vi.fn()}
      onDelete={vi.fn()}
      onDragStart={vi.fn()}
      onFolderDragOver={vi.fn()}
      onFolderDragLeave={vi.fn()}
      onFolderDrop={vi.fn()}
      onPrevPage={vi.fn()}
      onNextPage={vi.fn()}
    />
  );
  return { ...result, listRef };
}

afterEach(() => {
  vi.restoreAllMocks();
  cleanup();
});

describe('FilesContent viewport virtualization', () => {
  it('bounds rendered DOM items for 5,000 items in list view with mocked 600px viewport and updates on scroll', () => {
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(600);
    const items = makeItems(5000);
    const { listRef } = renderFilesContent(items, 'list');

    const viewport = listRef.current!;
    expect(viewport.getAttribute('data-virtualized')).toBe('true');

    const initialRows = document.querySelectorAll('[data-file-id]');
    expect(initialRows.length).toBeGreaterThan(0);
    expect(initialRows.length).toBeLessThan(80);
    expect(initialRows[0]?.getAttribute('data-file-id')).toBe('item-0');

    // Scroll down to around item 1000 (1000 * 56px = 56000px)
    viewport.scrollTop = 56000;
    fireEvent.scroll(viewport);

    const scrolledRows = document.querySelectorAll('[data-file-id]');
    expect(scrolledRows.length).toBeGreaterThan(0);
    expect(scrolledRows.length).toBeLessThan(80);
    const ids = Array.from(scrolledRows).map((el) => el.getAttribute('data-file-id'));
    expect(ids).toContain('item-1000');
    expect(ids).not.toContain('item-0');
    console.log(`[virtualization list 5000] initial=${initialRows.length} scrolled=${scrolledRows.length}`);
  });

  it('bounds rendered DOM items for 5,000 items in grid view with mocked 600x1200 viewport', () => {
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(600);
    vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(1200);
    const items = makeItems(5000);
    const { listRef } = renderFilesContent(items, 'grid');

    const viewport = listRef.current!;
    expect(viewport.getAttribute('data-virtualized')).toBe('true');

    const cards = document.querySelectorAll('[data-file-id]');
    expect(cards.length).toBeGreaterThan(0);
    expect(cards.length).toBeLessThan(80);

    // Scroll down to row 200 (200 * 252px = 50400px -> item-600 in 3-column grid)
    viewport.scrollTop = 50400;
    fireEvent.scroll(viewport);

    const scrolledCards = document.querySelectorAll('[data-file-id]');
    expect(scrolledCards.length).toBeGreaterThan(0);
    expect(scrolledCards.length).toBeLessThan(80);
    const ids = Array.from(scrolledCards).map((el) => el.getAttribute('data-file-id'));
    expect(ids).toContain('item-600');
    expect(ids).not.toContain('item-0');
    console.log(`[virtualization grid 5000] initial=${cards.length} scrolled=${scrolledCards.length}`);
  });

  it('falls back to full list rendering when container clientHeight is 0 (unmocked jsdom)', () => {
    const items = makeItems(60);
    const { listRef } = renderFilesContent(items, 'list');

    expect(listRef.current?.getAttribute('data-virtualized')).toBe('false');
    expect(document.querySelectorAll('[data-file-id]').length).toBe(60);
  });

  it('scrolls viewport to keep keyboard cursor item rendered when cursor jumps out of window', () => {
    vi.spyOn(HTMLElement.prototype, 'clientHeight', 'get').mockReturnValue(600);
    const items = makeItems(5000);
    renderFilesContent(items, 'list', 'item-500');

    const rows = Array.from(document.querySelectorAll('[data-file-id]'));
    expect(rows.length).toBeLessThan(80);
    expect(rows.map((el) => el.getAttribute('data-file-id'))).toContain('item-500');
  });
});
