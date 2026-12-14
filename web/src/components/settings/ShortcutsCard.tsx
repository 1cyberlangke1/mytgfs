import { useEffect, useState } from 'react';
import { RotateCcw } from 'lucide-react';
import type { Locale } from '../../types';
import { interpolate, type Translations } from '../../utils/i18n';
import { shortcutLabel } from '../../utils/settingsFields';
import {
  DEFAULT_SHORTCUTS,
  SHORTCUT_ACTIONS,
  formatShortcut,
  shortcutConflict,
  shortcutFromEvent,
  type ShortcutAction,
  type ShortcutMap,
} from '../../utils/shortcuts';
import { Button } from '../ui';

export function ShortcutsCard(p: {
  t: Translations;
  locale: Locale;
  shortcuts: ShortcutMap;
  onChangeShortcuts: (next: ShortcutMap) => void;
}) {
  const { t, locale, shortcuts, onChangeShortcuts } = p;
  const [listening, setListening] = useState<ShortcutAction | null>(null);
  const [shortcutError, setShortcutError] = useState('');

  useEffect(() => {
    if (!listening) return;
    const onKey = (e: KeyboardEvent) => {
      e.preventDefault();
      e.stopPropagation();
      if (e.key === 'Escape') {
        setListening(null);
        setShortcutError('');
        return;
      }
      const spec = shortcutFromEvent(e);
      if (!spec) return;
      const conflict = shortcutConflict(shortcuts, listening, spec);
      if (conflict) {
        return setShortcutError(
          interpolate(t.settings.shortcutConflict, { key: spec, action: shortcutLabel(t, conflict) }, locale)
        );
      }
      setShortcutError('');
      onChangeShortcuts({ ...shortcuts, [listening]: spec });
      setListening(null);
    };
    window.addEventListener('keydown', onKey, true);
    return () => window.removeEventListener('keydown', onKey, true);
  }, [listening, shortcuts, t, locale, onChangeShortcuts]);

  const reset = (action?: ShortcutAction) => {
    onChangeShortcuts(action ? { ...shortcuts, [action]: DEFAULT_SHORTCUTS[action] } : { ...DEFAULT_SHORTCUTS });
    setShortcutError('');
    setListening(null);
  };

  return (
    <section className="surface-card rounded-2xl p-6 space-y-4">
      <div className="flex flex-wrap items-start justify-between gap-3">
        <div className="space-y-1">
          <h2 className="text-sm font-semibold text-zinc-950 dark:text-white">{t.settings.shortcutsTitle}</h2>
          <p className="text-[11px] text-zinc-500 dark:text-zinc-400">{t.settings.shortcutsHint}</p>
        </div>
        <Button type="button" variant="outline" size="sm" onClick={() => reset()}>
          {t.settings.shortcutResetAll}
        </Button>
      </div>
      <div className="stagger space-y-2">
        {SHORTCUT_ACTIONS.map((action) => {
          const active = listening === action;
          return (
            <div key={action} className="flex items-center justify-between gap-3">
              <span className="text-xs text-zinc-700 dark:text-zinc-300">{shortcutLabel(t, action)}</span>
              <div className="flex items-center gap-1.5">
                <button
                  type="button"
                  onClick={() => {
                    setListening(active ? null : action);
                    setShortcutError('');
                  }}
                  aria-label={`${shortcutLabel(t, action)}: ${active ? t.settings.shortcutListening : formatShortcut(shortcuts[action])}`}
                  className={`min-w-[96px] px-2.5 py-1 rounded-lg border font-mono text-[11px] text-center transition-colors cursor-pointer ${
                    active
                      ? 'border-[#007AFF] text-[#007AFF] bg-[#007AFF]/10 animate-pulse'
                      : 'border-zinc-300 dark:border-zinc-700 bg-zinc-50 dark:bg-zinc-900 text-zinc-800 dark:text-zinc-200 hover:border-zinc-400 dark:hover:border-zinc-600'
                  }`}
                >
                  {active ? t.settings.shortcutListening : formatShortcut(shortcuts[action])}
                </button>
                <Button
                  type="button"
                  variant="ghost"
                  size="icon"
                  onClick={() => reset(action)}
                  aria-label={t.settings.shortcutReset}
                  title={t.settings.shortcutReset}
                >
                  <RotateCcw className="w-3.5 h-3.5" />
                </Button>
              </div>
            </div>
          );
        })}
      </div>
      {shortcutError && (
        <p role="alert" className="text-[11px] text-red-600 dark:text-red-400">
          {shortcutError}
        </p>
      )}
    </section>
  );
}
