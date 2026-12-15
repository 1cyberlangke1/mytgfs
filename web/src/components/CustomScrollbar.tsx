import React, { useCallback, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { cn } from './ui';

/**
 * useScrollbar 是一套滚动条度量与拖拽逻辑，窗口滚动与局部滚动容器共用。
 *
 * 输入：getScroll 取当前滚动目标的 {scrollHeight, clientHeight, scrollTop}；scrollTo 把目标位置写回去；
 *       minThumb 最小 thumb 高度；inset 轨道上下留白
 * 输出：ref 驱动的 thumb 位置/高度（滚动帧零 React 重渲染）、hasOverflow/isHovered/isDragging 与全部指针回调
 * 预期：滚动事件用 rAF 合并成每帧最多一次直接写 DOM style；滚动后 1.1s 内保持高亮；拖拽按比例映射到 scrollTop
 */
function useScrollbar(
  getScroll: () => { scrollHeight: number; clientHeight: number; scrollTop: number } | null,
  scrollTo: (top: number, smooth?: boolean) => void,
  minThumb: number,
  inset: number
) {
  const trackRef = useRef<HTMLDivElement | null>(null);
  const thumbRef = useRef<HTMLDivElement | null>(null);
  const hideTimerRef = useRef<number | null>(null);
  const rafRef = useRef<number | null>(null);
  const metricsRef = useRef({ hasOverflow: false, thumbHeight: minThumb, thumbTop: 0 });
  const dragRef = useRef({ isDragging: false, startY: 0, startScrollTop: 0 });
  const [hasOverflow, setHasOverflow] = useState(false);
  const [isHovered, setIsHovered] = useState(false);
  const [isDragging, setIsDragging] = useState(false);

  const lastAppliedHeightRef = useRef<number>(-1);
  const applyThumbStyle = useCallback((thumbHeight: number, thumbTop: number) => {
    const thumb = thumbRef.current;
    if (!thumb) return;
    if (lastAppliedHeightRef.current !== thumbHeight) {
      lastAppliedHeightRef.current = thumbHeight;
      thumb.style.height = `${thumbHeight}px`;
    }
    thumb.style.transform = `translate3d(0, ${thumbTop}px, 0)`;
  }, []);

  const updateMetrics = useCallback(() => {
    const s = getScroll();
    if (!s) return;
    const { scrollHeight, clientHeight, scrollTop } = s;
    const nextOverflow = scrollHeight > clientHeight + 4;
    const trackHeight = Math.max(1, clientHeight - inset);
    const ratio = clientHeight / Math.max(1, scrollHeight);
    const thumbHeight = Math.max(minThumb, Math.min(trackHeight, Math.round(trackHeight * ratio)));
    const maxScroll = Math.max(1, scrollHeight - clientHeight);
    const maxThumbTop = Math.max(0, trackHeight - thumbHeight);
    const thumbTop = Math.min(maxThumbTop, Math.max(0, (scrollTop / maxScroll) * maxThumbTop));

    const prev = metricsRef.current;
    metricsRef.current = { hasOverflow: nextOverflow, thumbHeight, thumbTop };
    if (prev.hasOverflow !== nextOverflow) {
      setHasOverflow(nextOverflow);
    }
    if (nextOverflow && (prev.thumbHeight !== thumbHeight || prev.thumbTop !== thumbTop)) {
      applyThumbStyle(thumbHeight, thumbTop);
    }
  }, [getScroll, minThumb, inset, applyThumbStyle]);

  // hasOverflow 从 false 翻成 true 后 thumb 节点才挂载，挂载当帧同步一次位置与高度
  useLayoutEffect(() => {
    if (hasOverflow) {
      lastAppliedHeightRef.current = -1;
      applyThumbStyle(metricsRef.current.thumbHeight, metricsRef.current.thumbTop);
    }
  }, [hasOverflow, applyThumbStyle]);

  // 滚动事件每帧都会来：用 rAF 合并成「每帧最多算一次」，直接写 DOM style，零 React 重渲染
  const scheduleMetrics = useCallback(() => {
    if (rafRef.current !== null) return;
    rafRef.current = window.requestAnimationFrame(() => {
      rafRef.current = null;
      updateMetrics();
    });
  }, [updateMetrics]);

  // 滚动高亮直接切 data-scrolling 属性，避免每帧触发 React setState
  const flashScrolling = useCallback(() => {
    const thumb = thumbRef.current;
    if (thumb && thumb.dataset.scrolling !== 'true') {
      thumb.dataset.scrolling = 'true';
    }
    if (hideTimerRef.current) window.clearTimeout(hideTimerRef.current);
    hideTimerRef.current = window.setTimeout(() => {
      hideTimerRef.current = null;
      if (thumbRef.current) {
        thumbRef.current.dataset.scrolling = 'false';
      }
    }, 1100);
  }, []);

  const onThumbPointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    e.stopPropagation();
    e.preventDefault();
    e.currentTarget.setPointerCapture(e.pointerId);
    dragRef.current = { isDragging: true, startY: e.clientY, startScrollTop: getScroll()?.scrollTop ?? 0 };
    setIsDragging(true);
  };

  const onThumbPointerMove = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!dragRef.current.isDragging) return;
    e.stopPropagation();
    const s = getScroll();
    if (!s) return;
    const trackHeight = Math.max(1, s.clientHeight - inset);
    const maxThumbTop = Math.max(1, trackHeight - metricsRef.current.thumbHeight);
    const maxScroll = Math.max(1, s.scrollHeight - s.clientHeight);
    scrollTo(dragRef.current.startScrollTop + ((e.clientY - dragRef.current.startY) / maxThumbTop) * maxScroll);
  };

  const onThumbPointerUp = (e: React.PointerEvent<HTMLDivElement>) => {
    if (!dragRef.current.isDragging) return;
    e.stopPropagation();
    dragRef.current.isDragging = false;
    setIsDragging(false);
    try {
      e.currentTarget.releasePointerCapture(e.pointerId);
    } catch {
      // 指针已被释放：忽略
    }
  };

  // 点轨道空白处：把点击位置当成 thumb 中心，滚过去
  const onTrackPointerDown = (e: React.PointerEvent<HTMLDivElement>) => {
    if (e.target !== trackRef.current) return;
    const track = trackRef.current;
    const s = getScroll();
    if (!track || !s) return;
    const rect = track.getBoundingClientRect();
    const thumbH = metricsRef.current.thumbHeight;
    const ratio = Math.max(0, Math.min(1, (e.clientY - rect.top - thumbH / 2) / Math.max(1, rect.height - thumbH)));
    scrollTo(ratio * Math.max(0, s.scrollHeight - s.clientHeight), true);
  };

  useEffect(() => {
    updateMetrics();
    return () => {
      if (rafRef.current !== null) window.cancelAnimationFrame(rafRef.current);
      if (hideTimerRef.current) window.clearTimeout(hideTimerRef.current);
    };
  }, [updateMetrics]);

  return {
    trackRef, thumbRef, hasOverflow, isHovered, isDragging, scheduleMetrics, flashScrolling,
    setIsHovered, onThumbPointerDown, onThumbPointerMove, onThumbPointerUp, onTrackPointerDown,
  };
}

export interface CustomScrollAreaProps extends React.HTMLAttributes<HTMLDivElement> {
  children: React.ReactNode;
  viewportClassName?: string;
}

/**
 * CustomScrollArea 是局部滚动容器，滚动条绘制与窗口版共用同一套逻辑。
 *
 * 输入：children 内容；className 外层类；viewportClassName 滚动视口类
 * 输出：可滚动视口 + 覆盖式滚动条；无溢出时不渲染滚动条
 * 预期：滚动条不占布局宽度（绝对定位）；内容用 flex 撑满最少一屏
 */
export const CustomScrollArea: React.FC<CustomScrollAreaProps> = ({ children, className, viewportClassName, ...props }) => {
  const viewportRef = useRef<HTMLDivElement | null>(null);
  const bar = useScrollbar(
    useCallback(() => {
      const el = viewportRef.current;
      if (!el) return null;
      return { scrollHeight: el.scrollHeight, clientHeight: el.clientHeight, scrollTop: el.scrollTop };
    }, []),
    (top, smooth) => {
      const el = viewportRef.current;
      if (el) el.scrollTo({ top, behavior: smooth ? 'smooth' : 'auto' });
    },
    28,
    12
  );

  useEffect(() => {
    const el = viewportRef.current;
    if (!el) return;
    const onScroll = () => {
      bar.scheduleMetrics();
      bar.flashScrolling();
    };
    el.addEventListener('scroll', onScroll, { passive: true });
    const resizeObserver = new ResizeObserver(() => bar.scheduleMetrics());
    resizeObserver.observe(el);
    if (el.firstElementChild) resizeObserver.observe(el.firstElementChild);
    return () => {
      el.removeEventListener('scroll', onScroll);
      resizeObserver.disconnect();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [bar.scheduleMetrics, bar.flashScrolling]);

  return (
    <div
      onPointerEnter={() => bar.setIsHovered(true)}
      onPointerLeave={() => bar.setIsHovered(false)}
      className={cn('relative overflow-hidden', className)}
      {...props}
    >
      <div ref={viewportRef} className={cn('h-full w-full overflow-y-auto overflow-x-hidden no-scrollbar', viewportClassName)}>
        <div className="min-h-full flex flex-col justify-between">{children}</div>
      </div>

      {bar.hasOverflow && (
        <div
          ref={bar.trackRef}
          aria-hidden="true"
          data-testid="custom-area-scrollbar"
          onPointerDown={bar.onTrackPointerDown}
          className={cn(
            'absolute top-1.5 bottom-1.5 end-0.5 z-30 w-2.5 flex justify-end select-none rounded-full transition-colors',
            bar.isHovered || bar.isDragging ? 'bg-zinc-500/10 dark:bg-white/[0.05] cursor-pointer' : 'bg-transparent'
          )}
        >
          <div
            ref={bar.thumbRef}
            data-testid="custom-area-scrollbar-thumb"
            data-scrolling="false"
            onPointerDown={bar.onThumbPointerDown}
            onPointerMove={bar.onThumbPointerMove}
            onPointerUp={bar.onThumbPointerUp}
            onPointerCancel={bar.onThumbPointerUp}
            className={cn(
              'rounded-full will-change-transform cursor-grab active:cursor-grabbing transition-[width,opacity,background-color] duration-150 ease-out',
              bar.isDragging
                ? 'w-[7px] opacity-100 bg-[#007AFF] dark:bg-[#0A84FF]'
                : bar.isHovered
                  ? 'w-[6px] opacity-90 bg-zinc-600/85 dark:bg-zinc-300/80'
                  : 'w-[4px] opacity-[0.32] data-[scrolling=true]:opacity-[0.72] bg-zinc-500/55 dark:bg-zinc-400/45'
            )}
          />
        </div>
      )}
    </div>
  );
};
