import React from 'react';

/** 面板容器：统一圆角、卡片底色、最大高度与纵向布局 */
export const DIALOG_PANEL_CLASS =
  'w-full max-w-md rounded-2xl surface-card shadow-2xl flex flex-col max-h-[calc(100dvh-2.5rem)] overflow-hidden';

const HEADER_CLASS = 'p-5 sm:p-6 pb-3 shrink-0 border-b border-zinc-200/60 dark:border-zinc-800/60';
const BODY_CLASS =
  'flex-1 min-h-0 overflow-y-auto custom-scrollbar p-5 sm:p-6 space-y-4 overscroll-contain';
const FOOTER_CLASS =
  'p-4 sm:p-5 pt-3 shrink-0 border-t border-zinc-200/60 dark:border-zinc-800/60 flex items-center justify-end gap-2 bg-zinc-50/50 dark:bg-zinc-900/50';

export function DialogHeadline({
  id,
  title,
  description,
  icon,
  children,
}: {
  id: string;
  title: string;
  description?: string;
  icon?: React.ReactNode;
  children?: React.ReactNode;
}) {
  const heading = (
    <div>
      <h3 id={id} className="text-base font-semibold text-zinc-950 dark:text-white">
        {title}
      </h3>
      {description && (
        <p className="text-xs text-zinc-600 dark:text-zinc-400 leading-relaxed mt-1">{description}</p>
      )}
      {children}
    </div>
  );
  return icon ? (
    <div className={`${HEADER_CLASS} flex items-start gap-3`}>
      <div className="w-9 h-9 rounded-xl bg-red-500/10 text-red-600 dark:text-red-400 flex items-center justify-center shrink-0">
        {icon}
      </div>
      {heading}
    </div>
  ) : (
    <div className={HEADER_CLASS}>{heading}</div>
  );
}

export const DialogBody = ({ children }: { children: React.ReactNode }) => (
  <div className={BODY_CLASS}>{children}</div>
);

export const DialogFooter = ({ children }: { children: React.ReactNode }) => (
  <div className={FOOTER_CLASS}>{children}</div>
);

export const DialogLabel = ({ htmlFor, children }: { htmlFor?: string; children: React.ReactNode }) => (
  <label htmlFor={htmlFor} className="block text-xs font-medium text-zinc-700 dark:text-zinc-300">
    {children}
  </label>
);

export const DialogHint = ({ id, children }: { id?: string; children: React.ReactNode }) => (
  <p id={id} className="text-[11px] text-zinc-500 dark:text-zinc-400">
    {children}
  </p>
);

export const DialogErrorText = ({ children }: { children: React.ReactNode }) => (
  <p role="alert" className="text-[11px] text-red-600 dark:text-red-400">
    {children}
  </p>
);
