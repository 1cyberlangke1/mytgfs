import React, { useEffect, useMemo, useRef, useState } from 'react';
import { Check, Loader2, Save } from 'lucide-react';
import { motion } from 'motion/react';
import { getAutostart, setAutostart } from '../api';
import { platformCaps, requestAndroidNotificationPermission } from '../platform';
import type { AppSettingDef, AppSettings, Locale, SettingValue } from '../types';
import { errText } from '../utils/errorText';
import { formatNumber, type Translations } from '../utils/i18n';
import {
  PANEL_HIDDEN,
  SECTION_ORDER,
  hintOf,
  labelOf,
  sectionOf,
  sectionTitle,
  validateOne,
} from '../utils/settingsFields';
import type { ShortcutMap } from '../utils/shortcuts';
import { ShortcutsCard } from './settings/ShortcutsCard';
import { Button, IOS_SOFT_SPRING, Input, Switch } from './ui';

function useSettingsForm(p: {
  settings: AppSettings;
  t: Translations;
  canSetDownloadsDir: boolean;
  onSaveSettings: (values: Record<string, SettingValue>) => Promise<void>;
  onNotifyError: (msg: string) => void;
}) {
  const { settings, t, canSetDownloadsDir, onSaveSettings, onNotifyError } = p;
  // 安卓的下载目录固定在应用沙盒里：和快捷键/自启一样整块不渲染，不做置灰
  const visibleSchema = useMemo(
    () =>
      settings.schema.filter((def) => !PANEL_HIDDEN.has(def.key) && (canSetDownloadsDir || def.key !== 'downloads.dir')),
    [settings.schema, canSetDownloadsDir]
  );
  const [draft, setDraft] = useState<Record<string, string>>(settings.values);
  const [saved, setSaved] = useState<Record<string, string>>(settings.values);
  const [errors, setErrors] = useState<Record<string, string>>({});
  const [savingSection, setSavingSection] = useState('');
  const [savedSection, setSavedSection] = useState('');
  const savedRef = useRef(saved);
  savedRef.current = saved;
  const savedTimerRef = useRef<number | null>(null);

  useEffect(
    () => () => {
      if (savedTimerRef.current !== null) window.clearTimeout(savedTimerRef.current);
    },
    []
  );

  const flashSavedSection = (section: string) => {
    if (savedTimerRef.current !== null) window.clearTimeout(savedTimerRef.current);
    setSavedSection(section);
    savedTimerRef.current = window.setTimeout(() => {
      savedTimerRef.current = null;
      setSavedSection('');
    }, 1600);
  };

  // 外部改了配置（推送）时才同步；正在编辑的字段保留用户输入
  useEffect(() => {
    const incoming = settings.values;
    setDraft((prev) => {
      const next = { ...prev };
      for (const k of Object.keys(incoming)) {
        const value = incoming[k];
        if (prev[k] === savedRef.current[k] && value !== undefined) next[k] = value;
      }
      return next;
    });
    setSaved(incoming);
  }, [settings.values]);

  // 按段分组，空段不显示
  const groups = useMemo(() => {
    const map = new Map<string, AppSettingDef[]>();
    for (const def of visibleSchema) {
      const sec = sectionOf(def.key);
      map.set(sec, [...(map.get(sec) ?? []), def]);
    }
    return [...map.entries()].sort((a, b) => SECTION_ORDER.indexOf(a[0]) - SECTION_ORDER.indexOf(b[0]));
  }, [visibleSchema]);

  const isDirty = (key: string) => (draft[key] ?? '') !== (saved[key] ?? '');
  const sectionDirty = (defs: AppSettingDef[]) => defs.some((d) => isDirty(d.key));

  // saveSection 只提交这一张卡片里的键；校验不过就停在原地标红
  const saveSection = (section: string, defs: AppSettingDef[]) => {
    const nextErrors: Record<string, string> = {};
    const payload: Record<string, string> = {};
    for (const def of defs) {
      if (!isDirty(def.key)) continue;
      const raw = draft[def.key] ?? '';
      const err = validateOne(def, raw, t);
      if (err) nextErrors[def.key] = err;
      else payload[def.key] = raw.trim();
    }
    setErrors((prev) => ({ ...prev, ...nextErrors }));
    const firstError = Object.values(nextErrors).find(Boolean);
    if (firstError) return onNotifyError(firstError);
    if (Object.keys(payload).length === 0) {
      flashSavedSection(section);
      return;
    }
    setSavingSection(section);
    onSaveSettings(payload)
      .then(() => {
        setSaved((prev) => ({ ...prev, ...payload }));
        flashSavedSection(section);
      })
      .catch((err) => onNotifyError(errText(err)))
      .finally(() => setSavingSection(''));
  };
  const setValue = (key: string, value: string) => {
    setDraft((prev) => ({ ...prev, [key]: value }));
    setErrors((prev) => (prev[key] ? { ...prev, [key]: '' } : prev));
  };

  return { groups, draft, setValue, errors, isDirty, sectionDirty, saveSection, savingSection, savedSection };
}

function SettingField(p: {
  t: Translations;
  locale: Locale;
  def: AppSettingDef;
  value: string;
  error: string;
  dirty: boolean;
  onChange: (value: string) => void;
}) {
  const { t, locale, def, value, error, dirty, onChange } = p;
  const id = `setting-${def.key}`;
  const label = labelOf(t, def.key);
  const marked = Boolean(error) || dirty;
  const hint =
    def.kind === 'int' && def.min !== undefined && def.max !== undefined
      ? `${formatNumber(def.min, locale)} – ${formatNumber(def.max, locale)}`
      : def.options && def.options.length > 0
        ? def.options.join(' / ')
        : hintOf(t, def.key);
  const labelClass = marked ? 'text-red-600 dark:text-red-400' : 'text-zinc-700 dark:text-zinc-300';
  const controlClass = marked ? 'border-red-500/80 focus-visible:ring-red-500/30 dark:border-red-500/70' : '';
  return (
    <div className="min-w-0 space-y-1.5">
      <label htmlFor={id} className={`block text-xs font-medium ${labelClass}`}>
        {label}
      </label>
      {def.kind === 'bool' ? (
        <div className="flex items-center gap-2 h-9">
          <Switch id={id} checked={value === 'true'} onCheckedChange={(on) => onChange(on ? 'true' : 'false')} ariaLabel={label} />
          <span className={`text-xs ${marked ? 'text-red-600 dark:text-red-400' : 'text-zinc-500 dark:text-zinc-400'}`}>
            {value === 'true' ? t.settings.boolOn : t.settings.boolOff}
          </span>
        </div>
      ) : def.options && def.options.length > 0 ? (
        <select
          id={id}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          className={`flex h-9 w-full rounded-xl border border-zinc-200/90 bg-white px-3 text-sm text-zinc-900 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[#007AFF]/35 dark:border-zinc-800 dark:bg-zinc-900/70 dark:text-zinc-100 ${controlClass}`}
        >
          {def.options.map((o) => (
            <option key={o} value={o}>
              {o}
            </option>
          ))}
        </select>
      ) : (
        <Input
          id={id}
          dir="ltr"
          type={def.kind === 'int' ? 'number' : 'text'}
          min={def.min}
          max={def.max}
          step={1}
          value={value}
          onChange={(e) => onChange(e.target.value)}
          aria-invalid={Boolean(error)}
          className={`font-mono tabular-nums text-start ${controlClass}`}
        />
      )}
      <p className={`text-[11px] break-words ${error ? 'text-red-600 dark:text-red-400' : 'text-zinc-500 dark:text-zinc-400'}`}>
        {error || hint}
      </p>
    </div>
  );
}

function AutostartCard({ t, onNotifyError }: { t: Translations; onNotifyError: (msg: string) => void }) {
  const [enabled, setEnabled] = useState<boolean | null>(null);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    let cancelled = false;
    getAutostart()
      .then((res) => {
        if (!cancelled) setEnabled(res.enabled);
      })
      .catch((err) => {
        if (!cancelled) onNotifyError(errText(err));
      });
    return () => {
      cancelled = true;
    };
  }, []);
  const toggle = (on: boolean) => {
    setBusy(true);
    setAutostart(on)
      .then((res) => setEnabled(res.enabled))
      .catch((err) => onNotifyError(errText(err)))
      .finally(() => setBusy(false));
  };
  return (
    <section className="surface-card rounded-2xl p-6 space-y-4">
      <h2 className="text-sm font-semibold text-zinc-950 dark:text-white">{t.settings.autostartTitle}</h2>
      <div className="flex items-center justify-between gap-4">
        <div className="min-w-0 space-y-1">
          <p className="text-xs font-medium text-zinc-700 dark:text-zinc-300">{t.settings.autostartLabel}</p>
          <p className="text-[11px] break-words text-zinc-500 dark:text-zinc-400">{t.settings.autostartHint}</p>
        </div>
        <div className="flex items-center gap-2 shrink-0">
          <Switch checked={enabled === true} disabled={busy} onCheckedChange={toggle} ariaLabel={t.settings.autostartLabel} />
          <span className="text-xs text-zinc-500 dark:text-zinc-400">{enabled === true ? t.settings.boolOn : t.settings.boolOff}</span>
        </div>
      </div>
    </section>
  );
}

type NotifyKey = 'notify_transfer_complete' | 'notify_android_progress';

const resolveBoolSetting = (explicit: boolean | undefined, raw: string | undefined): boolean =>
  typeof explicit === 'boolean' ? explicit : raw === 'true';

function NotificationsCard(p: {
  t: Translations;
  settings: AppSettings;
  showAndroidProgress: boolean;
  onSaveSettings: (values: Record<string, SettingValue>) => Promise<void>;
  onNotifyError: (msg: string) => void;
}) {
  const { t, settings, showAndroidProgress, onSaveSettings, onNotifyError } = p;
  const [transferComplete, setTransferComplete] = useState(() =>
    resolveBoolSetting(settings.notify_transfer_complete, settings.values.notify_transfer_complete)
  );
  const [androidProgress, setAndroidProgress] = useState(() =>
    resolveBoolSetting(settings.notify_android_progress, settings.values.notify_android_progress)
  );
  const [busyKeys, setBusyKeys] = useState<Partial<Record<NotifyKey, boolean>>>({});

  useEffect(() => {
    setTransferComplete(resolveBoolSetting(settings.notify_transfer_complete, settings.values.notify_transfer_complete));
    setAndroidProgress(resolveBoolSetting(settings.notify_android_progress, settings.values.notify_android_progress));
  }, [
    settings.notify_transfer_complete,
    settings.notify_android_progress,
    settings.values.notify_transfer_complete,
    settings.values.notify_android_progress,
  ]);

  const toggle = (key: NotifyKey, on: boolean) => {
    if (showAndroidProgress && on) {
      requestAndroidNotificationPermission();
    }
    const prev = key === 'notify_transfer_complete' ? transferComplete : androidProgress;
    if (key === 'notify_transfer_complete') setTransferComplete(on);
    else setAndroidProgress(on);
    setBusyKeys((cur) => ({ ...cur, [key]: true }));
    onSaveSettings({ [key]: on })
      .catch((err) => {
        if (key === 'notify_transfer_complete') setTransferComplete(prev);
        else setAndroidProgress(prev);
        onNotifyError(errText(err));
      })
      .finally(() => setBusyKeys((cur) => ({ ...cur, [key]: false })));
  };

  return (
    <section className="surface-card rounded-2xl p-6 space-y-4">
      <h2 className="text-sm font-semibold text-zinc-950 dark:text-white">{t.settings.notificationsTitle}</h2>
      <div className="space-y-4">
        <div className="flex items-center justify-between gap-4">
          <div className="min-w-0 space-y-1">
            <p className="text-xs font-medium text-zinc-700 dark:text-zinc-300">{t.settings.notifyTransferCompleteLabel}</p>
            <p className="text-[11px] break-words text-zinc-500 dark:text-zinc-400">{t.settings.notifyTransferCompleteHint}</p>
          </div>
          <div className="flex items-center gap-2 shrink-0">
            <Switch
              id="setting-notify_transfer_complete"
              checked={transferComplete}
              disabled={Boolean(busyKeys.notify_transfer_complete)}
              onCheckedChange={(on) => toggle('notify_transfer_complete', on)}
              ariaLabel={t.settings.notifyTransferCompleteLabel}
            />
            <span className="text-xs text-zinc-500 dark:text-zinc-400">
              {transferComplete ? t.settings.boolOn : t.settings.boolOff}
            </span>
          </div>
        </div>
        {showAndroidProgress && (
          <div className="flex items-center justify-between gap-4">
            <div className="min-w-0 space-y-1">
              <p className="text-xs font-medium text-zinc-700 dark:text-zinc-300">{t.settings.notifyAndroidProgressLabel}</p>
              <p className="text-[11px] break-words text-zinc-500 dark:text-zinc-400">{t.settings.notifyAndroidProgressHint}</p>
            </div>
            <div className="flex items-center gap-2 shrink-0">
              <Switch
                id="setting-notify_android_progress"
                checked={androidProgress}
                disabled={Boolean(busyKeys.notify_android_progress)}
                onCheckedChange={(on) => toggle('notify_android_progress', on)}
                ariaLabel={t.settings.notifyAndroidProgressLabel}
              />
              <span className="text-xs text-zinc-500 dark:text-zinc-400">
                {androidProgress ? t.settings.boolOn : t.settings.boolOff}
              </span>
            </div>
          </div>
        )}
      </div>
    </section>
  );
}

const resolveBoolDefaultTrue = (explicit: boolean | undefined, raw: string | undefined): boolean => {
  if (typeof explicit === 'boolean') return explicit;
  if (raw === undefined || raw === '') return true;
  return raw === 'true';
};

function ThumbnailsCard(p: {
  t: Translations;
  settings: AppSettings;
  onSaveSettings: (values: Record<string, SettingValue>) => Promise<void>;
  onNotifyError: (msg: string) => void;
}) {
  const { t, settings, onSaveSettings, onNotifyError } = p;
  const rawBackfill =
    settings.values.backfill_thumb_on_download ??
    settings.values['downloads.backfill_thumb_on_download'] ??
    settings.values['thumb.backfill_thumb_on_download'];
  const [backfillOnDownload, setBackfillOnDownload] = useState(() =>
    resolveBoolDefaultTrue(settings.backfill_thumb_on_download, rawBackfill)
  );
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    setBackfillOnDownload(resolveBoolDefaultTrue(settings.backfill_thumb_on_download, rawBackfill));
  }, [settings.backfill_thumb_on_download, rawBackfill]);

  const toggle = (on: boolean) => {
    const prev = backfillOnDownload;
    setBackfillOnDownload(on);
    setBusy(true);
    onSaveSettings({ backfill_thumb_on_download: on })
      .catch((err) => {
        setBackfillOnDownload(prev);
        onNotifyError(errText(err));
      })
      .finally(() => setBusy(false));
  };

  return (
    <section className="surface-card rounded-2xl p-6 space-y-4">
      <h2 className="text-sm font-semibold text-zinc-950 dark:text-white">{t.settings.thumbnailsTitle}</h2>
      <div className="flex items-center justify-between gap-4">
        <div className="min-w-0 space-y-1">
          <p className="text-xs font-medium text-zinc-700 dark:text-zinc-300">{t.settings.backfillThumbOnDownloadLabel}</p>
          <p className="text-[11px] break-words text-zinc-500 dark:text-zinc-400">{t.settings.backfillThumbOnDownloadHint}</p>
        </div>
        <div className="flex items-center gap-2 shrink-0">
          <Switch
            id="setting-backfill_thumb_on_download"
            checked={backfillOnDownload}
            disabled={busy}
            onCheckedChange={toggle}
            ariaLabel={t.settings.backfillThumbOnDownloadLabel}
          />
          <span className="text-xs text-zinc-500 dark:text-zinc-400">
            {backfillOnDownload ? t.settings.boolOn : t.settings.boolOff}
          </span>
        </div>
      </div>
    </section>
  );
}

function LightweightModeCard(p: {
  t: Translations;
  settings: AppSettings;
  onSaveSettings: (values: Record<string, SettingValue>) => Promise<void>;
  onNotifyError: (msg: string) => void;
}) {
  const { t, settings, onSaveSettings, onNotifyError } = p;
  const rawLightweight = settings.values.lightweight_mode ?? settings.values['tray.lightweight_mode'];
  const [lightweightMode, setLightweightMode] = useState(() =>
    resolveBoolSetting(settings.lightweight_mode, rawLightweight)
  );
  const [busy, setBusy] = useState(false);

  useEffect(() => {
    setLightweightMode(resolveBoolSetting(settings.lightweight_mode, rawLightweight));
  }, [settings.lightweight_mode, rawLightweight]);

  const toggle = (on: boolean) => {
    const prev = lightweightMode;
    setLightweightMode(on);
    setBusy(true);
    onSaveSettings({ lightweight_mode: on })
      .catch((err) => {
        setLightweightMode(prev);
        onNotifyError(errText(err));
      })
      .finally(() => setBusy(false));
  };

  return (
    <section className="surface-card rounded-2xl p-6 space-y-4">
      <h2 className="text-sm font-semibold text-zinc-950 dark:text-white">{t.settings.lightweightModeTitle}</h2>
      <div className="flex items-center justify-between gap-4">
        <div className="min-w-0 space-y-1">
          <p className="text-xs font-medium text-zinc-700 dark:text-zinc-300">{t.settings.lightweightModeLabel}</p>
          <p className="text-[11px] break-words text-zinc-500 dark:text-zinc-400">{t.settings.lightweightModeHint}</p>
        </div>
        <div className="flex items-center gap-2 shrink-0">
          <Switch
            id="setting-lightweight_mode"
            checked={lightweightMode}
            disabled={busy}
            onCheckedChange={toggle}
            ariaLabel={t.settings.lightweightModeLabel}
          />
          <span className="text-xs text-zinc-500 dark:text-zinc-400">
            {lightweightMode ? t.settings.boolOn : t.settings.boolOff}
          </span>
        </div>
      </div>
    </section>
  );
}

interface SettingsViewProps {
  t: Translations;
  locale: Locale;
  settings: AppSettings;
  canAutostart: boolean;
  /** 设备有硬件键盘：false 时整块快捷键设置不渲染 */
  canUseShortcuts: boolean;
  /** 下载目录可改：安卓固定在应用沙盒里，false 时该字段不渲染 */
  canSetDownloadsDir: boolean;
  /** 移动端/安卓宿主专属通知栏进度开关 */
  canNotifyAndroidProgress?: boolean;
  /** 桌面托盘轻量模式开关：安卓端不渲染 */
  canLightweightMode?: boolean;
  shortcuts: ShortcutMap;
  onChangeShortcuts: (next: ShortcutMap) => void;
  onSaveSettings: (values: Record<string, SettingValue>) => Promise<void>;
  onNotifyError: (msg: string) => void;
}

export const SettingsView: React.FC<SettingsViewProps> = (p) => {
  const {
    t,
    locale,
    settings,
    canAutostart,
    canUseShortcuts,
    canSetDownloadsDir,
    canNotifyAndroidProgress = platformCaps.androidProgressNotification,
    canLightweightMode = platformCaps.lightweightMode,
    shortcuts,
    onChangeShortcuts,
    onSaveSettings,
    onNotifyError,
  } = p;
  const { groups, draft, setValue, errors, isDirty, sectionDirty, saveSection, savingSection, savedSection } =
    useSettingsForm({
      settings,
      t,
      canSetDownloadsDir,
      onSaveSettings,
      onNotifyError,
    });

  return (
    <motion.div layout transition={IOS_SOFT_SPRING} className="stagger space-y-6">
      <h1 className="text-xl sm:text-2xl font-semibold tracking-tight text-zinc-950 dark:text-white">{t.settings.title}</h1>

      {canAutostart && <AutostartCard t={t} onNotifyError={onNotifyError} />}

      {canLightweightMode && (
        <LightweightModeCard
          t={t}
          settings={settings}
          onSaveSettings={onSaveSettings}
          onNotifyError={onNotifyError}
        />
      )}

      <NotificationsCard
        t={t}
        settings={settings}
        showAndroidProgress={canNotifyAndroidProgress}
        onSaveSettings={onSaveSettings}
        onNotifyError={onNotifyError}
      />

      <ThumbnailsCard
        t={t}
        settings={settings}
        onSaveSettings={onSaveSettings}
        onNotifyError={onNotifyError}
      />

      {groups.map(([section, defs]) => {
        const dirty = sectionDirty(defs);
        const saving = savingSection === section;
        const done = savedSection === section;
        const blocked = defs.some((d) => Boolean(errors[d.key]));
        return (
          <section key={section} className="surface-card rounded-2xl p-6 space-y-4">
            <h2 className="text-sm font-semibold text-zinc-950 dark:text-white">{sectionTitle(t, section)}</h2>
            <div className="stagger grid grid-cols-1 md:grid-cols-2 gap-5">
              {defs.map((def) => (
                <SettingField
                  key={def.key}
                  t={t}
                  locale={locale}
                  def={def}
                  value={draft[def.key] ?? ''}
                  error={errors[def.key] ?? ''}
                  dirty={isDirty(def.key)}
                  onChange={(value) => setValue(def.key, value)}
                />
              ))}
            </div>
            <div className="flex items-center justify-end gap-3">
              {done && (
                <span className="flex items-center gap-1 text-[11px] text-emerald-600 dark:text-emerald-400">
                  <Check className="w-3.5 h-3.5" />
                  {t.settings.savedCard}
                </span>
              )}
              <Button
                type="button"
                variant="accent"
                disabled={!dirty || saving || blocked}
                onClick={() => saveSection(section, defs)}
              >
                {saving ? <Loader2 className="w-3.5 h-3.5 animate-spin" /> : <Save className="w-3.5 h-3.5" />}
                <span>{saving ? t.settings.savingBtn : t.settings.saveCard}</span>
              </Button>
            </div>
          </section>
        );
      })}

      {canUseShortcuts && (
        <ShortcutsCard t={t} locale={locale} shortcuts={shortcuts} onChangeShortcuts={onChangeShortcuts} />
      )}
    </motion.div>
  );
};
