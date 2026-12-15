import { useCallback, useEffect, useLayoutEffect, useRef, useState, type RefObject } from 'react';

export interface UseVirtualWindowOptions {
  /** Total number of items to virtualize. */
  itemCount: number;
  /** Estimated height of one row in pixels (for grid view, one row including vertical gap). */
  rowHeight: number;
  /** Number of items per row (1 for list view, or a resolver from viewport width for grids). Defaults to 1. */
  columns?: number | ((viewportWidth: number) => number);
  /** Extra rows rendered above and below the visible viewport. Defaults to 4. */
  overscan?: number;
  /** Minimum item count required before virtualization activates. Defaults to 40. */
  threshold?: number;
  /** Optional external ref to attach as the scroll viewport container. */
  externalRef?: RefObject<HTMLDivElement | null>;
  /** Key whose change re-binds scroll/resize observers (e.g. switching between list and grid). */
  resetKey?: string | number;
}

export interface VirtualWindowResult {
  containerRef: RefObject<HTMLDivElement | null>;
  startIndex: number;
  endIndex: number;
  topSpacerHeight: number;
  bottomSpacerHeight: number;
  totalHeight: number;
  isVirtualized: boolean;
  scrollToIndex: (index: number) => void;
}

interface ViewportMetrics {
  firstRow: number;
  height: number;
  width: number;
  measured: boolean;
}

const INITIAL_ESTIMATE_ROWS = 12;

/**
 * Lightweight, zero-dependency viewport virtualization hook for list and grid layouts.
 * Before the first layout measurement, large lists render a bounded initial window to avoid
 * mounting thousands of nodes on first paint. Once measured, if container height is 0
 * (such as jsdom test environments without mocked layout metrics), it falls back to
 * rendering the full item list.
 */
export function useVirtualWindow(options: UseVirtualWindowOptions): VirtualWindowResult {
  const {
    itemCount,
    rowHeight,
    columns = 1,
    overscan = 4,
    threshold = 40,
    externalRef,
    resetKey,
  } = options;

  const internalRef = useRef<HTMLDivElement | null>(null);
  const containerRef = externalRef ?? internalRef;

  const safeRowHeight = Math.max(1, rowHeight);
  // 按块步进量化起始行：每滚过 4 行（或 overscan 的一半）才切换一次窗口，避免每滚 56px 就重渲染整表
  const rowStep = Math.max(1, Math.min(4, Math.floor(overscan / 2)));
  const quantizeRow = useCallback(
    (scrollTop: number) => Math.floor(Math.floor(scrollTop / safeRowHeight) / rowStep) * rowStep,
    [safeRowHeight, rowStep]
  );

  const [metrics, setMetrics] = useState<ViewportMetrics>({
    firstRow: 0,
    height: 0,
    width: 0,
    measured: false,
  });

  const measure = useCallback(() => {
    const el = containerRef.current;
    if (!el) return;
    const nextHeight = el.clientHeight;
    const nextWidth = el.clientWidth;
    const nextFirstRow = quantizeRow(el.scrollTop);
    setMetrics((prev) =>
      prev.measured &&
      prev.height === nextHeight &&
      prev.width === nextWidth &&
      prev.firstRow === nextFirstRow
        ? prev
        : { firstRow: nextFirstRow, height: nextHeight, width: nextWidth, measured: true }
    );
  }, [containerRef, quantizeRow]);

  useLayoutEffect(() => {
    measure();
  }, [measure, itemCount, resetKey]);

  useEffect(() => {
    const el = containerRef.current;
    if (!el) return;

    const onScroll = () => {
      const nextFirstRow = quantizeRow(el.scrollTop);
      setMetrics((prev) =>
        prev.measured && prev.firstRow === nextFirstRow
          ? prev
          : { ...prev, firstRow: nextFirstRow, measured: true }
      );
    };

    el.addEventListener('scroll', onScroll, { passive: true });
    window.addEventListener('resize', measure, { passive: true });

    let observer: ResizeObserver | null = null;
    if (typeof ResizeObserver !== 'undefined') {
      observer = new ResizeObserver(measure);
      observer.observe(el);
    }

    return () => {
      el.removeEventListener('scroll', onScroll);
      window.removeEventListener('resize', measure);
      observer?.disconnect();
    };
  }, [containerRef, measure, itemCount, resetKey, safeRowHeight]);

  const resolvedCols = typeof columns === 'function' ? columns(metrics.width) : columns;
  const safeCols = Math.max(1, Math.floor(resolvedCols));
  const totalRows = Math.ceil(itemCount / safeCols);
  const totalHeight = totalRows * safeRowHeight;
  const aboveThreshold = itemCount >= threshold;
  const isVirtualized = aboveThreshold && (!metrics.measured || metrics.height > 0);

  let startIndex = 0;
  let endIndex = itemCount;
  let topSpacerHeight = 0;
  let bottomSpacerHeight = 0;

  if (isVirtualized) {
    if (!metrics.measured) {
      const endRow = Math.min(totalRows, INITIAL_ESTIMATE_ROWS + overscan);
      startIndex = 0;
      endIndex = Math.min(itemCount, endRow * safeCols);
      topSpacerHeight = 0;
      bottomSpacerHeight = Math.max(0, (totalRows - endRow) * safeRowHeight);
    } else {
      const firstVisibleRow = metrics.firstRow;
      const visibleRowCount = Math.ceil(metrics.height / safeRowHeight);
      const startRow = Math.max(0, firstVisibleRow - overscan);
      const endRow = Math.min(totalRows, firstVisibleRow + visibleRowCount + overscan);
      startIndex = startRow * safeCols;
      endIndex = Math.min(itemCount, endRow * safeCols);
      topSpacerHeight = startRow * safeRowHeight;
      bottomSpacerHeight = Math.max(0, (totalRows - endRow) * safeRowHeight);
    }
  }

  const scrollToIndex = useCallback(
    (index: number) => {
      const el = containerRef.current;
      if (!el || itemCount <= 0) return;
      const clamped = Math.max(0, Math.min(itemCount - 1, index));
      const row = Math.floor(clamped / safeCols);
      const itemTop = row * safeRowHeight;
      const itemBottom = itemTop + safeRowHeight;
      const viewHeight = el.clientHeight;
      if (viewHeight <= 0) return;

      let nextScrollTop = el.scrollTop;
      if (itemTop < nextScrollTop) {
        nextScrollTop = itemTop;
      } else if (itemBottom > nextScrollTop + viewHeight) {
        nextScrollTop = Math.max(0, itemBottom - viewHeight);
      } else {
        return;
      }

      el.scrollTop = nextScrollTop;
      const nextFirstRow = quantizeRow(nextScrollTop);
      setMetrics((prev) =>
        prev.measured && prev.firstRow === nextFirstRow
          ? prev
          : { ...prev, firstRow: nextFirstRow, measured: true }
      );
    },
    [containerRef, itemCount, safeCols, safeRowHeight, quantizeRow]
  );

  return {
    containerRef,
    startIndex,
    endIndex,
    topSpacerHeight,
    bottomSpacerHeight,
    totalHeight,
    isVirtualized,
    scrollToIndex,
  };
}
