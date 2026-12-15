import React, { useEffect, useId, useRef, useState } from 'react';
import { FileCategory } from '../types';

// 已知加载失败的缩略图地址集合：列表滚动时避免对同一 404 地址反复发请求。
const failedThumbUrls = new Set<string>();
// 已知成功加载过的缩略图地址集合：虚拟列表回滚复用时跳过占位与并发排队，首帧直出
const loadedThumbUrls = new Set<string>();
// maxThumbCache 限制缓存集合大小：长会话浏览大量文件时不无限增长。
const maxThumbCache = 500;

const MAX_THUMB_CONCURRENCY = 5;
let activeThumbLoads = 0;
const thumbWaitQueue: Array<() => void> = [];

// 共享单个 IntersectionObserver：整页缩略图复用同一观察器，避免每行新建一个观察器实例
const thumbVisibleCallbacks = new WeakMap<Element, () => void>();
let sharedThumbObserver: IntersectionObserver | null = null;

function observeThumbVisible(el: Element, onVisible: () => void): () => void {
  if (!sharedThumbObserver) {
    sharedThumbObserver = new IntersectionObserver(
      (entries) => {
        for (const entry of entries) {
          if (!entry.isIntersecting) continue;
          const cb = thumbVisibleCallbacks.get(entry.target);
          thumbVisibleCallbacks.delete(entry.target);
          sharedThumbObserver?.unobserve(entry.target);
          cb?.();
        }
      },
      { rootMargin: '200px' }
    );
  }
  thumbVisibleCallbacks.set(el, onVisible);
  sharedThumbObserver.observe(el);
  return () => {
    thumbVisibleCallbacks.delete(el);
    sharedThumbObserver?.unobserve(el);
  };
}

function acquireThumbSlot(grant: () => void): () => void {
  let released = false;
  let granted = false;

  const release = () => {
    if (released) return;
    released = true;
    const idx = thumbWaitQueue.indexOf(onGrant);
    if (idx >= 0) thumbWaitQueue.splice(idx, 1);
    if (granted) {
      activeThumbLoads = Math.max(0, activeThumbLoads - 1);
      const next = thumbWaitQueue.shift();
      if (next) next();
    }
  };

  const onGrant = () => {
    if (released) {
      const next = thumbWaitQueue.shift();
      if (next) next();
      return;
    }
    granted = true;
    activeThumbLoads += 1;
    grant();
  };

  if (activeThumbLoads < MAX_THUMB_CONCURRENCY) {
    onGrant();
  } else {
    thumbWaitQueue.push(onGrant);
  }
  return release;
}

function recordFailedThumb(url: string): void {
  if (failedThumbUrls.has(url)) return;
  if (failedThumbUrls.size >= maxThumbCache) {
    const oldest = failedThumbUrls.values().next().value;
    if (oldest !== undefined) failedThumbUrls.delete(oldest);
  }
  failedThumbUrls.add(url);
}

function recordLoadedThumb(url: string): void {
  if (loadedThumbUrls.has(url)) return;
  if (loadedThumbUrls.size >= maxThumbCache) {
    const oldest = loadedThumbUrls.values().next().value;
    if (oldest !== undefined) loadedThumbUrls.delete(oldest);
  }
  loadedThumbUrls.add(url);
}

/**
 * FileThumb 优先显示服务端缩略图，加载失败自动回退成文件类型图标。
 *
 * 输入：name 文件名（alt 文本）；category 文件类型；thumbnailUrl 缩略图地址（可为空）；size 图标规格
 * 输出：<img>（正常）或 <RichFileTypeEmblem>（无地址/加载失败）
 * 预期：已加载过的地址首帧直出；未加载过的走共享视口观察器 + 有界并发池，避免 /api/thumb 风暴与滚动帧二次重渲染
 */
export const FileThumb: React.FC<{
  name: string;
  category: FileCategory;
  thumbnailUrl?: string;
  size?: 'sm' | 'lg';
}> = React.memo(function FileThumb({ name, category, thumbnailUrl, size = 'sm' }) {
  const hostRef = useRef<HTMLSpanElement | null>(null);
  const alreadyLoaded = Boolean(thumbnailUrl && loadedThumbUrls.has(thumbnailUrl));
  const [inView, setInView] = useState(() => alreadyLoaded || typeof IntersectionObserver === 'undefined');
  const [canLoad, setCanLoad] = useState(() => alreadyLoaded);
  const [failed, setFailed] = useState(!thumbnailUrl || failedThumbUrls.has(thumbnailUrl));
  const releaseSlotRef = useRef<(() => void) | null>(null);

  useEffect(() => {
    const cached = Boolean(thumbnailUrl && loadedThumbUrls.has(thumbnailUrl));
    setFailed(!thumbnailUrl || failedThumbUrls.has(thumbnailUrl));
    setCanLoad(cached);
    if (cached) setInView(true);
  }, [thumbnailUrl]);

  useEffect(() => {
    if (!thumbnailUrl || failed || inView) return;
    if (typeof IntersectionObserver === 'undefined') {
      setInView(true);
      return;
    }
    const el = hostRef.current;
    if (!el) return;
    return observeThumbVisible(el, () => setInView(true));
  }, [thumbnailUrl, failed, inView]);

  useEffect(() => {
    if (!thumbnailUrl || failed || !inView || canLoad) return;
    const release = acquireThumbSlot(() => setCanLoad(true));
    releaseSlotRef.current = release;
    return () => {
      release();
      if (releaseSlotRef.current === release) releaseSlotRef.current = null;
    };
  }, [thumbnailUrl, failed, inView, canLoad]);

  if (failed || !thumbnailUrl) {
    return <RichFileTypeEmblem category={category} size={size} />;
  }

  if (!canLoad) {
    return (
      <span
        ref={hostRef}
        aria-hidden="true"
        className={
          size === 'lg'
            ? 'w-full h-full block bg-zinc-200/50 dark:bg-zinc-800/50'
            : 'w-11 h-9 rounded-lg block bg-zinc-200/60 dark:bg-zinc-800/60 border border-zinc-200/80 dark:border-zinc-800 shrink-0'
        }
      />
    );
  }

  const cls =
    size === 'lg'
      ? 'w-full h-full object-cover'
      : 'w-11 h-9 rounded-lg object-cover border border-zinc-200 dark:border-zinc-800 shrink-0';

  return (
    <img
      src={thumbnailUrl}
      alt={name}
      referrerPolicy="no-referrer"
      loading="lazy"
      decoding="async"
      onLoad={() => {
        recordLoadedThumb(thumbnailUrl);
        releaseSlotRef.current?.();
        releaseSlotRef.current = null;
      }}
      onError={() => {
        releaseSlotRef.current?.();
        releaseSlotRef.current = null;
        recordFailedThumb(thumbnailUrl);
        setFailed(true);
      }}
      className={cls}
    />
  );
});

/**
 * Custom precision geometric brand emblem for mytgfs
 */
export const BrandEmblemSvg: React.FC<{ className?: string }> = React.memo(function BrandEmblemSvg({ className = 'w-8 h-8' }) {
  const uid = useId().replace(/:/g, '');
  const gradId = `brand-grad-${uid}`;
  const innerId = `brand-inner-${uid}`;

  return (
    <svg viewBox="0 0 40 40" fill="none" className={className} aria-hidden="true">
      <defs>
        <linearGradient id={gradId} x1="0" y1="0" x2="40" y2="40" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#007AFF" />
          <stop offset="55%" stopColor="#0284C7" />
          <stop offset="100%" stopColor="#06B6D4" />
        </linearGradient>
        <linearGradient id={innerId} x1="8" y1="8" x2="32" y2="32" gradientUnits="userSpaceOnUse">
          <stop offset="0%" stopColor="#FFFFFF" stopOpacity="0.98" />
          <stop offset="100%" stopColor="#E0F2FE" stopOpacity="0.9" />
        </linearGradient>
      </defs>
      <rect width="40" height="40" rx="11" fill={`url(#${gradId})`} />
      <rect
        x="1"
        y="1"
        width="38"
        height="38"
        rx="10"
        stroke="white"
        strokeOpacity="0.25"
        strokeWidth="1"
      />
      <path
        d="M10 14.5C10 12.567 11.567 11 13.5 11H18.2L20.7 13.5H26.5C28.433 13.5 30 15.067 30 17V25.5C30 27.433 28.433 29 26.5 29H13.5C11.567 29 10 27.433 10 25.5V14.5Z"
        fill="#FFFFFF"
        fillOpacity="0.18"
        stroke="white"
        strokeOpacity="0.55"
        strokeWidth="1.4"
      />
      <path
        d="M25.8 16.2L13.6 20.9C13.0 21.15 13.02 21.95 13.62 22.15L16.75 23.15L23.5 18.8L18.35 24.05V26.8C18.35 27.35 19.02 27.6 19.4 27.2L21.15 25.35L23.9 27.4C24.4 27.78 25.12 27.48 25.25 26.85L26.85 17.15C26.98 16.45 26.42 15.95 25.8 16.2Z"
        fill={`url(#${innerId})`}
      />
    </svg>
  );
});

const EMBLEM_DEFS_ID = 'mytgfs-emblem-defs';
const EMBLEM_GRADIENTS_MARKUP = `<defs>
  <linearGradient id="mytgfs-emblem-fb" x1="4" y1="8" x2="44" y2="40" gradientUnits="userSpaceOnUse">
    <stop offset="0%" stop-color="#0284C7" />
    <stop offset="100%" stop-color="#0369A1" />
  </linearGradient>
  <linearGradient id="mytgfs-emblem-ff" x1="4" y1="15" x2="44" y2="41" gradientUnits="userSpaceOnUse">
    <stop offset="0%" stop-color="#38BDF8" />
    <stop offset="100%" stop-color="#0284C7" />
  </linearGradient>
  <linearGradient id="mytgfs-emblem-img" x1="6" y1="6" x2="42" y2="42" gradientUnits="userSpaceOnUse">
    <stop offset="0%" stop-color="#10B981" />
    <stop offset="100%" stop-color="#047857" />
  </linearGradient>
  <linearGradient id="mytgfs-emblem-vid" x1="6" y1="6" x2="42" y2="42" gradientUnits="userSpaceOnUse">
    <stop offset="0%" stop-color="#F59E0B" />
    <stop offset="100%" stop-color="#B45309" />
  </linearGradient>
  <linearGradient id="mytgfs-emblem-aud" x1="6" y1="6" x2="42" y2="42" gradientUnits="userSpaceOnUse">
    <stop offset="0%" stop-color="#8B5CF6" />
    <stop offset="100%" stop-color="#4C1D95" />
  </linearGradient>
  <linearGradient id="mytgfs-emblem-pdf" x1="8" y1="5" x2="40" y2="43" gradientUnits="userSpaceOnUse">
    <stop offset="0%" stop-color="#F43F5E" />
    <stop offset="100%" stop-color="#BE123C" />
  </linearGradient>
  <linearGradient id="mytgfs-emblem-arch" x1="6" y1="6" x2="42" y2="42" gradientUnits="userSpaceOnUse">
    <stop offset="0%" stop-color="#475569" />
    <stop offset="100%" stop-color="#1E293B" />
  </linearGradient>
</defs>`;

function ensureSharedEmblemDefs(): void {
  if (typeof document === 'undefined') return;
  if (document.getElementById(EMBLEM_DEFS_ID)) return;
  const svg = document.createElementNS('http://www.w3.org/2000/svg', 'svg');
  svg.setAttribute('id', EMBLEM_DEFS_ID);
  svg.setAttribute('aria-hidden', 'true');
  svg.setAttribute('width', '0');
  svg.setAttribute('height', '0');
  svg.style.position = 'absolute';
  svg.style.width = '0';
  svg.style.height = '0';
  svg.style.overflow = 'hidden';
  svg.style.pointerEvents = 'none';
  svg.innerHTML = EMBLEM_GRADIENTS_MARKUP;
  document.body?.appendChild(svg);
}

/**
 * Rich macOS/Finder-inspired multi-layered SVG emblem for each file category.
 * Uses shared document-level gradient defs and React.memo to minimize DOM weight.
 */
export const RichFileTypeEmblem: React.FC<{
  category: FileCategory;
  size?: 'sm' | 'md' | 'lg';
}> = React.memo(function RichFileTypeEmblem({ category, size = 'md' }) {
  useEffect(() => {
    ensureSharedEmblemDefs();
  }, []);

  const dims =
    size === 'lg' ? 'w-14 h-14' : size === 'sm' ? 'w-9 h-9' : 'w-11 h-11';

  if (category === 'folder') {
    return (
      <svg viewBox="0 0 48 48" fill="none" className={`${dims} shrink-0`} aria-hidden="true">
        <path
          d="M5 13C5 10.7909 6.79086 9 9 9H18.3431C19.404 9 20.4214 9.42143 21.1716 10.1716L23.8284 12.8284C24.5786 13.5786 25.596 14 26.6569 14H39C41.2091 14 43 15.7909 43 18V36C43 38.2091 41.2091 40 39 40H9C6.79086 40 5 38.2091 5 36V13Z"
          fill="url(#mytgfs-emblem-fb)"
        />
        <rect x="8" y="13" width="32" height="6" rx="2" fill="#E0F2FE" fillOpacity="0.65" />
        <path
          d="M4 19C4 16.7909 5.79086 15 8 15H40C42.2091 15 44 16.7909 44 19V36C44 38.7614 41.7614 41 39 41H9C6.23858 41 4 38.7614 4 36V19Z"
          fill="url(#mytgfs-emblem-ff)"
        />
        <path
          d="M8 16H40C41.6569 16 43 17.3431 43 19V19.5H5V19C5 17.3431 6.34315 16 8 16Z"
          fill="white"
          fillOpacity="0.28"
        />
      </svg>
    );
  }

  if (category === 'image') {
    return (
      <svg viewBox="0 0 48 48" fill="none" className={`${dims} shrink-0`} aria-hidden="true">
        <rect x="6" y="6" width="36" height="36" rx="10" fill="url(#mytgfs-emblem-img)" />
        <circle cx="17.5" cy="17.5" r="3.5" fill="#D1FAE5" />
        <path
          d="M8 34L17.5 24.5C18.6 23.4 20.4 23.4 21.5 24.5L27 30L32.5 24.5C33.6 23.4 35.4 23.4 36.5 24.5L40 28V35C40 37.7614 37.7614 40 35 40H13C10.2386 40 8 37.7614 8 35V34Z"
          fill="#A7F3D0"
          fillOpacity="0.85"
        />
      </svg>
    );
  }

  if (category === 'video') {
    return (
      <svg viewBox="0 0 48 48" fill="none" className={`${dims} shrink-0`} aria-hidden="true">
        <rect x="6" y="6" width="36" height="36" rx="10" fill="url(#mytgfs-emblem-vid)" />
        <path
          d="M20 16.8C20 15.58 21.35 14.84 22.38 15.5L32.58 22.02C33.52 22.62 33.52 24.02 32.58 24.62L22.38 31.14C21.35 31.8 20 31.06 20 29.84V16.8Z"
          fill="#FEF3C7"
        />
        <rect x="11" y="12" width="3" height="4" rx="1" fill="white" fillOpacity="0.45" />
        <rect x="11" y="22" width="3" height="4" rx="1" fill="white" fillOpacity="0.45" />
        <rect x="11" y="32" width="3" height="4" rx="1" fill="white" fillOpacity="0.45" />
      </svg>
    );
  }

  if (category === 'audio') {
    return (
      <svg viewBox="0 0 48 48" fill="none" className={`${dims} shrink-0`} aria-hidden="true">
        <rect x="6" y="6" width="36" height="36" rx="10" fill="url(#mytgfs-emblem-aud)" />
        <rect x="13" y="21" width="3.2" height="10" rx="1.6" fill="#EDE9FE" />
        <rect x="18.5" y="15" width="3.2" height="19" rx="1.6" fill="#DDD6FE" />
        <rect x="24" y="12" width="3.2" height="24" rx="1.6" fill="#FFFFFF" />
        <rect x="29.5" y="17" width="3.2" height="15" rx="1.6" fill="#DDD6FE" />
        <rect x="35" y="22" width="3.2" height="8" rx="1.6" fill="#EDE9FE" />
      </svg>
    );
  }

  if (category === 'pdf') {
    return (
      <svg viewBox="0 0 48 48" fill="none" className={`${dims} shrink-0`} aria-hidden="true">
        <path
          d="M10 9C10 6.79086 11.7909 5 14 5H29.1716C30.2324 5 31.2499 5.42143 32 6.17157L37.8284 12C38.5786 12.7501 39 13.7676 39 14.8284V39C39 41.2091 37.2091 43 35 43H14C11.7909 43 10 41.2091 10 39V9Z"
          fill="url(#mytgfs-emblem-pdf)"
        />
        <path d="M29 5.5V12C29 13.6569 30.3431 15 32 15H38.5" fill="#FFE4E6" fillOpacity="0.4" />
        <rect x="15" y="21" width="18" height="2.4" rx="1.2" fill="#FFE4E6" />
        <rect x="15" y="26.5" width="14" height="2.4" rx="1.2" fill="#FFE4E6" fillOpacity="0.8" />
        <rect x="15" y="32" width="10" height="2.4" rx="1.2" fill="#FFE4E6" fillOpacity="0.6" />
      </svg>
    );
  }

  // Archive / Document
  return (
    <svg viewBox="0 0 48 48" fill="none" className={`${dims} shrink-0`} aria-hidden="true">
      <rect x="6" y="6" width="36" height="36" rx="10" fill="url(#mytgfs-emblem-arch)" />
      <rect x="21" y="9" width="6" height="4" rx="1" fill="#CBD5E1" />
      <rect x="21" y="15" width="6" height="4" rx="1" fill="#94A3B8" />
      <rect x="21" y="21" width="6" height="4" rx="1" fill="#CBD5E1" />
      <rect x="19" y="27" width="10" height="11" rx="2.5" stroke="#E2E8F0" strokeWidth="2.2" />
      <circle cx="24" cy="32.5" r="1.5" fill="#E2E8F0" />
    </svg>
  );
});
